package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	return s.transactTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		return f(q)
	})
}

func (s *Service) transactTx(ctx context.Context, f func(pgx.Tx, *db.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := f(tx, s.q.WithTx(tx)); err != nil {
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
	return notifyWithKey(ctx, q, user, aggregate, eventType+"."+uid(aggregate), eventType, title, body)
}

func notifyWithKey(ctx context.Context, q *db.Queries, user, aggregate pgtype.UUID, dedupeKey, eventType, title, body string) error {
	if err := q.InsertOutboxEvent(ctx, db.InsertOutboxEventParams{
		EventType: eventType, AggregateType: "payment", AggregateID: aggregate, DedupeKey: dedupeKey,
		Payload: []byte("{}"),
	}); err != nil {
		return err
	}
	return q.InsertNotification(ctx, db.InsertNotificationParams{
		UserID: user, EventType: eventType, Title: title, Body: body, DedupeKey: dedupeKey,
	})
}

const defaultGSTRateBPS int32 = 1800

// calculateFeeWithGST computes integer paise GST (half-up) without overflowing int64.
func calculateFeeWithGST(basePaise int64, gstRateBPS int32) (int64, int64) {
	if basePaise <= 0 || gstRateBPS <= 0 {
		return 0, basePaise
	}
	rate := int64(gstRateBPS)
	gst := (basePaise/10000)*rate + ((basePaise%10000)*rate+5000)/10000
	return gst, basePaise + gst
}

func (s *Service) setFee(ctx context.Context, a actor, programme pgtype.UUID, baseAmount int64, currency string, active bool) (db.PmrgProgrammePaymentFee, error) {
	var out db.PmrgProgrammePaymentFee
	if baseAmount < 100 || baseAmount > s.cfg.MaximumPaise || currency != "INR" {
		return out, errInvalid
	}
	gstAmount, totalAmount := calculateFeeWithGST(baseAmount, defaultGSTRateBPS)
	if totalAmount < 100 || totalAmount > s.cfg.MaximumPaise {
		return out, errInvalid
	}
	err := s.transact(ctx, func(q *db.Queries) error {
		if _, err := q.LockPaymentProgramme(ctx, programme); err != nil {
			return err
		}
		var err error
		out, err = q.InsertProgrammeFee(ctx, db.InsertProgrammeFeeParams{
			ProgrammeID:     programme,
			BaseAmountPaise: baseAmount,
			GstRateBps:      defaultGSTRateBPS,
			GstAmountPaise:  gstAmount,
			AmountPaise:     totalAmount,
			Active:          active,
			ConfiguredBy:    a.id,
		})
		if err != nil {
			return err
		}
		return audit(ctx, q, a, "PAYMENT_FEE_CONFIGURED", "programme", programme,
			map[string]any{
				"version":           out.Version,
				"base_amount_paise": baseAmount,
				"gst_rate_bps":      defaultGSTRateBPS,
				"gst_amount_paise":  gstAmount,
				"amount_paise":      totalAmount,
				"active":            active,
			})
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
			EnrollmentID:    enrollment,
			ReservationID:   r.ID,
			FeeID:           fee.ID,
			CandidateName:   en.FullName,
			ProgrammeName:   en.ProgrammeName,
			BaseAmountPaise: fee.BaseAmountPaise,
			GstRateBps:      fee.GstRateBps,
			GstAmountPaise:  fee.GstAmountPaise,
			AmountPaise:     fee.AmountPaise,
			DurationHours:   en.ReservationDurationHours.Int32,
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
		title, body := buildPaymentActivatedNotification(en, out, s.cfg.ReturnURL)
		return notify(ctx, q, en.UserID, out.ID, "payment_available", title, body)
	})
	return out, err
}

func buildPaymentActivatedNotification(en db.PaymentEnrollmentRow, out db.PmrgPaymentObligation, returnURL string) (string, string) {
	return buildPaymentWindowNotification(en, out, en.ReservationDurationHours.Int32, returnURL, false)
}

func buildPaymentWindowNotification(en db.PaymentEnrollmentRow, out db.PmrgPaymentObligation, durationHours int32, returnURL string, reopened bool) (string, string) {
	paymentsURL := "https://www.pmrgsolution.com/payments"
	if strings.HasPrefix(returnURL, "https://") || strings.HasPrefix(returnURL, "http://") {
		paymentsURL = returnURL
	}
	dashboardURL := strings.TrimSuffix(paymentsURL, "/payments") + "/dashboard"
	if !strings.HasSuffix(paymentsURL, "/payments") {
		dashboardURL = paymentsURL
	}

	deadlineStr := formatFullIST(out.DeadlineAt.Time)
	if durationHours > 0 {
		deadlineStr = fmt.Sprintf("%s (%d hours window)", deadlineStr, durationHours)
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("Dear %s,\n\n", fallbackDash(en.FullName)))
	if reopened {
		b.WriteString("Your admission payment window has been re-opened. Please check your dashboard and complete your payment before the new deadline to confirm your internship seat.\n\n")
	} else {
		b.WriteString("Your admission payment window is now activated. Please check your dashboard and complete your payment before the deadline to confirm your internship seat.\n\n")
	}
	b.WriteString(fmt.Sprintf("Candidate: %s\n", fallbackDash(en.FullName)))
	b.WriteString(fmt.Sprintf("Programme: %s\n", fallbackDash(en.ProgrammeName)))
	b.WriteString(fmt.Sprintf("Batch: %s\n", fallbackDash(en.CohortName)))
	if out.GstAmountPaise > 0 {
		gstLabel := "18%"
		if out.GstRateBps%100 != 0 {
			gstLabel = fmt.Sprintf("%.2f%%", float64(out.GstRateBps)/100.0)
		} else if out.GstRateBps > 0 {
			gstLabel = fmt.Sprintf("%d%%", out.GstRateBps/100)
		}
		b.WriteString(fmt.Sprintf("Base Fee: %s\n", formatCurrency(out.Currency, out.BaseAmountPaise)))
		b.WriteString(fmt.Sprintf("GST (%s): %s\n", gstLabel, formatCurrency(out.Currency, out.GstAmountPaise)))
		b.WriteString(fmt.Sprintf("Total Payable: %s\n", formatCurrency(out.Currency, out.AmountPaise)))
	} else {
		b.WriteString(fmt.Sprintf("Amount: %s\n", formatCurrency(out.Currency, out.AmountPaise)))
	}
	b.WriteString(fmt.Sprintf("Payment Deadline: %s\n", deadlineStr))
	if reopened {
		b.WriteString("Status: Payment Window Re-opened - Complete Payment on Dashboard\n")
	} else {
		b.WriteString("Status: Payment Activated - Complete Payment on Dashboard\n")
	}
	b.WriteString(fmt.Sprintf("Dashboard Link: %s\n", dashboardURL))
	b.WriteString(fmt.Sprintf("Payments Link: %s", paymentsURL))

	if reopened {
		return "Payment Window Re-opened - Complete Your Admission Payment", b.String()
	}
	return "Payment Activated - Complete Your Admission Payment", b.String()
}

const maxReopenDurationHours int32 = 720

// reopen extends an expired admission payment window after reconciling any prior order evidence.
func (s *Service) reopen(ctx context.Context, a actor, enrollment pgtype.UUID, durationHours *int32, reason string) (paymentView, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 500 {
		return paymentView{}, errInvalid
	}
	if durationHours != nil && (*durationHours < 1 || *durationHours > maxReopenDurationHours) {
		return paymentView{}, errInvalid
	}
	if s.provider == nil {
		return paymentView{}, errUnavailable
	}
	b, err := s.q.PaymentObligation(ctx, enrollment)
	if errors.Is(err, pgx.ErrNoRows) {
		return paymentView{}, errUnavailable
	}
	if err != nil {
		return paymentView{}, err
	}
	latest, err := s.q.LatestPaymentOrder(ctx, b.ID)
	if err == nil && latest.State != "closed" {
		if latest.Provider != s.cfg.Provider {
			return paymentView{}, errUnavailable
		}
		if latest.State == "creating" {
			o, orderErr := s.provider.order(ctx, uid(latest.ID))
			switch {
			case orderErr == nil:
				if _, err := s.reconcileOrderWithOrder(ctx, latest, o); err != nil {
					return paymentView{}, err
				}
			case errors.Is(orderErr, errProviderNotFound):
				if latest.ExpiresAt.Time.After(time.Now()) {
					return paymentView{}, errBusy
				}
			default:
				return paymentView{}, s.providerIssue(ctx, latest, "provider_unavailable", orderErr)
			}
		} else {
			if _, err := s.reconcileOrder(ctx, latest); err != nil {
				return paymentView{}, err
			}
		}
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return paymentView{}, err
	}

	err = s.transactTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		en, r, err := lockAdmission(ctx, q, enrollment, pgtype.UUID{})
		if errors.Is(err, pgx.ErrNoRows) {
			return errUnavailable
		}
		if err != nil {
			return err
		}
		locked, err := q.LockPaymentObligation(ctx, enrollment)
		if errors.Is(err, pgx.ErrNoRows) {
			return errUnavailable
		}
		if err != nil {
			return err
		}
		collected, err := q.ObligationCollected(ctx, locked.ID)
		if err != nil {
			return err
		}
		if collected || locked.AdmissionPaidAt.Valid {
			return errCollected
		}
		if !eligible(en, r) || r.ID != locked.ReservationID || !r.PaymentDeadlineAt.Valid ||
			!r.PaymentDeadlineAt.Time.Equal(locked.DeadlineAt.Time) {
			return errUnavailable
		}
		if locked.DeadlineAt.Time.After(time.Now()) {
			return errConflict
		}
		if s.cfg.Provider != "local_mock" && strings.TrimSpace(en.Phone.String) == "" {
			return errUnavailable
		}
		openOrder, err := q.LatestPaymentOrder(ctx, locked.ID)
		if err == nil && openOrder.State != "closed" {
			flags, err := q.PaymentEvidenceFlags(ctx, openOrder.ID)
			if err != nil {
				return err
			}
			switch {
			case flags.Collected:
				return errCollected
			case flags.Pending || openOrder.State == "active":
				return errBusy
			case openOrder.State == "review" || openOrder.State == "paid":
				return errConflict
			case openOrder.State == "creating":
				if openOrder.ExpiresAt.Time.After(time.Now()) {
					return errBusy
				}
				tag, err := tx.Exec(ctx,
					`UPDATE pmrg.payment_orders SET state = 'closed', reconciled_at = now() WHERE id = $1 AND state = 'creating'`,
					openOrder.ID,
				)
				if err = requireChange(tag.RowsAffected(), err); err != nil {
					return err
				}
			default:
				return errConflict
			}
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		hours := locked.DurationHours
		if durationHours != nil {
			hours = *durationHours
		} else if hours <= 0 && en.ReservationDurationHours.Valid {
			hours = en.ReservationDurationHours.Int32
		}
		if hours < 1 || hours > maxReopenDurationHours {
			return errInvalid
		}

		var updated db.PmrgPaymentObligation
		err = tx.QueryRow(ctx, `
			UPDATE pmrg.payment_obligations
			SET deadline_at = statement_timestamp() + $2::int * interval '1 hour',
				duration_hours = $2
			WHERE id = $1 AND admission_paid_at IS NULL
			RETURNING id, enrollment_id, reservation_id, fee_id, candidate_name, programme_name,
			          base_amount_paise, gst_rate_bps, gst_amount_paise, amount_paise, currency,
			          available_at, deadline_at, duration_hours, admission_paid_at, applied_attempt_id
		`, locked.ID, hours).Scan(
			&updated.ID, &updated.EnrollmentID, &updated.ReservationID, &updated.FeeID,
			&updated.CandidateName, &updated.ProgrammeName, &updated.BaseAmountPaise,
			&updated.GstRateBps, &updated.GstAmountPaise, &updated.AmountPaise,
			&updated.Currency, &updated.AvailableAt, &updated.DeadlineAt,
			&updated.DurationHours, &updated.AdmissionPaidAt, &updated.AppliedAttemptID,
		)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE pmrg.cohort_seat_reservations
			SET payment_deadline_at = $2,
				reservation_duration_hours_snapshot = $3
			WHERE id = $1 AND status = 'reserved'
		`, r.ID, updated.DeadlineAt, pgtype.Int4{Int32: hours, Valid: true})
		if err = requireChange(tag.RowsAffected(), err); err != nil {
			return err
		}
		if err := audit(ctx, q, a, "PAYMENT_WINDOW_REOPENED", "payment_obligation", updated.ID, map[string]any{
			"previous_deadline_at": locked.DeadlineAt.Time,
			"new_deadline_at":      updated.DeadlineAt.Time,
			"duration_hours":       hours,
			"reason":               reason,
		}); err != nil {
			return err
		}
		title, body := buildPaymentWindowNotification(en, updated, hours, s.cfg.ReturnURL, true)
		dedupeKey := fmt.Sprintf("payment_reopened.%s.%d", uid(updated.ID), updated.DeadlineAt.Time.UnixNano())
		return notifyWithKey(ctx, q, en.UserID, updated.ID, dedupeKey, "payment_reopened", title, body)
	})
	if err != nil {
		return paymentView{}, err
	}
	return s.view(ctx, enrollment, pgtype.UUID{})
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
