package payments

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/middleware"
)

type action func(*http.Request, actor) (any, error)

func RegisterRoutes(r chi.Router, svc *Service, id *identity.Service, origins []string) {
	auth, csrf := identity.RequireAuth(id), identity.RequireCSRF(origins)
	r.Route("/student/payments", func(r chi.Router) {
		r.Use(auth, csrf, identity.RequireRoles("student"))
		r.Get("/", svc.route("student", svc.candidateList))
		r.Get("/{enrollment}", svc.route("student", svc.detail))
		r.Post("/{enrollment}/checkout", svc.route("student", svc.startCheckout))
		r.Post("/{enrollment}/reconcile", svc.route("student", svc.reconcile))
		r.Get("/receipts/{receipt}", svc.receipt("student"))
		if svc.cfg.Provider == "local_mock" {
			r.Post("/{enrollment}/mock-checkout", svc.route("student", svc.mockCheckout))
		}
	})
	r.Group(func(r chi.Router) {
		r.Use(auth, csrf, identity.RequireRoles("admin"), identity.RequireMFA_AAL2)
		r.Get("/admin/programmes/{programme}/payment-fees", svc.route("admin", svc.feeHistory))
		r.Put("/admin/programmes/{programme}/payment-fees", svc.route("admin", svc.changeFee))
		r.Route("/admin/payments", func(r chi.Router) {
			r.Get("/", svc.route("admin", svc.adminList))
			r.Get("/stats", svc.route("admin", svc.stats))
			r.Get("/exceptions", svc.route("admin", svc.exceptions))
			r.Get("/receipts/{receipt}", svc.receipt("admin"))
			r.Get("/{enrollment}", svc.route("admin", svc.detail))
			r.Post("/{enrollment}/activate", svc.route("admin", svc.activateAction))
			r.Post("/{enrollment}/reconcile", svc.route("admin", svc.reconcile))
			r.Post("/{enrollment}/refunds", svc.route("admin", svc.newRefund))
			r.Post("/refunds/{refund}/approve", svc.route("admin", svc.refundApproval))
			r.Post("/refunds/{refund}/execute", svc.route("admin", svc.refundExecution))
			if svc.cfg.Provider == "local_mock" {
				r.Post("/refunds/{refund}/mock-outcome", svc.route("admin", svc.mockRefund))
			}
		})
	})
	if _, ok := svc.provider.(*cashfree); ok {
		r.Post("/webhooks/payments/cashfree", svc.webhook)
	}
}

func requestActor(r *http.Request, role string) actor {
	u, _ := identity.GetAuthenticatedUser(r.Context())
	return actor{id: pgid(u.UserID), requestID: middleware.GetRequestID(r.Context()), role: role}
}

func (a actor) owner() pgtype.UUID {
	if a.role == "student" {
		return a.id
	}
	return pgtype.UUID{}
}

func (s *Service) route(role string, f action) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		v, err := f(r, requestActor(r, role))
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, v)
	}
}

func (s *Service) writeError(w http.ResponseWriter, r *http.Request, err error) {
	status, code, message := http.StatusConflict, "PAYMENT_CONFLICT", errConflict.Error()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		status, code, message = http.StatusNotFound, "NOT_FOUND", "Payment record not found"
	case errors.Is(err, errInvalid):
		status, code, message = http.StatusBadRequest, "VALIDATION_ERROR", errInvalid.Error()
	case errors.Is(err, errSignature):
		status, code, message = http.StatusUnauthorized, "INVALID_WEBHOOK_SIGNATURE", errSignature.Error()
	case errors.Is(err, errEvent):
		status, code, message = http.StatusBadRequest, "INVALID_PROVIDER_EVENT", errEvent.Error()
	case errors.Is(err, errUnavailable):
		code, message = "PAYMENT_UNAVAILABLE", errUnavailable.Error()
	case errors.Is(err, errExpired):
		code, message = "PAYMENT_WINDOW_EXPIRED", errExpired.Error()
	case errors.Is(err, errCollected):
		code, message = "PAYMENT_ALREADY_COLLECTED", errCollected.Error()
	case errors.Is(err, errBusy):
		code, message = "PAYMENT_VERIFICATION_PENDING", errBusy.Error()
	case errors.Is(err, errPolicy):
		code, message = "REFUND_POLICY_REQUIRED", errPolicy.Error()
	case errors.Is(err, errBalance):
		code, message = "REFUND_BALANCE_EXCEEDED", errBalance.Error()
	case errors.Is(err, errConflict):
	case errors.Is(err, errProvider), errors.Is(err, errProviderNotFound):
		status, code, message = http.StatusServiceUnavailable, "PAYMENT_PROVIDER_UNAVAILABLE", errProvider.Error()
	default:
		status, code, message = http.StatusInternalServerError, "INTERNAL_ERROR", "Payment operation could not be completed"
		if s.logger != nil {
			s.logger.Error("payment_operation_failed", "request_id", middleware.GetRequestID(r.Context()), "error_type", fmt.Sprintf("%T", err))
		}
	}
	httpserver.WriteError(w, r, status, code, message, nil)
}

func parseID(v string) (pgtype.UUID, error) {
	id, err := uuid.Parse(v)
	if err != nil || id == uuid.Nil {
		return pgtype.UUID{}, errInvalid
	}
	return pgid(id), nil
}

func pathID(r *http.Request, name string) (pgtype.UUID, error) { return parseID(chi.URLParam(r, name)) }

func decode(r *http.Request, value any) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, 8193))
	if err != nil || len(data) > 8192 {
		return errInvalid
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return errInvalid
	}
	var extra any
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		return errInvalid
	}
	return nil
}

func (s *Service) candidateList(r *http.Request, a actor) (any, error) {
	ids, err := s.q.CandidatePaymentEnrollments(r.Context(), a.id)
	if err != nil {
		return nil, err
	}
	list := make([]paymentView, 0, len(ids))
	for _, id := range ids {
		v, err := s.view(r.Context(), id, a.id)
		if err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return map[string]any{"payments": list}, nil
}

func (s *Service) detail(r *http.Request, a actor) (any, error) {
	id, err := pathID(r, "enrollment")
	if err != nil {
		return nil, err
	}
	return s.view(r.Context(), id, a.owner())
}

func (s *Service) feeHistory(r *http.Request, _ actor) (any, error) {
	id, err := pathID(r, "programme")
	if err != nil {
		return nil, err
	}
	fees, err := s.q.ProgrammeFeeHistory(r.Context(), id)
	if fees == nil {
		fees = []db.PmrgProgrammePaymentFee{}
	}
	return map[string]any{"fees": fees}, err
}

func (s *Service) changeFee(r *http.Request, a actor) (any, error) {
	id, err := pathID(r, "programme")
	if err != nil {
		return nil, err
	}
	var body struct {
		Amount   int64  `json:"amount_paise"`
		Currency string `json:"currency"`
		Active   *bool  `json:"active"`
	}
	if decode(r, &body) != nil || body.Active == nil {
		return nil, errInvalid
	}
	return s.setFee(r.Context(), a, id, body.Amount, body.Currency, *body.Active)
}

func (s *Service) activateAction(r *http.Request, a actor) (any, error) {
	id, err := pathID(r, "enrollment")
	if err != nil {
		return nil, err
	}
	return s.activate(r.Context(), a, id)
}

func (s *Service) startCheckout(r *http.Request, a actor) (any, error) {
	id, err := pathID(r, "enrollment")
	if err != nil {
		return nil, err
	}
	if r.ContentLength != 0 {
		var unused struct{}
		if err := decode(r, &unused); err != nil {
			return nil, err
		}
	}
	return s.checkout(r.Context(), a, id)
}

func (s *Service) reconcile(r *http.Request, a actor) (any, error) {
	ctx := r.Context()
	enrollment, err := pathID(r, "enrollment")
	if err != nil {
		return nil, err
	}
	if _, err := s.q.PaymentEnrollment(ctx, db.PaymentEnrollmentParams{EnrollmentID: enrollment, Owner: a.owner()}); err != nil {
		return nil, err
	}
	var body struct {
		OrderID string `json:"order_id"`
		Reason  string `json:"reason"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	body.Reason = strings.TrimSpace(body.Reason)
	if a.role == "admin" && (body.Reason == "" || len(body.Reason) > 500) {
		return nil, errInvalid
	}
	oid, err := parseID(body.OrderID)
	if err != nil {
		return nil, err
	}
	order, err := s.q.LookupPaymentOrder(ctx, db.LookupPaymentOrderParams{ID: oid, EnrollmentID: enrollment})
	if err != nil {
		return nil, err
	}
	if a.role == "admin" {
		if err := audit(ctx, s.q, a, "PAYMENT_RECONCILIATION_REQUESTED", "payment_order", oid, map[string]any{"reason": body.Reason}); err != nil {
			return nil, err
		}
	}
	_, err = s.reconcileOrder(ctx, order)
	if err != nil {
		return nil, err
	}
	if a.role == "admin" {
		refunds, err := s.q.RefundsForReconciliation(ctx, oid)
		if err != nil {
			return nil, err
		}
		for _, id := range refunds {
			if err := s.reconcileRefundEvent(ctx, order, uid(id)); err != nil {
				return nil, err
			}
		}
		if err := audit(ctx, s.q, a, "PAYMENT_RECONCILIATION_COMPLETED", "payment_order", oid, nil); err != nil {
			return nil, err
		}
	}
	return s.view(ctx, enrollment, a.owner())
}

func (s *Service) adminList(r *http.Request, _ actor) (any, error) {
	q := r.URL.Query()
	p := db.ListPaymentEnrollmentsParams{Search: strings.TrimSpace(q.Get("search")), StatusFilter: q.Get("status")}
	if len(p.Search) > 150 {
		return nil, errInvalid
	}
	for key, value := range map[string]*pgtype.UUID{"programme": &p.Programme, "cohort": &p.Cohort} {
		if raw := q.Get(key); raw != "" {
			id, err := parseID(raw)
			if err != nil {
				return nil, err
			}
			*value = id
		}
	}
	for key, value := range map[string]*pgtype.Timestamptz{"from": &p.DateFrom, "until": &p.DateUntil} {
		if raw := q.Get(key); raw != "" {
			t, err := time.Parse(time.DateOnly, raw)
			if err != nil {
				return nil, errInvalid
			}
			*value = stamp(t)
		}
	}
	page := 1
	if raw := q.Get("page"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			return nil, errInvalid
		}
		page = n
	}
	p.PageOffset = int32((page - 1) * 50)
	rows, err := s.q.ListPaymentEnrollments(r.Context(), p)
	if rows == nil {
		rows = []db.ListPaymentEnrollmentsRow{}
	}
	return map[string]any{"payments": rows, "page": page, "page_size": 50}, err
}

func (s *Service) stats(r *http.Request, _ actor) (any, error) {
	row, err := s.q.PaymentStats(r.Context(), db.PaymentStatsParams{
		CollectionEnabled: s.provider != nil, MerchantCap: s.cfg.MaximumPaise, MockProvider: s.cfg.Provider == "local_mock",
	})
	if err != nil {
		return nil, err
	}
	gross, _ := new(big.Int).SetString(row.GrossPaise, 10)
	refunded, _ := new(big.Int).SetString(row.RefundedPaise, 10)
	return struct {
		db.PaymentStatsRow
		Net string `json:"net_paise"`
	}{row, new(big.Int).Sub(gross, refunded).String()}, nil
}

func (s *Service) exceptions(r *http.Request, _ actor) (any, error) {
	rows, err := s.q.ListPaymentExceptions(r.Context())
	return map[string]any{"exceptions": rows}, err
}

func (s *Service) newRefund(r *http.Request, a actor) (any, error) {
	enrollment, err := pathID(r, "enrollment")
	if err != nil {
		return nil, err
	}
	var body struct {
		Attempt string `json:"attempt_id"`
		Amount  int64  `json:"amount_paise"`
		Reason  string `json:"reason"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	attempt, err := parseID(body.Attempt)
	if err != nil {
		return nil, err
	}
	return s.requestRefund(r.Context(), a, enrollment, attempt, body.Amount, body.Reason)
}

func (s *Service) refundApproval(r *http.Request, a actor) (any, error) {
	id, err := pathID(r, "refund")
	if err != nil {
		return nil, err
	}
	return s.approveRefund(r.Context(), a, id)
}

func (s *Service) refundExecution(r *http.Request, a actor) (any, error) {
	id, err := pathID(r, "refund")
	if err != nil {
		return nil, err
	}
	return map[string]bool{"accepted": true}, s.executeRefund(r.Context(), a, id)
}

func (s *Service) mockCheckout(r *http.Request, a actor) (any, error) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-PMRG-Mock-Control")), []byte(s.cfg.MockControl)) != 1 {
		return nil, pgx.ErrNoRows
	}
	id, err := pathID(r, "enrollment")
	if err != nil {
		return nil, err
	}
	var body struct {
		Order    string `json:"order_id"`
		Attempt  string `json:"attempt_id"`
		Scenario string `json:"scenario"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	order, err := parseID(body.Order)
	if err != nil {
		return nil, err
	}
	attempt, err := parseID(body.Attempt)
	if err != nil {
		return nil, err
	}
	if err := s.simulate(r.Context(), a.id, id, order, attempt, body.Scenario); err != nil {
		return nil, err
	}
	return s.view(r.Context(), id, a.id)
}

func (s *Service) mockRefund(r *http.Request, _ actor) (any, error) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-PMRG-Mock-Control")), []byte(s.cfg.MockControl)) != 1 {
		return nil, pgx.ErrNoRows
	}
	id, err := pathID(r, "refund")
	if err != nil {
		return nil, err
	}
	var body struct {
		State string `json:"state"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return map[string]bool{"accepted": true}, s.simulateRefund(r.Context(), id, body.State)
}

func (s *Service) webhook(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, webhookBodyLimit))
	if err != nil {
		httpserver.WriteError(w, r, http.StatusRequestEntityTooLarge, "INVALID_WEBHOOK_BODY", "Payment event body could not be read", nil)
		return
	}
	e, err := s.provider.verify(r.Header, raw, time.Now())
	if err == nil {
		err = s.ingest(r.Context(), e)
	}
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}
