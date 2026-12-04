package config

import (
	"strings"
	"testing"
)

func TestPaymentMockStartupIsolation(t *testing.T) {
	for _, tc := range []struct{ name, key, value string }{
		{"synthetic local", "", ""},
		{"production", "APP_ENV", "production"},
		{"staging", "APP_ENV", "staging"},
		{"remote database", "DATABASE_URL", "postgres://pmrg_app@remote.example.test/pmrg_dev?sslmode=disable"},
		{"dsn override", "DATABASE_URL", "postgres://pmrg_app@127.0.0.1/pmrg_dev?sslmode=disable&host=remote.example.test"},
		{"unexpected database", "DATABASE_URL", "postgres://pmrg_app@127.0.0.1/other?sslmode=disable"},
		{"hosted storage configuration", "SUPABASE_URL", "https://example.supabase.co"},
		{"hosted key", "SUPABASE_ANON_KEY", "fixture"},
		{"cashfree credential", "CASHFREE_CLIENT_ID", "fixture"},
		{"missing test control", "PAYMENT_MOCK_CONTROL", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{
				"DATABASE_URL":     "postgres://pmrg_app@127.0.0.1:5433/pmrg_dev?sslmode=disable",
				"PAYMENT_PROVIDER": "local_mock", "PAYMENT_MOCK_CONTROL": strings.Repeat("t", 32),
				"AUTH_RATE_LIMIT_PER_MIN": "120",
			}
			if tc.key != "" {
				values[tc.key] = tc.value
			}
			cfg, err := LoadFromLookup(func(key string) (string, bool) { v, ok := values[key]; return v, ok })
			if tc.key == "" {
				if err != nil || cfg.Payment.Provider != "local_mock" {
					t.Fatalf("synthetic local startup = %v", err)
				}
			} else if err == nil {
				t.Fatal("unsafe configuration was accepted")
			}
		})
	}
}
