package config

import (
	"bytes"
	"log/slog"
	"maps"
	"strings"
	"testing"
)

func TestSMTPConfig(t *testing.T) {
	local := Config{AppEnv: "local", AuthProvider: "local_test",
		DatabaseURL: "postgres://pmrg_app@127.0.0.1:5433/pmrg_dev", CSRFSecret: strings.Repeat("m", 32)}
	stage := Config{AppEnv: "staging", AuthProvider: "supabase"}
	prod := Config{AppEnv: "production", AuthProvider: "supabase"}
	external := map[string]string{
		"EMAIL_ENABLED": "true", "EMAIL_PROVIDER": "smtp", "SMTP_HOST": "smtp.example.com",
		"SMTP_USERNAME": "fixture-user", "SMTP_PASSWORD": " fixture-password ",
		"SMTP_FROM_EMAIL": "sender@example.com", "SMTP_FROM_NAME": "PMRG Solution",
		"EMAIL_OTP_SECRET": strings.Repeat("s", 32),
	}
	for _, tt := range []struct {
		name, wantError, security string
		base                      Config
		overrides                 map[string]string
		port                      int
	}{
		{"development", "", "starttls", local, nil, 587},
		{"staging", "", "starttls", stage, nil, 587},
		{"production implicit TLS", "", "tls", prod, map[string]string{"SMTP_SECURITY": "tls"}, 465},
		{"LOGIN", "", "starttls", prod, map[string]string{"SMTP_AUTH_METHOD": "login"}, 587},
		{"XOAUTH2", "", "starttls", prod, map[string]string{"SMTP_AUTH_METHOD": "xoauth2", "SMTP_PASSWORD": "", "SMTP_OAUTH_TOKEN": "fixture-token"}, 587},
		{"missing password", "SMTP_PASSWORD", "", stage, map[string]string{"SMTP_PASSWORD": ""}, 0},
		{"missing username", "SMTP_USERNAME", "", stage, map[string]string{"SMTP_USERNAME": ""}, 0},
		{"invalid credential", "invalid characters", "", stage, map[string]string{"SMTP_PASSWORD": "fixture-password\x00"}, 0},
		{"missing token", "SMTP_OAUTH_TOKEN", "", stage, map[string]string{"SMTP_AUTH_METHOD": "xoauth2", "SMTP_PASSWORD": ""}, 0},
		{"missing local OTP secret", "EMAIL_OTP_SECRET", "", local, map[string]string{"EMAIL_OTP_SECRET": ""}, 0},
		{"external cleartext", "SMTP_SECURITY=none", "", local, map[string]string{"SMTP_SECURITY": "none"}, 0},
		{"production cleartext", "SMTP_SECURITY=none", "", prod, map[string]string{"SMTP_SECURITY": "none", "SMTP_HOST": "localhost"}, 0},
		{"unknown TLS mode", "SMTP_SECURITY", "", stage, map[string]string{"SMTP_SECURITY": "opportunistic"}, 0},
		{"host with userinfo", "SMTP_HOST", "", stage, map[string]string{"SMTP_HOST": "name:fixture-password@smtp.example.com"}, 0},
		{"invalid port", "SMTP_PORT", "", stage, map[string]string{"SMTP_PORT": "65536"}, 0},
		{"sender header injection", "valid sender", "", stage, map[string]string{"SMTP_FROM_NAME": "name\r\nBcc: other@example.com"}, 0},
		{"invalid allowlist", "SMTP_RECIPIENT_ALLOWLIST", "", local, map[string]string{"SMTP_RECIPIENT_ALLOWLIST": "invalid"}, 0},
		{"timeout exceeds lease budget", "SMTP_DELIVERY_TIMEOUT", "", stage, map[string]string{"SMTP_DELIVERY_TIMEOUT": "30s"}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := maps.Clone(external)
			maps.Copy(env, tt.overrides)
			lookup := func(key string) (string, bool) { v, ok := env[key]; return v, ok }
			get := func(key, fallback string) string {
				if value, ok := lookup(key); ok {
					return strings.TrimSpace(value)
				}
				return fallback
			}
			cfg, err := loadSMTP(tt.base, get, lookup)
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) || strings.Contains(err.Error(), "fixture-password") {
					t.Fatal("expected a static, redacted validation error")
				}
				return
			}
			if err != nil || !cfg.Enabled || cfg.Security != tt.security || cfg.Port != tt.port || cfg.Password != env["SMTP_PASSWORD"] {
				t.Fatalf("invalid validated SMTP configuration: %v", err)
			}
			var log bytes.Buffer
			slog.New(slog.NewJSONHandler(&log, nil)).Info("startup", "smtp", cfg, "config", Config{SMTP: cfg})
			for _, sensitive := range []string{"fixture-user", "fixture-password", "fixture-token", external["EMAIL_OTP_SECRET"]} {
				if strings.Contains(log.String(), sensitive) {
					t.Fatal("startup log disclosed SMTP configuration secrets")
				}
			}
		})
	}
	for _, explicit := range []bool{false, true} {
		env := map[string]string{"DATABASE_URL": local.DatabaseURL, "SMTP_HOST": "127.0.0.1"}
		if explicit {
			env["EMAIL_ENABLED"], env["SMTP_SECURITY"] = "true", "none"
		}
		cfg, err := LoadFromLookup(func(key string) (string, bool) { v, ok := env[key]; return v, ok })
		if err != nil || !cfg.SMTP.Enabled || cfg.SMTP.Security != "none" || cfg.SMTP.Port != 1025 {
			t.Fatalf("Mailpit configuration failed: %v", err)
		}
	}
}
