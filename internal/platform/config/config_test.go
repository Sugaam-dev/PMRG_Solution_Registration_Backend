package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func validBaseEnv() map[string]string {
	return map[string]string{
		"APP_ENV":               "local",
		"HTTP_HOST":             "127.0.0.1",
		"HTTP_PORT":             "8080",
		"DATABASE_URL":          "postgres://pmrg_app:secretpass@127.0.0.1:5433/pmrg_dev?sslmode=disable",
		"DB_MAX_CONNS":          "20",
		"DB_MIN_CONNS":          "2",
		"DB_MAX_CONN_LIFETIME":  "30m",
		"DB_MAX_CONN_IDLE_TIME": "5m",
		"DB_CONNECT_TIMEOUT":    "5s",
		"DB_QUERY_TIMEOUT":      "5s",
		"HTTP_READ_TIMEOUT":     "10s",
		"HTTP_WRITE_TIMEOUT":    "15s",
		"HTTP_IDLE_TIMEOUT":     "60s",
		"HTTP_MAX_BODY_BYTES":   "1048576",
		"SHUTDOWN_TIMEOUT":      "15s",
		"LOG_LEVEL":             "info",
		"CORS_ALLOWED_ORIGINS":  "http://localhost:3000",
	}
}

func TestLoadFromLookup_Valid(t *testing.T) {
	cfg, err := LoadFromLookup(mapLookup(validBaseEnv()))
	if err != nil {
		t.Fatalf("expected valid config, got error: %v", err)
	}
	if cfg.Address() != "127.0.0.1:8080" {
		t.Fatalf("unexpected address: %s", cfg.Address())
	}
	if cfg.DBMaxConns != 20 || cfg.DBMinConns != 2 {
		t.Fatalf("unexpected pool config: max=%d min=%d", cfg.DBMaxConns, cfg.DBMinConns)
	}
	if cfg.DBConnectTimeout != 5*time.Second || cfg.ShutdownTimeout != 15*time.Second {
		t.Fatalf("unexpected timeouts: connect=%s shutdown=%s", cfg.DBConnectTimeout, cfg.ShutdownTimeout)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Fatalf("unexpected log level: %v", cfg.LogLevel)
	}
}

func TestLoadFromLookup_MissingDatabaseURL(t *testing.T) {
	env := validBaseEnv()
	delete(env, "DATABASE_URL")
	if _, err := LoadFromLookup(mapLookup(env)); err == nil {
		t.Fatal("expected error when DATABASE_URL is missing")
	}
}

func TestLoadFromLookup_InvalidValues(t *testing.T) {
	cases := []struct {
		name string
		key  string
		val  string
	}{
		{"invalid_env", "APP_ENV", "dev"},
		{"invalid_port_zero", "HTTP_PORT", "0"},
		{"invalid_port_high", "HTTP_PORT", "70000"},
		{"invalid_db_scheme", "DATABASE_URL", "mysql://localhost/pmrg"},
		{"min_exceeds_max", "DB_MIN_CONNS", "50"},
		{"zero_connect_timeout", "DB_CONNECT_TIMEOUT", "0s"},
		{"negative_query_timeout", "DB_QUERY_TIMEOUT", "-1s"},
		{"zero_read_timeout", "HTTP_READ_TIMEOUT", "0s"},
		{"invalid_log_level", "LOG_LEVEL", "verbose"},
		{"wildcard_cors", "CORS_ALLOWED_ORIGINS", "*"},
		{"invalid_cors_origin", "CORS_ALLOWED_ORIGINS", "http://localhost:3000/path"},
		{"invalid_proxy_ip", "TRUSTED_PROXIES", "not-an-ip"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := validBaseEnv()
			env[tc.key] = tc.val
			if _, err := LoadFromLookup(mapLookup(env)); err == nil {
				t.Fatalf("expected validation error for %s=%q", tc.key, tc.val)
			}
		})
	}
}

func TestConfig_RedactsSecretsInLogs(t *testing.T) {
	cfg, err := LoadFromLookup(mapLookup(validBaseEnv()))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("startup", slog.Any("config", cfg))
	out := buf.String()
	if strings.Contains(out, "secretpass") || strings.Contains(out, "pmrg_local") {
		t.Fatalf("database credentials leaked in log output: %s", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] placeholder in log output: %s", out)
	}
}

func TestValidateLocalDatabaseURL(t *testing.T) {
	if err := ValidateLocalDatabaseURL("postgres://pmrg_app:pw@127.0.0.1:5433/pmrg_dev"); err != nil {
		t.Fatalf("expected 127.0.0.1 to be allowed: %v", err)
	}
	if err := ValidateLocalDatabaseURL("postgres://pmrg_app:pw@localhost:5432/pmrg_dev"); err != nil {
		t.Fatalf("expected localhost to be allowed: %v", err)
	}
	if err := ValidateLocalDatabaseURL("postgres://postgres:pw@db.example.supabase.co:5432/postgres"); err == nil {
		t.Fatal("expected remote host to be rejected")
	}
}

func TestLoadFromLookup_AuthProviderSafeguards(t *testing.T) {
	t.Run("local_test_rejected_in_production", func(t *testing.T) {
		env := validBaseEnv()
		env["APP_ENV"] = "production"
		env["AUTH_PROVIDER"] = "local_test"
		env["COOKIE_SECURE"] = "true"
		env["CSRF_SECRET"] = "0123456789abcdef0123456789abcdef"
		if _, err := LoadFromLookup(mapLookup(env)); err == nil {
			t.Fatal("expected local_test to be rejected in production")
		}
	})

	t.Run("local_test_rejected_in_staging", func(t *testing.T) {
		env := validBaseEnv()
		env["APP_ENV"] = "staging"
		env["AUTH_PROVIDER"] = "local_test"
		env["COOKIE_SECURE"] = "true"
		env["CSRF_SECRET"] = "0123456789abcdef0123456789abcdef"
		if _, err := LoadFromLookup(mapLookup(env)); err == nil {
			t.Fatal("expected local_test to be rejected in staging")
		}
	})

	t.Run("supabase_requires_credentials", func(t *testing.T) {
		env := validBaseEnv()
		env["APP_ENV"] = "production"
		env["AUTH_PROVIDER"] = "supabase"
		env["COOKIE_SECURE"] = "true"
		env["CSRF_SECRET"] = "0123456789abcdef0123456789abcdef"
		if _, err := LoadFromLookup(mapLookup(env)); err == nil {
			t.Fatal("expected supabase without URL/keys to fail")
		}
	})

	t.Run("supabase_rejects_mismatched_jwks_host", func(t *testing.T) {
		env := validBaseEnv()
		env["APP_ENV"] = "production"
		env["AUTH_PROVIDER"] = "supabase"
		env["SUPABASE_URL"] = "https://proj.supabase.co"
		env["SUPABASE_ANON_KEY"] = "anon-key"
		env["SUPABASE_SERVICE_ROLE_KEY"] = "service-role-secret"
		env["AUTH_JWKS_URL"] = "https://attacker.example.com/jwks.json"
		env["COOKIE_SECURE"] = "true"
		env["CSRF_SECRET"] = "0123456789abcdef0123456789abcdef"
		if _, err := LoadFromLookup(mapLookup(env)); err == nil {
			t.Fatal("expected mismatched JWKS host to be rejected")
		}
	})

	t.Run("supabase_valid_and_redacts_secrets", func(t *testing.T) {
		env := validBaseEnv()
		env["APP_ENV"] = "production"
		env["AUTH_PROVIDER"] = "supabase"
		env["SUPABASE_URL"] = "https://proj.supabase.co"
		env["SUPABASE_ANON_KEY"] = "anon-secret-xyz"
		env["SUPABASE_SERVICE_ROLE_KEY"] = "service-role-secret-xyz"
		env["COOKIE_SECURE"] = "true"
		env["CSRF_SECRET"] = "0123456789abcdef0123456789abcdef"

		cfg, err := LoadFromLookup(mapLookup(env))
		if err != nil {
			t.Fatalf("expected valid supabase config, got: %v", err)
		}
		if cfg.AuthIssuer != "https://proj.supabase.co/auth/v1" {
			t.Fatalf("unexpected default issuer: %s", cfg.AuthIssuer)
		}
		if cfg.AuthJWKSURL != "https://proj.supabase.co/auth/v1/.well-known/jwks.json" {
			t.Fatalf("unexpected default JWKS URL: %s", cfg.AuthJWKSURL)
		}

		var buf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&buf, nil))
		logger.Info("startup", slog.Any("config", cfg))
		out := buf.String()
		for _, secret := range []string{"anon-secret-xyz", "service-role-secret-xyz", "0123456789abcdef0123456789abcdef"} {
			if strings.Contains(out, secret) {
				t.Fatalf("secret leaked in log output: %s", out)
			}
		}
	})

	t.Run("cookie_insecure_rejected_in_production", func(t *testing.T) {
		env := validBaseEnv()
		env["APP_ENV"] = "production"
		env["AUTH_PROVIDER"] = "supabase"
		env["SUPABASE_URL"] = "https://proj.supabase.co"
		env["SUPABASE_ANON_KEY"] = "anon"
		env["SUPABASE_SERVICE_ROLE_KEY"] = "srv"
		env["COOKIE_SECURE"] = "false"
		env["CSRF_SECRET"] = "0123456789abcdef0123456789abcdef"
		if _, err := LoadFromLookup(mapLookup(env)); err == nil {
			t.Fatal("expected COOKIE_SECURE=false to be rejected in production")
		}
	})
}

func TestLoadFromLookup_LocalDevSeedSafeguards(t *testing.T) {
	t.Run("disabled_by_default", func(t *testing.T) {
		cfg, err := LoadFromLookup(mapLookup(validBaseEnv()))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.LocalDevSeedUsers {
			t.Fatal("expected LocalDevSeedUsers to default to false")
		}
	})

	t.Run("allowed_in_local_with_local_test_and_local_db", func(t *testing.T) {
		env := validBaseEnv()
		env["LOCAL_DEV_SEED_USERS"] = "true"
		cfg, err := LoadFromLookup(mapLookup(env))
		if err != nil {
			t.Fatalf("expected valid local seed config, got: %v", err)
		}
		if !cfg.LocalDevSeedUsers {
			t.Fatal("expected LocalDevSeedUsers=true")
		}
	})

	t.Run("rejected_in_staging_and_production", func(t *testing.T) {
		for _, appEnv := range []string{"staging", "production"} {
			env := validBaseEnv()
			env["APP_ENV"] = appEnv
			env["AUTH_PROVIDER"] = "supabase"
			env["SUPABASE_URL"] = "https://proj.supabase.co"
			env["SUPABASE_ANON_KEY"] = "anon"
			env["SUPABASE_SERVICE_ROLE_KEY"] = "srv"
			env["COOKIE_SECURE"] = "true"
			env["CSRF_SECRET"] = "0123456789abcdef0123456789abcdef"
			env["LOCAL_DEV_SEED_USERS"] = "true"
			if _, err := LoadFromLookup(mapLookup(env)); err == nil {
				t.Fatalf("expected LOCAL_DEV_SEED_USERS=true to be rejected in APP_ENV=%s", appEnv)
			}
		}
	})

	t.Run("rejected_with_supabase_provider", func(t *testing.T) {
		env := validBaseEnv()
		env["AUTH_PROVIDER"] = "supabase"
		env["SUPABASE_URL"] = "http://127.0.0.1:54321"
		env["SUPABASE_ANON_KEY"] = "anon"
		env["SUPABASE_SERVICE_ROLE_KEY"] = "srv"
		env["LOCAL_DEV_SEED_USERS"] = "true"
		if _, err := LoadFromLookup(mapLookup(env)); err == nil {
			t.Fatal("expected LOCAL_DEV_SEED_USERS=true to be rejected with AUTH_PROVIDER=supabase")
		}
	})

	t.Run("rejected_against_non_local_database", func(t *testing.T) {
		env := validBaseEnv()
		env["DATABASE_URL"] = "postgres://pmrg_app:pw@db.prod.example.com:5432/pmrg_prod?sslmode=require"
		env["LOCAL_DEV_SEED_USERS"] = "true"
		if _, err := LoadFromLookup(mapLookup(env)); err == nil {
			t.Fatal("expected LOCAL_DEV_SEED_USERS=true to be rejected against non-local database")
		}
	})

	t.Run("rejected_against_unexpected_db_name_or_superuser", func(t *testing.T) {
		for _, dsn := range []string{
			"postgres://pmrg_app:pw@127.0.0.1:5433/pmrg_prod?sslmode=disable",
			"postgres://postgres:pw@127.0.0.1:5433/pmrg_dev?sslmode=disable",
			"postgres://pmrg_migrator:pw@127.0.0.1:5433/pmrg_dev?sslmode=disable",
		} {
			env := validBaseEnv()
			env["DATABASE_URL"] = dsn
			env["LOCAL_DEV_SEED_USERS"] = "true"
			if _, err := LoadFromLookup(mapLookup(env)); err == nil {
				t.Fatalf("expected LOCAL_DEV_SEED_USERS=true to be rejected for DSN %q", dsn)
			}
		}
	})
}
