package payments

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

func TestCashfreeOrderAndRefundContracts(t *testing.T) {
	const order = "d73f4d0a-48d1-4895-a710-6597a55c4a34"
	const refund = "a7cf82cc-aa54-4efa-a1d5-ef5882ddb13f"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-version") != "2026-01-01" || r.Header.Get("x-client-id") != "fixture-id" ||
			r.Header.Get("x-client-secret") != "fixture-secret" {
			t.Error("Cashfree authentication/version headers missing")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /orders", "GET /orders/" + order:
			if r.Method == "POST" {
				raw, _ := io.ReadAll(r.Body)
				if r.Header.Get("x-idempotency-key") != order || !strings.Contains(string(raw), `"order_amount":125.09`) ||
					!strings.Contains(string(raw), `"return_url":"https://portal.example.test/payments"`) {
					t.Error("order request does not preserve amount, return URL or stable idempotency key")
				}
			}
			fmt.Fprintf(w, `{"order_id":%q,"cf_order_id":"301","order_amount":125.09,"order_currency":"INR","order_status":"ACTIVE","payment_session_id":"fixture","order_expiry_time":"2026-12-05T14:00:00+05:30"}`, order)
		case "GET /orders/" + order + "/payments":
			fmt.Fprintf(w, `[{"order_id":%q,"cf_payment_id":9007199254740993,"payment_amount":125.09,"payment_currency":"INR","payment_status":"SUCCESS","payment_completion_time":"2026-12-05T13:00:00+05:30"}]`, order)
		case "POST /orders/" + order + "/refunds", "GET /orders/" + order + "/refunds/" + refund:
			if r.Method == "POST" {
				raw, _ := io.ReadAll(r.Body)
				if r.Header.Get("x-idempotency-key") != refund || !strings.Contains(string(raw), `"refund_amount":125.09`) {
					t.Error("refund request does not preserve amount and stable idempotency key")
				}
			}
			fmt.Fprintf(w, `{"order_id":%q,"refund_id":%q,"cf_refund_id":"402","cf_payment_id":"9007199254740993","refund_amount":125.09,"refund_currency":"INR","refund_status":"SUCCESS"}`, order, refund)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := newCashfree(config.PaymentConfig{Provider: "cashfree_sandbox", ClientID: "fixture-id", Secret: "fixture-secret",
		ReturnURL: "https://portal.example.test/payments", HTTPTimeout: time.Second})
	c.base = srv.URL
	ctx := t.Context()
	o, err := c.createOrder(ctx, createOrder{ID: order, CandidateID: "test", Phone: "9000000000", Amount: 12509, Expiry: time.Now()})
	if err != nil || o.Amount != 12509 || o.ID != order || o.Ref != "301" || o.Session != "fixture" {
		t.Fatalf("create order = %#v, %v", o, err)
	}
	o, err = c.order(ctx, order)
	if err != nil || o.State != "ACTIVE" {
		t.Fatalf("retrieve order = %#v, %v", o, err)
	}
	payments, err := c.attempts(ctx, order)
	if err != nil || len(payments) != 1 || payments[0].ID != "9007199254740993" || payments[0].Completed.IsZero() {
		t.Fatalf("retrieve payments = %#v, %v", payments, err)
	}
	if err := c.createRefund(ctx, providerRefund{OrderID: order, ID: refund, Amount: 12509}); err != nil {
		t.Fatal(err)
	}
	f, err := c.refund(ctx, order, refund)
	if err != nil || f.Ref != "402" || f.Amount != 12509 || f.State != "SUCCESS" {
		t.Fatalf("retrieve refund = %#v, %v", f, err)
	}
	if _, err := c.order(ctx, "missing"); !errors.Is(err, errProviderNotFound) {
		t.Fatalf("missing order error = %v", err)
	}
}

func TestCashfreeTimeoutDoesNotRetryMutation(t *testing.T) {
	requests := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- struct{}{}
		time.Sleep(180 * time.Millisecond)
	}))
	defer srv.Close()
	c := newCashfree(config.PaymentConfig{HTTPTimeout: 100 * time.Millisecond})
	c.base = srv.URL
	if _, err := c.createOrder(t.Context(), createOrder{ID: "test"}); !errors.Is(err, errProvider) {
		t.Fatal(err)
	}
	if len(requests) != 1 {
		t.Fatalf("provider mutation attempts = %d", len(requests))
	}
}

func TestWebhookAuthenticatesExactBodyAndFreshTimestamp(t *testing.T) {
	const secret = "fixture-secret"
	now := time.Now()
	body := []byte(`{"type":"PAYMENT_SUCCESS_WEBHOOK","data":{"order":{"order_id":"order_1","order_amount":100.00}}}`)
	sign := func(at time.Time) http.Header {
		ts := strconv.FormatInt(at.UnixMilli(), 10)
		h := make(http.Header)
		h.Set("x-webhook-timestamp", ts)
		h.Set("x-webhook-signature", base64.StdEncoding.EncodeToString(signature(secret, ts, body)))
		return h
	}
	e, err := verifyEvent(secret, sign(now), body, now)
	if err != nil || e.OrderID != "order_1" || e.Fingerprint == "" {
		t.Fatalf("valid event = %#v, %v", e, err)
	}
	for _, tc := range []struct {
		name    string
		headers http.Header
		payload []byte
	}{
		{"missing signature", http.Header{}, body},
		{"modified raw decimal", sign(now), []byte(strings.Replace(string(body), "100.00", "100", 1))},
		{"past timestamp", sign(now.Add(-6 * time.Minute)), body},
		{"future timestamp", sign(now.Add(2 * time.Minute)), body},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := verifyEvent(secret, tc.headers, tc.payload, now); !errors.Is(err, errSignature) {
				t.Fatalf("signature error = %v", err)
			}
		})
	}
}

func TestProviderMoneyRejectsNonExactOrOverflowingDecimals(t *testing.T) {
	for _, raw := range []string{`1.001`, `-1`, `1e2`, `"1.00"`, `null`, `999999999999999999.99`} {
		var a minorAmount
		if json.Unmarshal([]byte(raw), &a) == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestReceiptPDFRendersVerifiedSnapshot(t *testing.T) {
	data, err := receiptPDF(db.PaymentReceiptRow{Issuer: "PMRG Solution", CandidateName: "Synthetic Candidate",
		ProgrammeName: "Synthetic Programme", Currency: "INR", AmountPaise: 12509, ProviderPaymentID: "98765",
		CompletedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}})
	if err != nil || !strings.HasPrefix(string(data), "%PDF-") || !strings.HasSuffix(strings.TrimSpace(string(data)), "%%EOF") {
		t.Fatalf("receipt was not rendered: %v", err)
	}
}
