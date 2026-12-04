package payments

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

type localMock struct {
	q      *db.Queries
	secret string
}

func (m *localMock) store(ctx context.Context, kind, ref, order string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return m.q.InsertMockPaymentEvidence(ctx, db.InsertMockPaymentEvidenceParams{
		Kind: kind, Ref: ref, OrderRef: order, Data: raw,
	})
}

func (m *localMock) read(ctx context.Context, kind, ref string, dest any) error {
	raw, err := m.q.MockPaymentEvidence(ctx, db.MockPaymentEvidenceParams{Kind: kind, Ref: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return errProviderNotFound
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dest)
}

func (m *localMock) createOrder(ctx context.Context, req createOrder) (providerOrder, error) {
	o := providerOrder{ID: req.ID, Ref: reference("mock_" + req.ID), Amount: req.Amount, Currency: "INR", State: "ACTIVE", Expiry: req.Expiry}
	if err := m.store(ctx, "order", req.ID, req.ID, o); err != nil {
		return providerOrder{}, err
	}
	return m.order(ctx, req.ID)
}

func (m *localMock) order(ctx context.Context, id string) (providerOrder, error) {
	var o providerOrder
	if err := m.read(ctx, "order", id, &o); err != nil {
		return o, err
	}
	if !o.Expiry.After(time.Now()) {
		o.State = "EXPIRED"
	}
	rows, err := m.attempts(ctx, id)
	for _, row := range rows {
		if row.State == "SUCCESS" {
			o.State = "PAID"
		}
	}
	return o, err
}

func (m *localMock) attempts(ctx context.Context, id string) ([]providerAttempt, error) {
	rows, err := m.q.MockPaymentAttempts(ctx, id)
	if err != nil {
		return nil, err
	}
	attempts := make([]providerAttempt, 0, len(rows))
	for _, raw := range rows {
		var a providerAttempt
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		attempts = append(attempts, a)
	}
	return attempts, nil
}

func (m *localMock) createRefund(ctx context.Context, r providerRefund) error {
	r.State = "PENDING"
	r.Ref = reference("mock_" + r.ID)
	return m.store(ctx, "refund", r.ID, r.OrderID, r)
}

func (m *localMock) refund(ctx context.Context, orderID, id string) (providerRefund, error) {
	var r providerRefund
	err := m.read(ctx, "refund", id, &r)
	if err == nil && r.OrderID != orderID {
		return r, errProviderNotFound
	}
	return r, err
}

func (m *localMock) verify(h http.Header, body []byte, now time.Time) (event, error) {
	return verifyEvent(m.secret, h, body, now)
}

func (m *localMock) event(kind, order, refund, attempt string) (event, error) {
	body, err := json.Marshal(map[string]any{"type": kind, "data": map[string]any{
		"order":   map[string]string{"order_id": order},
		"refund":  map[string]string{"order_id": order, "refund_id": refund},
		"payment": map[string]string{"cf_payment_id": attempt},
	}})
	if err != nil {
		return event{}, err
	}
	now := time.Now()
	timestamp := strconv.FormatInt(now.UnixMilli(), 10)
	headers := make(http.Header)
	headers.Set("x-webhook-timestamp", timestamp)
	headers.Set("x-webhook-signature", base64.StdEncoding.EncodeToString(signature(m.secret, timestamp, body)))
	return m.verify(headers, body, now)
}

func newMock(q *db.Queries, control string) *localMock {
	return &localMock{q: q, secret: fmt.Sprintf("%x", sha256.Sum256([]byte("pmrg/mock-payment/webhook/"+control)))}
}
