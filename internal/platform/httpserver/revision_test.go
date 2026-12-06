package httpserver

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
)

func TestNewRouterWithSyncTracker(t *testing.T) {
	tracker := NewRevisionTracker()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	router := NewRouter(config.Config{
		HTTPMaxBodyBytes: 1024 * 1024,
		HTTPWriteTimeout: 5e9,
		DBQueryTimeout:   5e9,
	}, logger, nil, func(v1 chi.Router) {
		v1.Get("/sync/revision", tracker.ServeSyncRevision)
		v1.Post("/sample", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
		})
	})
	wrapped := tracker.Middleware(router)

	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sample", nil))
	if rec.Code != http.StatusCreated || tracker.Current() != 2 {
		t.Fatalf("expected status 201 and rev=2, got code=%d rev=%d", rec.Code, tracker.Current())
	}
}

func TestRevisionTracker(t *testing.T) {
	tracker := NewRevisionTracker()
	if tracker.Current() != 1 {
		t.Fatalf("expected initial rev=1, got %d", tracker.Current())
	}

	handler := tracker.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/fail" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/api/v1/sync/revision" {
			tracker.ServeSyncRevision(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	// GET does not bump rev
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sync/revision", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("ETag") != `"rev-1"` {
		t.Fatalf("unexpected GET revision response: code=%d etag=%q", rec.Code, rec.Header().Get("ETag"))
	}

	// Matching If-None-Match returns 304 Not Modified
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/api/v1/sync/revision", nil)
	req304.Header.Set("If-None-Match", `"rev-1"`)
	handler.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified, got %d", rec304.Code)
	}

	// Failed mutation (400) does not bump rev
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/fail", nil))
	if tracker.Current() != 1 {
		t.Fatalf("expected failed POST not to bump rev, got %d", tracker.Current())
	}

	// Auth noise does not bump rev
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))
	if tracker.Current() != 1 {
		t.Fatalf("expected /auth/login not to bump rev, got %d", tracker.Current())
	}

	// Successful domain mutation bumps rev to 2
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/student/slots/book", nil))
	if tracker.Current() != 2 {
		t.Fatalf("expected rev=2 after successful mutation, got %d", tracker.Current())
	}
}
