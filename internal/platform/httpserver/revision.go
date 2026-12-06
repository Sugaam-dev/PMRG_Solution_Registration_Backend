package httpserver

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
)

// RevisionTracker maintains a lock-free monotonic revision counter bumped on
// successful API mutations so connected UIs can detect changes with zero DB polling.
type RevisionTracker struct {
	rev atomic.Uint64
}

// NewRevisionTracker creates a RevisionTracker initialized at revision 1.
func NewRevisionTracker() *RevisionTracker {
	t := &RevisionTracker{}
	t.rev.Store(1)
	return t
}

// Current returns the current state revision number.
func (t *RevisionTracker) Current() uint64 {
	if t == nil {
		return 1
	}
	return t.rev.Load()
}

// Bump increments the revision counter explicitly.
func (t *RevisionTracker) Bump() uint64 {
	if t == nil {
		return 1
	}
	return t.rev.Add(1)
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap supports http.ResponseController and middleware flush/hijack interfaces.
func (w *statusCaptureWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func isSyncIgnoredMutation(path string) bool {
	switch {
	case strings.HasSuffix(path, "/auth/login"),
		strings.HasSuffix(path, "/auth/refresh"),
		strings.HasSuffix(path, "/auth/logout"),
		strings.Contains(path, "/auth/mfa/"):
		return true
	default:
		return false
	}
}

// Middleware bumps the revision counter after any successful state-changing API request.
func (t *RevisionTracker) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if !isSyncIgnoredMutation(r.URL.Path) {
				sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
				next.ServeHTTP(sw, r)
				if sw.status >= 200 && sw.status < 400 {
					t.rev.Add(1)
				}
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// ServeSyncRevision writes ETag-aware revision metadata (304 Not Modified when unchanged).
func (t *RevisionTracker) ServeSyncRevision(w http.ResponseWriter, r *http.Request) {
	rev := t.Current()
	etag := fmt.Sprintf(`"rev-%d"`, rev)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", etag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"rev": rev})
}
