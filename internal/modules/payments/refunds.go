package payments

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

const syntheticPolicy = "local_synthetic_full_refund"

func (s *Service) requestRefund(ctx context.Context, a actor, enrollment, attempt pgtype.UUID, amount int64, reason string) (db.PmrgPaymentRefund, error) {
	var out db.PmrgPaymentRefund
	reason = strings.TrimSpace(reason)
	if amount <= 0 || len(reason) == 0 || len(reason) > 1000 {
		return out, errInvalid
	}
	err := s.transact(ctx, func(q *db.Queries) error {
		original, err := q.LockVerifiedPaymentAttempt(ctx, db.LockVerifiedPaymentAttemptParams{ID: attempt, EnrollmentID: enrollment})
		if err != nil {
			return err
		}
		allocated, err := q.RefundAllocatedBalance(ctx, attempt)
		if err != nil {
			return err
		}
		if amount > original.AmountPaise-allocated {
			return errBalance
		}
		out, err = q.InsertRefundRequest(ctx, db.InsertRefundRequestParams{
			AttemptID: attempt, AmountPaise: amount, Reason: reason, RequestedBy: a.id,
		})
		if err != nil {
			return err
		}
		return audit(ctx, q, a, "REFUND_REQUESTED", "payment_refund", out.ID,
			map[string]any{"attempt_id": uid(attempt), "amount_paise": amount})
	})
	return out, err
}

func (s *Service) approveRefund(ctx context.Context, a actor, id pgtype.UUID) (db.PmrgPaymentRefund, error) {
	var out db.PmrgPaymentRefund
	r, err := s.q.RefundByID(ctx, id)
	if err != nil {
		return out, err
	}
	if !s.syntheticRefundAllowed(r) {
		return out, errPolicy
	}
	err = s.transact(ctx, func(q *db.Queries) error {
		var err error
		out, err = q.ApprovePaymentRefund(ctx, db.ApprovePaymentRefundParams{ID: id, ApprovedBy: a.id, Policy: txt(syntheticPolicy)})
		if errors.Is(err, pgx.ErrNoRows) {
			return errConflict
		}
		if err != nil {
			return err
		}
		return audit(ctx, q, a, "REFUND_APPROVED", "payment_refund", id,
			map[string]any{"policy": syntheticPolicy, "amount_paise": r.AmountPaise})
	})
	return out, err
}

func (s *Service) syntheticRefundAllowed(r db.RefundByIDRow) bool {
	_, mock := s.provider.(*localMock)
	return mock && s.cfg.SyntheticRefunds && r.Provider == "local_mock" && r.AmountPaise == r.PaidPaise
}

func (s *Service) executeRefund(ctx context.Context, a actor, id pgtype.UUID) error {
	r, err := s.q.RefundByID(ctx, id)
	if err != nil {
		return err
	}
	if !s.syntheticRefundAllowed(r) || r.Policy.String != syntheticPolicy || !r.ApprovedBy.Valid {
		return errPolicy
	}
	if r.State == "verified" {
		return nil
	}
	if r.State != "approved" && r.State != "processing" {
		return errConflict
	}
	orderID, refundID := uid(r.MerchantOrderID), uid(id)
	if r.State == "processing" {
		err := s.refreshRefund(ctx, r)
		if !errors.Is(err, errProviderNotFound) {
			return err
		}
	}
	err = s.transact(ctx, func(q *db.Queries) error {
		if _, err := q.ClaimPaymentRefund(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return errBusy
		} else if err != nil {
			return err
		}
		return audit(ctx, q, a, "REFUND_EXECUTION_STAGED", "payment_refund", id, nil)
	})
	if err != nil {
		return err
	}
	err = s.provider.createRefund(ctx, providerRefund{OrderID: orderID, ID: refundID,
		PaymentID: reference(r.ProviderPaymentID), Amount: minorAmount(r.AmountPaise), Currency: "INR"})
	if err != nil {
		if e := exception(ctx, s.q, r.OrderID, orderID, refundID, "refund_creation_unknown"); e != nil {
			return e
		}
		return err
	}
	r.State = "processing"
	return s.refreshRefund(ctx, r)
}

func (s *Service) reconcileRefundEvent(ctx context.Context, order db.PmrgPaymentOrder, ref string) error {
	id, err := uuid.Parse(ref)
	if err != nil {
		return exception(ctx, s.q, order.ID, uid(order.ID), ref, "unmatched_provider_refund")
	}
	r, err := s.q.RefundByID(ctx, pgid(id))
	if errors.Is(err, pgx.ErrNoRows) || err == nil && r.OrderID != order.ID {
		return exception(ctx, s.q, order.ID, uid(order.ID), ref, "unmatched_provider_refund")
	}
	if err != nil {
		return err
	}
	return s.refreshRefund(ctx, r)
}

func (s *Service) refreshRefund(ctx context.Context, r db.RefundByIDRow) error {
	if s.provider == nil || r.Provider != s.cfg.Provider {
		return errUnavailable
	}
	orderRef, refundRef := uid(r.MerchantOrderID), uid(r.ID)
	p, err := s.provider.refund(ctx, orderRef, refundRef)
	if err != nil {
		return err
	}
	if p.Ref == "" || p.ID != refundRef || p.OrderID != orderRef || string(p.PaymentID) != r.ProviderPaymentID ||
		int64(p.Amount) != r.AmountPaise || p.Currency != "INR" ||
		(r.ProviderRefundID.Valid && r.ProviderRefundID.String != string(p.Ref)) || !r.ApprovedBy.Valid {
		return exception(ctx, s.q, r.OrderID, orderRef, refundRef, "refund_evidence_mismatch")
	}
	state := ""
	switch p.State {
	case "SUCCESS":
		state = "verified"
	case "FAILED", "CANCELLED":
		state = "failed"
	case "PENDING", "ONHOLD":
		return nil
	default:
		return exception(ctx, s.q, r.OrderID, orderRef, refundRef, "refund_state_requires_review")
	}
	return s.transact(ctx, func(q *db.Queries) error {
		n, err := q.UpdatePaymentRefundStatus(ctx, db.UpdatePaymentRefundStatusParams{
			ID: r.ID, State: state, ProviderRefundID: txt(string(p.Ref)),
		})
		if err != nil || n == 0 {
			return err
		}
		if err := audit(ctx, q, actor{}, "REFUND_PROVIDER_VERIFIED", "payment_refund", r.ID,
			map[string]any{"provider_state": p.State}); err != nil {
			return err
		}
		return notify(ctx, q, r.UserID, r.ID, "payment_refund_"+state, "Admission refund update",
			"Visit your internship Payments page for the refund outcome.")
	})
}

func (s *Service) simulate(ctx context.Context, owner, enrollment, orderID, attemptID pgtype.UUID, scenario string) error {
	m, ok := s.provider.(*localMock)
	if !ok {
		return errUnavailable
	}
	if _, err := s.q.PaymentEnrollment(ctx, db.PaymentEnrollmentParams{EnrollmentID: enrollment, Owner: owner}); err != nil {
		return err
	}
	order, err := s.q.LookupPaymentOrder(ctx, db.LookupPaymentOrderParams{ID: orderID, EnrollmentID: enrollment})
	if err != nil {
		return err
	}
	if order.Provider != "local_mock" || !order.ProviderOrderID.Valid {
		return errConflict
	}
	mockOrder, err := m.order(ctx, uid(order.ID))
	if err != nil {
		return err
	}
	a := providerAttempt{OrderID: mockOrder.ID, ID: reference("mock_" + uid(attemptID)),
		Amount: mockOrder.Amount, Currency: mockOrder.Currency, State: "SUCCESS", Completed: time.Now().UTC()}
	kind := "PAYMENT_SUCCESS_WEBHOOK"
	switch scenario {
	case "success", "success_without_webhook":
	case "failed":
		a.State, kind = "FAILED", "PAYMENT_FAILED_WEBHOOK"
	case "pending":
		a.State, a.Completed = "PENDING", time.Time{}
	case "wrong_amount":
		a.Amount--
	case "wrong_currency":
		a.Currency = "USD"
	case "abandoned":
		return nil
	default:
		return errInvalid
	}
	if err := m.store(ctx, "attempt", string(a.ID), a.OrderID, a); err != nil {
		return err
	}
	if scenario == "success_without_webhook" || scenario == "pending" {
		return nil
	}
	e, err := m.event(kind, a.OrderID, "", string(a.ID))
	if err != nil {
		return err
	}
	return s.ingest(ctx, e)
}

func (s *Service) simulateRefund(ctx context.Context, id pgtype.UUID, state string) error {
	r, err := s.q.RefundByID(ctx, id)
	if err != nil {
		return err
	}
	if !s.syntheticRefundAllowed(r) || r.Policy.String != syntheticPolicy {
		return errPolicy
	}
	if state != "SUCCESS" && state != "FAILED" && state != "PENDING" {
		return errInvalid
	}
	m := s.provider.(*localMock)
	orderRef, refundRef := uid(r.MerchantOrderID), uid(id)
	raw, err := m.q.MockPaymentEvidence(ctx, db.MockPaymentEvidenceParams{Kind: "refund", Ref: refundRef})
	if err != nil {
		return err
	}
	var p providerRefund
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	if p.State != "SUCCESS" && p.State != state {
		p.State = state
		updated, err := json.Marshal(p)
		if err != nil {
			return err
		}
		n, err := m.q.ChangeMockPaymentEvidence(ctx, db.ChangeMockPaymentEvidenceParams{
			Kind: "refund", Ref: refundRef, OldData: raw, NewData: updated,
		})
		if err = requireChange(n, err); err != nil {
			return err
		}
	}
	e, err := m.event("REFUND_STATUS_WEBHOOK", orderRef, refundRef, state)
	if err != nil {
		return err
	}
	return s.ingest(ctx, e)
}
