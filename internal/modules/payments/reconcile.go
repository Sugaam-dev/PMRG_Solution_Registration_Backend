package payments

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

func exception(ctx context.Context, q *db.Queries, order pgtype.UUID, ref, evidence, code string) error {
	_, err := q.RecordPaymentException(ctx, db.RecordPaymentExceptionParams{
		OrderID: order, OrderRef: ref, EvidenceRef: evidence, Code: code,
	})
	return err
}

func (s *Service) providerIssue(ctx context.Context, order db.PmrgPaymentOrder, code string, err error) error {
	if recordErr := exception(ctx, s.q, order.ID, uid(order.ID), "", code); recordErr != nil {
		return recordErr
	}
	return err
}

func (s *Service) reconcileOrder(ctx context.Context, order db.PmrgPaymentOrder) (providerOrder, error) {
	if s.provider == nil || order.Provider != s.cfg.Provider {
		return providerOrder{}, errUnavailable
	}
	o, err := s.provider.order(ctx, uid(order.ID))
	if err != nil {
		return o, s.providerIssue(ctx, order, "provider_unavailable", err)
	}
	return s.reconcileOrderWithOrder(ctx, order, o)
}

func (s *Service) reconcileOrderWithOrder(ctx context.Context, order db.PmrgPaymentOrder, o providerOrder) (providerOrder, error) {
	b, err := s.q.PaymentObligationForOrder(ctx, order.ID)
	if err != nil {
		return o, err
	}
	ref := uid(order.ID)
	if o.ID != ref || o.Ref == "" || (order.ProviderOrderID.Valid && order.ProviderOrderID.String != string(o.Ref)) {
		return o, s.providerIssue(ctx, order, "order_identity_mismatch", errProvider)
	}
	attempts, err := s.provider.attempts(ctx, ref)
	if err != nil {
		return o, s.providerIssue(ctx, order, "attempts_unavailable", err)
	}
	// Prefer the earliest observed completed successful payment for an unapplied obligation.
	sort.SliceStable(attempts, func(i, j int) bool {
		return !attempts[i].Completed.IsZero() && (attempts[j].Completed.IsZero() || attempts[i].Completed.Before(attempts[j].Completed))
	})
	orderAmountMatches := o.Amount == minorAmount(b.AmountPaise) && o.Currency == b.Currency
	successes := make([]db.PmrgPaymentAttempt, 0, len(attempts))
	err = s.transact(ctx, func(q *db.Queries) error {
		if _, err := q.LockPaymentObligation(ctx, b.EnrollmentID); err != nil {
			return err
		}
		snapshotConflict := false
		for _, a := range attempts {
			if a.OrderID != ref || a.ID == "" || !currencyPattern.MatchString(a.Currency) || !validAttempt(a.State) {
				snapshotConflict = true
				if err := exception(ctx, q, order.ID, ref, string(a.ID), "invalid_attempt_evidence"); err != nil {
					return err
				}
				continue
			}
			row, err := q.RecordPaymentAttempt(ctx, db.RecordPaymentAttemptParams{
				OrderID: order.ID, ProviderPaymentID: string(a.ID), Status: a.State,
				AmountPaise: int64(a.Amount), Currency: a.Currency, CompletedAt: stamp(a.Completed),
			})
			if errors.Is(err, pgx.ErrNoRows) {
				row, err = q.PaymentAttemptByReference(ctx, string(a.ID))
			}
			if err != nil {
				return err
			}
			if row.OrderID != order.ID || (a.State == "SUCCESS" && (row.Currency != a.Currency || row.AmountPaise != int64(a.Amount))) {
				snapshotConflict = true
				if err := exception(ctx, q, order.ID, ref, string(a.ID), "attempt_identity_or_amount_mismatch"); err != nil {
					return err
				}
				continue
			}
			if row.Status == "SUCCESS" {
				successes = append(successes, row)
			}
		}
		flags, err := q.PaymentEvidenceFlags(ctx, order.ID)
		if err != nil {
			return err
		}
		state := "review"
		switch {
		case !orderAmountMatches:
			if err := exception(ctx, q, order.ID, ref, "", "order_amount_or_currency_mismatch"); err != nil {
				return err
			}
		case snapshotConflict:
		case flags.Collected:
			state = "paid"
		case o.State == "ACTIVE" && !o.Expiry.IsZero() && !o.Expiry.After(order.ExpiresAt.Time) &&
			(o.Session != "" || order.Provider == "local_mock"):
			state = "active"
		case (o.State == "EXPIRED" || o.State == "TERMINATED") && !flags.Pending:
			state = "closed"
		default:
			if err := exception(ctx, q, order.ID, ref, "", "provider_state_requires_review"); err != nil {
				return err
			}
		}
		if snapshotConflict {
			successes = successes[:0]
		}
		if err := q.UpdatePaymentOrder(ctx, db.UpdatePaymentOrderParams{ID: order.ID, State: state,
			ProviderOrderID: txt(string(o.Ref))}); err != nil {
			return err
		}
		for _, code := range []string{"provider_unavailable", "attempts_unavailable", "order_creation_unknown"} {
			if err := q.ResolvePaymentExceptions(ctx, db.ResolvePaymentExceptionsParams{OrderID: order.ID, Code: code}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return o, err
	}
	var processingErr error
	for _, a := range successes {
		if err := s.applyEvidence(ctx, b, order, a, orderAmountMatches); err != nil {
			processingErr = errors.Join(processingErr, s.providerIssue(ctx, order, "admission_application_failed", err))
		}
		en, err := s.q.PaymentEnrollment(ctx, db.PaymentEnrollmentParams{EnrollmentID: b.EnrollmentID})
		if err != nil {
			return o, err
		}
		if err := s.ensureReceipt(ctx, en, a); err != nil {
			processingErr = errors.Join(processingErr, s.providerIssue(ctx, order, "receipt_generation_pending", err))
		}
	}
	if processingErr != nil {
		return o, processingErr
	}
	if len(successes) > 0 {
		for _, code := range []string{"admission_application_failed", "receipt_generation_pending"} {
			if err := s.q.ResolvePaymentExceptions(ctx, db.ResolvePaymentExceptionsParams{OrderID: order.ID, Code: code}); err != nil {
				return o, err
			}
		}
	}
	return o, nil
}

func validAttempt(state string) bool {
	switch state {
	case "SUCCESS", "PENDING", "FAILED", "USER_DROPPED", "VOID", "CANCELLED", "NOT_ATTEMPTED":
		return true
	}
	return false
}

func (s *Service) applyEvidence(ctx context.Context, b db.PmrgPaymentObligation, order db.PmrgPaymentOrder, a db.PmrgPaymentAttempt, orderAmountMatches bool) error {
	return s.transact(ctx, func(q *db.Queries) error {
		en, r, err := lockAdmission(ctx, q, b.EnrollmentID, pgtype.UUID{})
		if err != nil {
			return err
		}
		b, err = q.LockPaymentObligation(ctx, b.EnrollmentID)
		if err != nil {
			return err
		}
		if b.AppliedAttemptID == a.ID {
			return nil
		}
		code := ""
		switch {
		case !orderAmountMatches || a.AmountPaise != b.AmountPaise || a.Currency != b.Currency:
			code = "payment_amount_or_currency_mismatch"
		case b.AppliedAttemptID.Valid:
			code = "duplicate_successful_payment"
		case !a.CompletedAt.Valid || a.CompletedAt.Time.Before(b.AvailableAt.Time) || a.CompletedAt.Time.After(time.Now()):
			code = "payment_completion_time_unverified"
		case a.CompletedAt.Time.After(b.DeadlineAt.Time):
			code = "late_payment"
		case !eligible(en, r) || r.ID != b.ReservationID || !r.PaymentDeadlineAt.Valid ||
			!r.PaymentDeadlineAt.Time.Equal(b.DeadlineAt.Time):
			code = "reservation_requires_review"
		}
		if code != "" {
			if err := exception(ctx, q, order.ID, uid(order.ID), a.ProviderPaymentID, code); err != nil {
				return err
			}
			return notify(ctx, q, en.UserID, a.ID, "payment_review", "Payment verification update",
				"Your payment requires review. Check your internship Payments page for updates.")
		}
		if err := q.ResolveAttemptTimingException(ctx, db.ResolveAttemptTimingExceptionParams{
			OrderID: order.ID, EvidenceRef: a.ProviderPaymentID,
		}); err != nil {
			return err
		}
		n, err := q.ConfirmPaymentReservation(ctx, r.ID)
		if err = requireChange(n, err); err != nil {
			return err
		}
		n, err = q.MoveReservedSeatToConfirmed(ctx, en.CohortID)
		if err = requireChange(n, err); err != nil {
			return err
		}
		n, err = q.MarkAdmissionPaymentComplete(ctx, en.ID)
		if err = requireChange(n, err); err != nil {
			return err
		}
		if err := q.ApplyPaymentAttempt(ctx, db.ApplyPaymentAttemptParams{ID: b.ID, AppliedAttemptID: a.ID}); err != nil {
			return err
		}
		if err := audit(ctx, q, actor{}, "ADMISSION_PAYMENT_APPLIED", "payment_obligation", b.ID,
			map[string]any{"attempt_id": uid(a.ID), "amount_paise": a.AmountPaise}); err != nil {
			return err
		}
		return notify(ctx, q, en.UserID, a.ID, "payment_verified", "Admission payment verified",
			"Your payment has been verified and your internship seat is confirmed.")
	})
}

func requireChange(count int64, err error) error {
	if err != nil {
		return err
	}
	if count != 1 {
		return errConflict
	}
	return nil
}

func (s *Service) ensureReceipt(ctx context.Context, en db.PaymentEnrollmentRow, a db.PmrgPaymentAttempt) error {
	if a.Status != "SUCCESS" || a.Currency != "INR" || !a.CompletedAt.Valid {
		return nil
	}
	return s.transact(ctx, func(q *db.Queries) error {
		count, err := q.InsertPaymentReceipt(ctx, db.InsertPaymentReceiptParams{AttemptID: a.ID, Issuer: s.cfg.ReceiptIssuer})
		if err != nil || count == 0 {
			return err
		}
		return notify(ctx, q, en.UserID, a.ID, "payment_receipt_available", "Payment receipt available",
			"Download your receipt from your internship Payments page.")
	})
}

func (s *Service) ingest(ctx context.Context, e event) error {
	args := db.RecordPaymentEventParams{Provider: s.cfg.Provider, Fingerprint: e.Fingerprint,
		OrderRef: e.OrderID, EventType: e.Type, RefundRef: txt(e.RefundID), SignedAt: stamp(e.SignedAt)}
	if err := s.q.RecordPaymentEvent(ctx, args); err != nil {
		return err
	}
	row, err := s.q.PaymentEvent(ctx, db.PaymentEventParams{Provider: args.Provider, Fingerprint: args.Fingerprint})
	if err != nil || row.ProcessedAt.Valid {
		return err
	}
	return s.processEvent(ctx, row)
}

func (s *Service) processEvent(ctx context.Context, e db.PmrgPaymentProviderEvent) error {
	var id pgtype.UUID
	if parsed, err := uuid.Parse(e.OrderRef); err == nil {
		id = pgid(parsed)
	}
	order, err := s.q.PaymentOrderByID(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows) || err == nil && order.Provider != s.cfg.Provider:
		if err := exception(ctx, s.q, pgtype.UUID{}, e.OrderRef, e.RefundRef.String, "unknown_provider_order"); err != nil {
			return err
		}
	case err != nil:
		return err
	case e.RefundRef.Valid:
		if err := s.reconcileRefundEvent(ctx, order, e.RefundRef.String); err != nil {
			return err
		}
	default:
		if _, err := s.reconcileOrder(ctx, order); err != nil {
			return err
		}
	}
	return s.q.CompletePaymentEvent(ctx, db.CompletePaymentEventParams{Provider: e.Provider, Fingerprint: e.Fingerprint})
}
