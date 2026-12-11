package payments

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

type paymentView struct {
	EnrollmentID     pgtype.UUID                          `json:"enrollment_id"`
	ProgrammeID      pgtype.UUID                          `json:"programme_id"`
	Programme        string                               `json:"programme"`
	Cohort           string                               `json:"cohort"`
	Selection        string                               `json:"selection"`
	Reservation      string                               `json:"reservation"`
	Status           string                               `json:"status"`
	CanActivate      bool                                 `json:"can_activate"`
	CanReopen        bool                                 `json:"can_reopen"`
	Provider         string                               `json:"provider"`
	Obligation       *db.PmrgPaymentObligation            `json:"obligation,omitempty"`
	Order            *orderView                           `json:"order,omitempty"`
	Attempts         []db.PaymentAttemptsForEnrollmentRow `json:"attempts"`
	Refunds          []refundView                         `json:"refunds"`
	Exceptions       []db.PmrgPaymentException            `json:"exceptions,omitempty"`
	MayExecuteRefund bool                                 `json:"synthetic_refunds_enabled,omitempty"`
}

type orderView struct {
	ID        pgtype.UUID `json:"id"`
	Reference pgtype.Text `json:"provider_order_id"`
	State     string      `json:"state"`
}

type refundView struct {
	ID        pgtype.UUID `json:"id"`
	AttemptID pgtype.UUID `json:"attempt_id"`
	Amount    int64       `json:"amount_paise"`
	State     string      `json:"state"`
}

func (s *Service) view(ctx context.Context, enrollment, owner pgtype.UUID) (paymentView, error) {
	var v paymentView
	en, err := s.q.PaymentEnrollment(ctx, db.PaymentEnrollmentParams{EnrollmentID: enrollment, Owner: owner})
	if err != nil {
		return v, err
	}
	v = paymentView{EnrollmentID: en.ID, ProgrammeID: en.ProgrammeID, Programme: en.ProgrammeName,
		Cohort: en.CohortName, Selection: en.Decision, Reservation: en.ReservationStatus,
		Status: "unavailable", Provider: s.cfg.Provider, Attempts: []db.PaymentAttemptsForEnrollmentRow{}, Refunds: []refundView{}}
	b, err := s.q.PaymentObligation(ctx, en.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		if v.Selection != "selected" || v.Reservation != "reserved" {
			return v, nil
		}
		f, err := s.q.LatestProgrammeFee(ctx, en.ProgrammeID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			v.Status = "fee_missing"
		case err != nil:
			return v, err
		case !f.Active:
			v.Status = "fee_missing"
		case s.provider != nil && en.ReservationDurationHours.Valid && f.AmountPaise <= s.cfg.MaximumPaise &&
			(s.cfg.Provider == "local_mock" || en.Phone.Valid && en.Phone.String != "") &&
			en.OnboardingStage == "selected" && (en.ApplicationStatus == "submitted" || en.ApplicationStatus == "under_review"):
			v.CanActivate = !owner.Valid
			v.Status = "awaiting_activation"
		}
		return v, nil
	}
	if err != nil {
		return v, err
	}
	v.Obligation = &b
	o, err := s.q.LatestPaymentOrder(ctx, b.ID)
	if err == nil {
		v.Order = &orderView{ID: o.ID, Reference: o.ProviderOrderID, State: o.State}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return v, err
	}
	rows, err := s.q.PaymentAttemptsForEnrollment(ctx, enrollment)
	if err != nil {
		return v, err
	}
	v.Attempts = append(v.Attempts, rows...)
	refunds, err := s.q.RefundsForEnrollment(ctx, enrollment)
	if err != nil {
		return v, err
	}
	for _, refund := range refunds {
		v.Refunds = append(v.Refunds, refundView{ID: refund.ID, AttemptID: refund.AttemptID, Amount: refund.AmountPaise, State: refund.State})
	}
	if !owner.Valid {
		v.Exceptions, err = s.q.PaymentExceptionsForEnrollment(ctx, enrollment)
		if err != nil {
			return v, err
		}
		v.MayExecuteRefund = s.cfg.Provider == "local_mock" && s.cfg.SyntheticRefunds
	}
	collected, pending := false, false
	for _, a := range rows {
		collected = collected || a.Status == "SUCCESS"
		pending = pending || a.Status == "PENDING"
	}
	switch {
	case b.AdmissionPaidAt.Valid:
		v.Status = "admitted"
	case collected || o.State == "review" || o.State == "paid":
		v.Status = "review"
	case !b.DeadlineAt.Time.After(time.Now()):
		v.Status = "expired"
	case s.provider == nil || (o.Provider != "" && o.State != "closed" && o.Provider != s.cfg.Provider):
		v.Status = "provider_unavailable"
	case o.State == "creating" || pending:
		v.Status = "verification_pending"
	default:
		v.Status = "payable"
	}
	if !owner.Valid && v.Status == "expired" && !pending && o.State != "review" && o.State != "paid" &&
		s.provider != nil && (o.Provider == "" || o.State == "closed" || o.Provider == s.cfg.Provider) &&
		en.Decision == "selected" && en.ReservationStatus == "reserved" && en.ReservationID == b.ReservationID &&
		en.OnboardingStage == "selected" && (en.ApplicationStatus == "submitted" || en.ApplicationStatus == "under_review") &&
		(s.cfg.Provider == "local_mock" || (en.Phone.Valid && strings.TrimSpace(en.Phone.String) != "")) {
		v.CanReopen = true
	}
	return v, nil
}
