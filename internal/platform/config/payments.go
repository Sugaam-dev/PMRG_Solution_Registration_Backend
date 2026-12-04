package config

import (
	"errors"
	"net/url"
	"strings"
	"time"
)

// PaymentConfig is deliberately omitted from Config.LogValue.
type PaymentConfig struct {
	Provider, ClientID, Secret, ReturnURL, WebhookURL, MockControl, ReceiptIssuer string
	HTTPTimeout                                                                   time.Duration
	MaximumPaise                                                                  int64
	SyntheticRefunds                                                              bool
}

func loadPayments(c Config, get func(string, string) string) (PaymentConfig, error) {
	p := PaymentConfig{
		Provider:      get("PAYMENT_PROVIDER", "disabled"),
		ClientID:      get("CASHFREE_CLIENT_ID", ""),
		Secret:        get("CASHFREE_CLIENT_SECRET", ""),
		ReturnURL:     get("CASHFREE_RETURN_URL", ""),
		WebhookURL:    get("CASHFREE_WEBHOOK_URL", ""),
		MockControl:   get("PAYMENT_MOCK_CONTROL", ""),
		ReceiptIssuer: get("PAYMENT_RECEIPT_ISSUER", "PMRG Solution"),
	}
	var err error
	p.SyntheticRefunds, err = parseBool(get("PAYMENT_SYNTHETIC_REFUNDS", "false"), "PAYMENT_SYNTHETIC_REFUNDS")
	if err != nil {
		return p, err
	}
	p.HTTPTimeout, err = parsePositiveDuration(get("PAYMENT_HTTP_TIMEOUT", "5s"), "PAYMENT_HTTP_TIMEOUT")
	if err != nil || p.HTTPTimeout > 8*time.Second {
		return p, errors.New("PAYMENT_HTTP_TIMEOUT must be positive and at most 8s")
	}
	if strings.TrimSpace(p.ReceiptIssuer) == "" || len(p.ReceiptIssuer) > 150 || strings.ContainsAny(p.ReceiptIssuer, "\r\n") {
		return p, errors.New("invalid PAYMENT_RECEIPT_ISSUER")
	}
	const safePaise = 9007199254740991
	p.MaximumPaise = safePaise
	if p.Provider != "local_mock" && (p.MockControl != "" || p.SyntheticRefunds) {
		return p, errors.New("synthetic payment controls require PAYMENT_PROVIDER=local_mock")
	}
	switch p.Provider {
	case "disabled":
		return p, nil
	case "local_mock":
		dsn, parseErr := url.Parse(c.DatabaseURL)
		if (c.AppEnv != "local" && c.AppEnv != "test") || c.AuthProvider != "local_test" ||
			(c.HTTPHost != "127.0.0.1" && c.HTTPHost != "localhost") ||
			c.StorageProvider != "local" || c.SupabaseURL != "" || c.SupabaseServiceRoleKey != "" ||
			c.SupabaseAnonKey != "" || p.ClientID != "" || p.Secret != "" || p.ReturnURL != "" || p.WebhookURL != "" ||
			len(p.MockControl) < 32 || parseErr != nil || dsn.RawQuery != "sslmode=disable" ||
			ValidateLocalDevSeedDatabaseURL(c.DatabaseURL) != nil {
			return p, errors.New("mock payments require synthetic auth and storage, a verified local database, a separate control token, and no hosted provider configuration")
		}
	case "cashfree_sandbox", "cashfree_production":
		if (p.Provider == "cashfree_production") != (c.AppEnv == "production") ||
			p.ClientID == "" || p.Secret == "" ||
			!safePaymentURL(p.ReturnURL, "/payments") || !safePaymentURL(p.WebhookURL, "/api/v1/webhooks/payments/cashfree") {
			return p, errors.New("Cashfree requires explicit matching environment, client credentials and HTTPS payment endpoints")
		}
		p.MaximumPaise, err = parseInt64(get("CASHFREE_MAX_ORDER_PAISE", ""), "CASHFREE_MAX_ORDER_PAISE")
		if err != nil || p.MaximumPaise < 100 || p.MaximumPaise > safePaise {
			return p, errors.New("configure CASHFREE_MAX_ORDER_PAISE to the merchant account limit in integer paise")
		}
	default:
		return p, errors.New("unsupported PAYMENT_PROVIDER")
	}
	return p, nil
}

func safePaymentURL(raw, path string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		u.Path == path && u.RawPath == "" && u.RawQuery == "" && u.Fragment == ""
}
