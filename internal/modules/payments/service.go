package payments

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

var (
	errUnavailable = errors.New("payment unavailable")
	errExpired     = errors.New("payment window expired")
	errCollected   = errors.New("payment already collected or awaiting review")
	errInvalid     = errors.New("invalid financial request")
	errBusy        = errors.New("payment order is awaiting provider verification")
	errPolicy      = errors.New("approved refund policy required")
	errBalance     = errors.New("refund exceeds available verified balance")
	errConflict    = errors.New("invalid financial transition")
)

type Service struct {
	pool     *pgxpool.Pool
	q        *db.Queries
	cfg      config.PaymentConfig
	provider provider
	logger   *slog.Logger
}

func New(pool *pgxpool.Pool, cfg config.PaymentConfig, logger *slog.Logger) *Service {
	s := &Service{pool: pool, q: db.New(pool), cfg: cfg, logger: logger}
	switch cfg.Provider {
	case "local_mock":
		s.provider = newMock(s.q, cfg.MockControl)
	case "cashfree_sandbox", "cashfree_production":
		s.provider = newCashfree(cfg)
	}
	return s
}

type actor struct {
	id              pgtype.UUID
	requestID, role string
}

func uid(u pgtype.UUID) string             { return uuid.UUID(u.Bytes).String() }
func pgid(u uuid.UUID) pgtype.UUID         { return pgtype.UUID{Bytes: u, Valid: true} }
func txt(v string) pgtype.Text             { return pgtype.Text{String: v, Valid: v != ""} }
func stamp(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: !t.IsZero()} }

func (s *Service) transact(ctx context.Context, f func(*db.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := f(s.q.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func audit(ctx context.Context, q *db.Queries, a actor, action, resource string, id pgtype.UUID, meta map[string]any) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	_, err = q.InsertAuditLog(ctx, db.InsertAuditLogParams{
		ActorUserID: a.id, ActorRole: txt(a.role), RequestID: txt(a.requestID), Action: action,
		ResourceType: resource, ResourceID: uid(id), Metadata: raw,
	})
	return err
}

func notify(ctx context.Context, q *db.Queries, user, aggregate pgtype.UUID, eventType, title, body string) error {
	key := eventType + "." + uid(aggregate)
	if err := q.InsertOutboxEvent(ctx, db.InsertOutboxEventParams{
		EventType: eventType, AggregateType: "payment", AggregateID: aggregate, DedupeKey: key,
		Payload: []byte("{}"),
	}); err != nil {
		return err
	}
	return q.InsertNotification(ctx, db.InsertNotificationParams{
		UserID: user, EventType: eventType, Title: title, Body: body, DedupeKey: key,
	})
}

func (s *Service) setFee(ctx context.Context, a actor, programme pgtype.UUID, amount int64, currency string, active bool) (db.PmrgProgrammePaymentFee, error) {
	var out db.PmrgProgrammePaymentFee
	if amount < 100 || amount > s.cfg.MaximumPaise || currency != "INR" {
		return out, errInvalid
	}
	err := s.transact(ctx, func(q *db.Queries) error {
		if _, err := q.LockPaymentProgramme(ctx, programme); err != nil {
			return err
		}
		var err error
		out, err = q.InsertProgrammeFee(ctx, db.InsertProgrammeFeeParams{
			ProgrammeID: programme, AmountPaise: amount, Active: active, ConfiguredBy: a.id,
		})
		if err != nil {
			return err
		}
		return audit(ctx, q, a, "PAYMENT_FEE_CONFIGURED", "programme", programme,
			map[string]any{"version": out.Version, "amount_paise": amount, "active": active})
	})
	return out, err
}

func eligible(en db.PaymentEnrollmentRow, r db.PmrgCohortSeatReservation) bool {
	return en.Decision == "selected" && en.OnboardingStage == "selected" &&
		(en.ApplicationStatus == "submitted" || en.ApplicationStatus == "under_review") &&
		r.Status == "reserved" && r.PaymentEligible && r.CohortID == en.CohortID
}

func lockAdmission(ctx context.Context, q *db.Queries, enrollment, owner pgtype.UUID) (db.PaymentEnrollmentRow, db.PmrgCohortSeatReservation, error) {
	var r db.PmrgCohortSeatReservation
	en, err := q.PaymentEnrollment(ctx, db.PaymentEnrollmentParams{EnrollmentID: enrollment, Owner: owner})
	if err != nil {
		return en, r, err
	}
	if _, err := q.GetCohortForUpdate(ctx, en.CohortID); err != nil {
		return en, r, err
	}
	if _, err := q.GetEnrollmentForUpdate(ctx, enrollment); err != nil {
		return en, r, err
	}
	en, err = q.PaymentEnrollment(ctx, db.PaymentEnrollmentParams{EnrollmentID: enrollment, Owner: owner})
	if err != nil {
		return en, r, err
	}
	r, err = q.LockPaymentReservation(ctx, enrollment)
	return en, r, err
}

func (s *Service) activate(ctx context.Context, a actor, enrollment pgtype.UUID) (db.PmrgPaymentObligation, error) {
	var out db.PmrgPaymentObligation
	err := s.transact(ctx, func(q *db.Queries) error {
		en, r, err := lockAdmission(ctx, q, enrollment, pgtype.UUID{})
		if errors.Is(err, pgx.ErrNoRows) {
			return errUnavailable
		}
		if err != nil {
			return err
		}
		out, err = q.LockPaymentObligation(ctx, enrollment)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if s.provider == nil || !eligible(en, r) || r.PaymentDeadlineAt.Valid || !en.ReservationDurationHours.Valid {
			return errUnavailable
		}
		if _, err := q.LockPaymentProgramme(ctx, en.ProgrammeID); err != nil {
			return err
		}
		fee, err := q.LatestProgrammeFee(ctx, en.ProgrammeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errUnavailable
		}
		if err != nil {
			return err
		}
		if !fee.Active || fee.AmountPaise > s.cfg.MaximumPaise {
			return errUnavailable
		}
		if s.cfg.Provider != "local_mock" && strings.TrimSpace(en.Phone.String) == "" {
			return errUnavailable
		}
		out, err = q.ActivatePaymentObligation(ctx, db.ActivatePaymentObligationParams{
			EnrollmentID: enrollment, ReservationID: r.ID, FeeID: fee.ID, CandidateName: en.FullName,
			ProgrammeName: en.ProgrammeName, AmountPaise: fee.AmountPaise, DurationHours: en.ReservationDurationHours.Int32,
		})
		if err != nil {
			return err
		}
		if err := q.ActivatePaymentReservation(ctx, db.ActivatePaymentReservationParams{
			ID: r.ID, PaymentDeadlineAt: out.DeadlineAt, ReservationDurationHoursSnapshot: en.ReservationDurationHours,
		}); err != nil {
			return err
		}
		if err := audit(ctx, q, a, "PAYMENT_AVAILABLE", "payment_obligation", out.ID,
			map[string]any{"fee_id": uid(fee.ID), "deadline_at": out.DeadlineAt.Time}); err != nil {
			return err
		}
		return notify(ctx, q, en.UserID, out.ID, "payment_available", "Admission payment available",
			"Visit your internship Payments page to see your fee and deadline.")
	})
	return out, err
}

type checkout struct {
	OrderID  string `json:"order_id"`
	Provider string `json:"provider"`
	Session  string `json:"payment_session_id,omitempty"`
}

func (s *Service) checkout(ctx context.Context, a actor, enrollment pgtype.UUID) (checkout, error) {
	var response checkout
	if s.provider == nil {
		return response, errUnavailable
	}
	if _, err := s.q.PaymentEnrollment(ctx, db.PaymentEnrollmentParams{EnrollmentID: enrollment, Owner: a.id}); err != nil {
		return response, err
	}
	b, err := s.q.PaymentObligation(ctx, enrollment)
	if errors.Is(err, pgx.ErrNoRows) {
		return response, errUnavailable
	}
	if err != nil {
		return response, err
	}
	latest, err := s.q.LatestPaymentOrder(ctx, b.ID)
	if err == nil && latest.State != "closed" && latest.Provider != s.cfg.Provider {
		return response, errUnavailable
	}
	if err == nil && latest.State != "creating" && latest.State != "closed" {
		o, reconcileErr := s.reconcileOrder(ctx, latest)
		if reconcileErr != nil {
			return response, reconcileErr
		}
		latest, err = s.q.PaymentOrderByID(ctx, latest.ID)
		if err != nil {
			return response, err
		}
		if latest.State == "active" && o.State == "ACTIVE" {
			if err := s.canCheckout(ctx, a.id, enrollment); err != nil {
				return response, err
			}
			return checkout{uid(latest.ID), s.cfg.Provider, o.Session}, nil
		}
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return response, err
	}
	var order db.PmrgPaymentOrder
	err = s.transact(ctx, func(q *db.Queries) error {
		en, r, err := lockAdmission(ctx, q, enrollment, a.id)
		if err != nil {
			return err
		}
		b, err := q.LockPaymentObligation(ctx, enrollment)
		if err != nil {
			return err
		}
		if err := payable(ctx, q, en, r, b); err != nil {
			return err
		}
		order, err = q.LatestPaymentOrder(ctx, b.ID)
		if err == nil && order.State != "closed" {
			if order.Provider != s.cfg.Provider || order.State != "creating" {
				return errBusy
			}
			return nil
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		order, err = q.InsertPaymentOrder(ctx, db.InsertPaymentOrderParams{
			ObligationID: b.ID, Provider: s.cfg.Provider, ExpiresAt: b.DeadlineAt, CustomerPhone: en.Phone,
		})
		if err != nil {
			return err
		}
		return audit(ctx, q, a, "PAYMENT_ORDER_STAGED", "payment_order", order.ID, map[string]any{"obligation_id": uid(b.ID)})
	})
	if err != nil {
		return response, err
	}
	o, err := s.resumeOrder(ctx, order, b, a.id)
	if err != nil {
		return response, err
	}
	if o.State != "ACTIVE" {
		return response, errBusy
	}
	if err := s.canCheckout(ctx, a.id, enrollment); err != nil {
		return response, err
	}
	return checkout{uid(order.ID), s.cfg.Provider, o.Session}, nil
}

func (s *Service) canCheckout(ctx context.Context, owner, enrollment pgtype.UUID) error {
	return s.transact(ctx, func(q *db.Queries) error {
		en, r, err := lockAdmission(ctx, q, enrollment, owner)
		if err != nil {
			return err
		}
		b, err := q.LockPaymentObligation(ctx, enrollment)
		if err != nil {
			return err
		}
		return payable(ctx, q, en, r, b)
	})
}

func payable(ctx context.Context, q *db.Queries, en db.PaymentEnrollmentRow, r db.PmrgCohortSeatReservation, b db.PmrgPaymentObligation) error {
	collected, err := q.ObligationCollected(ctx, b.ID)
	if err != nil {
		return err
	}
	switch {
	case collected || b.AdmissionPaidAt.Valid:
		return errCollected
	case !eligible(en, r) || r.ID != b.ReservationID || !r.PaymentDeadlineAt.Valid ||
		!r.PaymentDeadlineAt.Time.Equal(b.DeadlineAt.Time):
		return errUnavailable
	case !b.DeadlineAt.Time.After(time.Now()):
		return errExpired
	}
	o, err := q.LatestPaymentOrder(ctx, b.ID)
	if err == nil && o.State != "closed" {
		flags, err := q.PaymentEvidenceFlags(ctx, o.ID)
		if err != nil {
			return err
		}
		if flags.Pending {
			return errBusy
		}
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return nil
}

func (s *Service) resumeOrder(ctx context.Context, order db.PmrgPaymentOrder, b db.PmrgPaymentObligation, owner pgtype.UUID) (providerOrder, error) {
	if order.Provider != s.cfg.Provider {
		return providerOrder{}, errUnavailable
	}
	o, err := s.provider.order(ctx, uid(order.ID))
	if err == nil {
		return s.reconcileOrderWithOrder(ctx, order, o)
	}
	if !errors.Is(err, errProviderNotFound) {
		return o, s.providerIssue(ctx, order, "provider_unavailable", err)
	}
	if _, err := s.q.ClaimOrderCreation(ctx, order.ID); errors.Is(err, pgx.ErrNoRows) {
		return o, errBusy
	} else if err != nil {
		return o, err
	}
	o, err = s.provider.createOrder(ctx, createOrder{
		ID: uid(order.ID), CandidateID: uid(owner), Phone: order.CustomerPhone.String,
		Amount: minorAmount(b.AmountPaise), Expiry: order.ExpiresAt.Time,
	})
	if err != nil {
		return o, s.providerIssue(ctx, order, "order_creation_unknown", err)
	}
	return s.reconcileOrderWithOrder(ctx, order, o)
}
