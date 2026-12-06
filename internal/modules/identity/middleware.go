package identity

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/middleware"
	"golang.org/x/time/rate"
)

type authCtxKey string

const (
	actorContextKey authCtxKey = "authenticated_user"
	tokenContextKey authCtxKey = "access_token"
	cookieAuthKey   authCtxKey = "cookie_auth"
)

const (
	AccessCookieName  = "pmrg_access"
	RefreshCookieName = "pmrg_refresh"
	CSRFCookieName    = "pmrg_csrf"
)

// GetAuthenticatedUser extracts the verified DB-backed user from context.
func GetAuthenticatedUser(ctx context.Context) (AuthenticatedUser, bool) {
	u, ok := ctx.Value(actorContextKey).(AuthenticatedUser)
	return u, ok
}

func withActorForTest(ctx context.Context, actor AuthenticatedUser) context.Context {
	return context.WithValue(ctx, actorContextKey, actor)
}

// GetAccessToken extracts the raw access token from context.
func GetAccessToken(ctx context.Context) string {
	s, _ := ctx.Value(tokenContextKey).(string)
	return s
}

// RequireAuth verifies the access token (cookie or Bearer) against JWKS and PostgreSQL.
func RequireAuth(svc *Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, viaCookie := extractAccessToken(r)
			if token == "" {
				httpserver.WriteError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required", nil)
				return
			}
			actor, err := svc.AuthenticateRequest(r.Context(), token)
			if err != nil {
				httpserver.WriteError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Invalid or expired session", nil)
				return
			}
			ctx := context.WithValue(r.Context(), actorContextKey, actor)
			ctx = context.WithValue(ctx, tokenContextKey, token)
			ctx = context.WithValue(ctx, cookieAuthKey, viaCookie)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireStatelessAuth verifies the access JWT signature, expiration, and in-memory
// revocation cache with zero database queries.
func RequireStatelessAuth(svc *Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, _ := extractAccessToken(r)
			if token == "" {
				httpserver.WriteError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required", nil)
				return
			}
			if _, ok := svc.VerifyAccessTokenFast(token); !ok {
				httpserver.WriteError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Invalid or expired session", nil)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func extractAccessToken(r *http.Request) (string, bool) {
	if c, err := r.Cookie(AccessCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		return strings.TrimSpace(c.Value), true
	}
	authz := r.Header.Get("Authorization")
	if strings.HasPrefix(authz, "Bearer ") {
		tok := strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
		if tok != "" {
			return tok, false
		}
	}
	return "", false
}

// RequireRoles enforces database-backed role authorization (deny by default).
func RequireRoles(roles ...string) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(roles))
	for _, r := range roles {
		allowed[r] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			actor, ok := GetAuthenticatedUser(r.Context())
			if !ok {
				httpserver.WriteError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required", nil)
				return
			}
			for _, role := range actor.Roles {
				if _, match := allowed[role]; match {
					next.ServeHTTP(w, r)
					return
				}
			}
			httpserver.WriteError(w, r, http.StatusForbidden, "FORBIDDEN", "Insufficient permissions", nil)
		})
	}
}

// RequireMFA_AAL2 enforces validated aal2 MFA assurance from the verified JWT.
// Never trusts client-supplied headers.
func RequireMFA_AAL2(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, ok := GetAuthenticatedUser(r.Context())
		if !ok {
			httpserver.WriteError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required", nil)
			return
		}
		if actor.AAL != "aal2" {
			httpserver.WriteError(w, r, http.StatusForbidden, "MFA_REQUIRED", "Multi-factor authentication (aal2) is required", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireCSRF enforces double-submit CSRF protection and Origin validation on mutating
// cookie-authenticated requests.
func RequireCSRF(allowedOrigins []string) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		allowed[o] = struct{}{}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}

			// Enforce Origin check if Origin header is present and allowlist is configured.
			if origin := r.Header.Get("Origin"); origin != "" && len(allowed) > 0 {
				if _, ok := allowed[origin]; !ok {
					httpserver.WriteError(w, r, http.StatusForbidden, "CSRF_INVALID", "Origin not allowed", nil)
					return
				}
			}

			// Require CSRF token whenever session cookies are present.
			_, hasAccessCookie := r.Cookie(AccessCookieName)
			_, hasRefreshCookie := r.Cookie(RefreshCookieName)
			if hasAccessCookie == nil || hasRefreshCookie == nil {
				csrfCookie, err := r.Cookie(CSRFCookieName)
				csrfHeader := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
				if err != nil || csrfCookie.Value == "" || csrfHeader == "" {
					httpserver.WriteError(w, r, http.StatusForbidden, "CSRF_INVALID", "Missing CSRF token", nil)
					return
				}
				if subtle.ConstantTimeCompare([]byte(csrfCookie.Value), []byte(csrfHeader)) != 1 {
					httpserver.WriteError(w, r, http.StatusForbidden, "CSRF_INVALID", "Invalid CSRF token", nil)
					return
				}
			}

			next.ServeHTTP(w, r)
		})
	}
}

// AuthRateLimiter provides process-local token-bucket rate limiting for auth endpoints.
// Note: Process-local limiting is scoped to a single Go instance; multi-replica
// deployments should additionally enforce edge/WAF rate limiting.
type AuthRateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*limiterEntry
	limit   rate.Limit
	burst   int
}

type limiterEntry struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// NewAuthRateLimiter creates a per-key rate limiter (requests per minute).
func NewAuthRateLimiter(perMinute int) *AuthRateLimiter {
	if perMinute < 1 {
		perMinute = 10
	}
	return &AuthRateLimiter{
		buckets: make(map[string]*limiterEntry),
		limit:   rate.Every(time.Minute / time.Duration(perMinute)),
		burst:   perMinute,
	}
}

// Allow checks if a request for key (e.g. client IP) is permitted.
func (rl *AuthRateLimiter) Allow(key string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	if len(rl.buckets) > 10000 {
		for k, v := range rl.buckets {
			if now.Sub(v.lastSeen) > 10*time.Minute {
				delete(rl.buckets, k)
			}
		}
	}

	entry, ok := rl.buckets[key]
	if !ok {
		entry = &limiterEntry{limiter: rate.NewLimiter(rl.limit, rl.burst)}
		rl.buckets[key] = entry
	}
	entry.lastSeen = now
	return entry.limiter.Allow()
}

// Middleware applies rate limiting keyed by client IP.
func (rl *AuthRateLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := middleware.GetClientIP(r.Context())
		if ip == "" {
			ip = r.RemoteAddr
		}
		if !rl.Allow(ip) {
			httpserver.WriteError(w, r, http.StatusTooManyRequests, "RATE_LIMITED", "Too many authentication requests", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}
