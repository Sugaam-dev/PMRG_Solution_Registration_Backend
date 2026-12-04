package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/middleware"
)

type stubReadiness struct {
	err error
}

func (s stubReadiness) CheckReady(ctx context.Context) error {
	return s.err
}

func testConfig() config.Config {
	return config.Config{
		AppEnv:             "test",
		HTTPHost:           "127.0.0.1",
		HTTPPort:           8080,
		DatabaseURL:        "postgres://pmrg_app:pw@127.0.0.1:5433/pmrg_test",
		DBConnectTimeout:   2 * time.Second,
		DBQueryTimeout:     2 * time.Second,
		HTTPReadTimeout:    5 * time.Second,
		HTTPWriteTimeout:   5 * time.Second,
		HTTPIdleTimeout:    30 * time.Second,
		HTTPMaxBodyBytes:   1024,
		ShutdownTimeout:    5 * time.Second,
		LogLevel:           slog.LevelInfo,
		CORSAllowedOrigins: []string{"http://localhost:3000"},
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

func TestHealthEndpoint_IndependentOfDB(t *testing.T) {
	cfg := testConfig()
	// Nil readiness checker simulates DB unavailable; /health must still return 200.
	h := NewRouter(cfg, discardLogger(), nil)

	for _, path := range []string{"/health", "/api/v1/health"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", path, rec.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: invalid json: %v", path, err)
		}
		if body["status"] != "ok" {
			t.Fatalf("%s: expected status=ok, got %v", path, body["status"])
		}
		if rec.Header().Get("X-Request-Id") == "" {
			t.Fatalf("%s: expected X-Request-Id header", path)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s: missing X-Content-Type-Options header", path)
		}
	}
}

func TestReadyEndpoint_ReadyAndUnavailable(t *testing.T) {
	cfg := testConfig()

	t.Run("ready", func(t *testing.T) {
		h := NewRouter(cfg, discardLogger(), stubReadiness{err: nil})
		for _, path := range []string{"/ready", "/api/v1/ready"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: expected 200, got %d", path, rec.Code)
			}
		}
	})

	t.Run("unavailable_redacts_internal_error", func(t *testing.T) {
		secretErr := errors.New("dial tcp 10.0.0.5:5432: password authentication failed for pmrg_app secretpass")
		h := NewRouter(cfg, discardLogger(), stubReadiness{err: secretErr})
		req := httptest.NewRequest(http.MethodGet, "/ready", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503, got %d", rec.Code)
		}
		raw := rec.Body.String()
		if strings.Contains(raw, "secretpass") || strings.Contains(raw, "10.0.0.5") || strings.Contains(raw, "password") {
			t.Fatalf("readiness response leaked internal error details: %s", raw)
		}
	})
}

func TestRequestIDMiddleware(t *testing.T) {
	cfg := testConfig()
	h := NewRouter(cfg, discardLogger(), stubReadiness{})

	t.Run("preserves_valid_request_id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/health", nil)
		req.Header.Set("X-Request-Id", "req_valid-123_ABC")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("X-Request-Id"); got != "req_valid-123_ABC" {
			t.Fatalf("expected preserved request id, got %q", got)
		}
	})

	t.Run("replaces_invalid_request_id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/health", nil)
		req.Header.Set("X-Request-Id", "bad\r\ninjected header")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		got := rec.Header().Get("X-Request-Id")
		if got == "" || strings.Contains(got, "bad") {
			t.Fatalf("expected sanitized generated request id, got %q", got)
		}
	})
}

func TestRecoverer_SanitizesPanic(t *testing.T) {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer(discardLogger()))
	r.Get("/panic", func(w http.ResponseWriter, r *http.Request) {
		panic("database secret_token_123 exploded")
	})

	req := httptest.NewRequest(http.MethodGet, "/panic", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
	raw := rec.Body.String()
	if strings.Contains(raw, "secret_token_123") || strings.Contains(raw, "exploded") {
		t.Fatalf("panic response leaked internal details: %s", raw)
	}
	var env ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("invalid error JSON: %v", err)
	}
	if env.Error.Code != "INTERNAL_ERROR" || env.Error.RequestID == "" {
		t.Fatalf("unexpected error envelope: %+v", env)
	}
}

func TestMaxBodySizeMiddleware(t *testing.T) {
	r := chi.NewRouter()
	r.Use(middleware.MaxBodySize(16))
	r.Post("/echo", func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(r.Body)
		if err != nil {
			WriteError(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "Request body too large", nil)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	oversized := bytes.NewReader(bytes.Repeat([]byte("a"), 64))
	req := httptest.NewRequest(http.MethodPost, "/echo", oversized)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", rec.Code)
	}
}

func TestCORS_Restrictive(t *testing.T) {
	cfg := testConfig()
	h := NewRouter(cfg, discardLogger(), stubReadiness{})

	// Allowed origin
	reqAllowed := httptest.NewRequest(http.MethodOptions, "/api/v1/health", nil)
	reqAllowed.Header.Set("Origin", "http://localhost:3000")
	recAllowed := httptest.NewRecorder()
	h.ServeHTTP(recAllowed, reqAllowed)
	if recAllowed.Code != http.StatusNoContent {
		t.Fatalf("expected 204 preflight, got %d", recAllowed.Code)
	}
	if got := recAllowed.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:3000" {
		t.Fatalf("expected allowed origin header, got %q", got)
	}

	// Disallowed origin
	reqBlocked := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	reqBlocked.Header.Set("Origin", "https://evil.example.com")
	recBlocked := httptest.NewRecorder()
	h.ServeHTTP(recBlocked, reqBlocked)
	if got := recBlocked.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected no Access-Control-Allow-Origin for untrusted origin, got %q", got)
	}
}

func TestRealIP_TrustedProxies(t *testing.T) {
	var captured string
	handler := middleware.RealIP(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = middleware.GetClientIP(r.Context())
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.10:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.99")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if captured != "198.51.100.10" {
		t.Fatalf("expected untrusted forwarded header to be ignored, got %q", captured)
	}

	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	handlerTrusted := middleware.RealIP(trusted)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = middleware.GetClientIP(r.Context())
	}))
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.RemoteAddr = "10.1.2.3:54321"
	req2.Header.Set("X-Forwarded-For", "203.0.113.50, 10.1.2.4")
	handlerTrusted.ServeHTTP(httptest.NewRecorder(), req2)
	if captured != "203.0.113.50" {
		t.Fatalf("expected trusted proxy to resolve client IP, got %q", captured)
	}
}

func TestNotFoundEnvelope(t *testing.T) {
	cfg := testConfig()
	h := NewRouter(cfg, discardLogger(), stubReadiness{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/nonexistent", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
	var env ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if env.Error.Code != "NOT_FOUND" || env.Error.RequestID == "" {
		t.Fatalf("unexpected error envelope: %+v", env)
	}
}
