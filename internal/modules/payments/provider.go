package payments

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
)

const cashfreeVersion = "2026-01-01"
const webhookBodyLimit = 128 << 10

var (
	errProviderNotFound = errors.New("provider record not found")
	errProvider         = errors.New("provider operation could not be verified")
	errSignature        = errors.New("invalid webhook signature or timestamp")
	errEvent            = errors.New("invalid provider event")
	refPattern          = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
	amountPattern       = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]{1,2})?$`)
	currencyPattern     = regexp.MustCompile(`^[A-Z]{3}$`)
)

type minorAmount int64

func (a minorAmount) MarshalJSON() ([]byte, error) {
	return []byte(fmt.Sprintf("%d.%02d", a/100, a%100)), nil
}

func (a *minorAmount) UnmarshalJSON(raw []byte) error {
	value := string(raw)
	if !amountPattern.MatchString(value) {
		return errProvider
	}
	whole, fraction, _ := strings.Cut(value, ".")
	padded := (fraction + "00")[:2]
	n, err := strconv.ParseInt(whole+padded, 10, 64)
	if err != nil {
		return errProvider
	}
	*a = minorAmount(n)
	return nil
}

type reference string

func (r *reference) UnmarshalJSON(raw []byte) error {
	v := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &v); err != nil {
			return errProvider
		}
	}
	if !refPattern.MatchString(v) || v == "null" || v == "true" || v == "false" {
		return errProvider
	}
	*r = reference(v)
	return nil
}

type providerOrder struct {
	ID       string      `json:"order_id"`
	Ref      reference   `json:"cf_order_id"`
	Amount   minorAmount `json:"order_amount"`
	Currency string      `json:"order_currency"`
	State    string      `json:"order_status"`
	Session  string      `json:"payment_session_id"`
	Expiry   time.Time   `json:"order_expiry_time"`
}

type providerAttempt struct {
	OrderID   string      `json:"order_id"`
	ID        reference   `json:"cf_payment_id"`
	Amount    minorAmount `json:"payment_amount"`
	Currency  string      `json:"payment_currency"`
	State     string      `json:"payment_status"`
	Completed time.Time   `json:"payment_completion_time"`
}

type providerRefund struct {
	OrderID   string      `json:"order_id"`
	ID        string      `json:"refund_id"`
	Ref       reference   `json:"cf_refund_id"`
	PaymentID reference   `json:"cf_payment_id"`
	Amount    minorAmount `json:"refund_amount"`
	Currency  string      `json:"refund_currency"`
	State     string      `json:"refund_status"`
}

type createOrder struct {
	ID, CandidateID, Phone string
	Amount                 minorAmount
	Expiry                 time.Time
}

type provider interface {
	createOrder(context.Context, createOrder) (providerOrder, error)
	order(context.Context, string) (providerOrder, error)
	attempts(context.Context, string) ([]providerAttempt, error)
	createRefund(context.Context, providerRefund) error
	refund(context.Context, string, string) (providerRefund, error)
	verify(http.Header, []byte, time.Time) (event, error)
}

type cashfree struct {
	base   string
	client *http.Client
	cfg    config.PaymentConfig
}

func newCashfree(cfg config.PaymentConfig) *cashfree {
	base := "https://sandbox.cashfree.com/pg"
	if cfg.Provider == "cashfree_production" {
		base = "https://api.cashfree.com/pg"
	}
	return &cashfree{base: base, cfg: cfg, client: &http.Client{
		Timeout:       cfg.HTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *cashfree) call(ctx context.Context, method, path, id string, body, result any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return errProvider
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return errProvider
	}
	req.Header.Set("x-api-version", cashfreeVersion)
	req.Header.Set("x-client-id", c.cfg.ClientID)
	req.Header.Set("x-client-secret", c.cfg.Secret)
	req.Header.Set("Accept", "application/json")
	if id != "" {
		req.Header.Set("x-request-id", id)
		req.Header.Set("x-idempotency-key", id)
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return errProvider
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errProviderNotFound
	}
	if resp.StatusCode/100 != 2 {
		return errProvider
	}
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, result) != nil {
		return errProvider
	}
	return nil
}

func (c *cashfree) createOrder(ctx context.Context, req createOrder) (providerOrder, error) {
	var out providerOrder
	body := struct {
		ID       string            `json:"order_id"`
		Amount   minorAmount       `json:"order_amount"`
		Currency string            `json:"order_currency"`
		Customer map[string]string `json:"customer_details"`
		Meta     map[string]string `json:"order_meta"`
		Expiry   string            `json:"order_expiry_time"`
	}{
		ID: req.ID, Amount: req.Amount, Currency: "INR",
		Customer: map[string]string{"customer_id": req.CandidateID, "customer_phone": req.Phone},
		Meta:     map[string]string{"return_url": c.cfg.ReturnURL, "notify_url": c.cfg.WebhookURL},
		Expiry:   req.Expiry.UTC().Format(time.RFC3339),
	}
	err := c.call(ctx, http.MethodPost, "/orders", req.ID, body, &out)
	return out, err
}

func (c *cashfree) order(ctx context.Context, id string) (providerOrder, error) {
	var result providerOrder
	err := c.call(ctx, http.MethodGet, "/orders/"+url.PathEscape(id), "", nil, &result)
	return result, err
}

func (c *cashfree) attempts(ctx context.Context, id string) ([]providerAttempt, error) {
	var result []providerAttempt
	err := c.call(ctx, http.MethodGet, "/orders/"+url.PathEscape(id)+"/payments", "", nil, &result)
	return result, err
}

func (c *cashfree) createRefund(ctx context.Context, r providerRefund) error {
	body := struct {
		Amount minorAmount `json:"refund_amount"`
		ID     string      `json:"refund_id"`
		Speed  string      `json:"refund_speed"`
	}{r.Amount, r.ID, "STANDARD"}
	var result providerRefund
	return c.call(ctx, http.MethodPost, "/orders/"+url.PathEscape(r.OrderID)+"/refunds", r.ID, body, &result)
}

func (c *cashfree) refund(ctx context.Context, orderID, id string) (providerRefund, error) {
	var result providerRefund
	err := c.call(ctx, http.MethodGet, "/orders/"+url.PathEscape(orderID)+"/refunds/"+url.PathEscape(id), "", nil, &result)
	return result, err
}

type event struct {
	OrderID, RefundID, Type, Fingerprint string
	SignedAt                             time.Time
}

func (c *cashfree) verify(h http.Header, body []byte, now time.Time) (event, error) {
	return verifyEvent(c.cfg.Secret, h, body, now)
}

func signature(secret, timestamp string, body []byte) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write(body)
	return mac.Sum(nil)
}

func verifyEvent(secret string, h http.Header, body []byte, now time.Time) (event, error) {
	timestamp := h.Get("x-webhook-timestamp")
	ms, err := strconv.ParseInt(timestamp, 10, 64)
	signedAt := time.UnixMilli(ms)
	sig, sigErr := base64.StdEncoding.DecodeString(h.Get("x-webhook-signature"))
	if err != nil || len(timestamp) != 13 || sigErr != nil || len(sig) != sha256.Size ||
		!hmac.Equal(sig, signature(secret, timestamp, body)) ||
		signedAt.After(now.Add(time.Minute)) || signedAt.Before(now.Add(-5*time.Minute)) {
		return event{}, errSignature
	}
	var data struct {
		Type string `json:"type"`
		Data struct {
			Order struct {
				ID string `json:"order_id"`
			} `json:"order"`
			Refund struct {
				OrderID string `json:"order_id"`
				ID      string `json:"refund_id"`
			} `json:"refund"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &data) != nil {
		return event{}, errEvent
	}
	e := event{Type: data.Type, SignedAt: signedAt, Fingerprint: fmt.Sprintf("%x", sha256.Sum256(body))}
	switch data.Type {
	case "PAYMENT_SUCCESS_WEBHOOK", "PAYMENT_FAILED_WEBHOOK", "PAYMENT_USER_DROPPED_WEBHOOK":
		e.OrderID = data.Data.Order.ID
	case "REFUND_STATUS_WEBHOOK":
		e.OrderID, e.RefundID = data.Data.Refund.OrderID, data.Data.Refund.ID
		if !refPattern.MatchString(e.RefundID) {
			return event{}, errEvent
		}
	default:
		return event{}, errEvent
	}
	if !refPattern.MatchString(e.OrderID) {
		return event{}, errEvent
	}
	return e, nil
}
