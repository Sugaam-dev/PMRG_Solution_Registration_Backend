package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/middleware"
)

// ReadinessChecker verifies whether backend dependencies are ready to serve traffic.
type ReadinessChecker interface {
	CheckReady(ctx context.Context) error
}

// DBReadinessChecker verifies PostgreSQL pool connectivity and foundation schema readiness.
type DBReadinessChecker struct {
	pool    *pgxpool.Pool
	queries *db.Queries
}

// NewDBReadinessChecker constructs a ReadinessChecker backed by pgxpool and sqlc Queries.
func NewDBReadinessChecker(pool *pgxpool.Pool) *DBReadinessChecker {
	return &DBReadinessChecker{
		pool:    pool,
		queries: db.New(pool),
	}
}

// CheckReady pings PostgreSQL and verifies the pmrg.audit_logs foundation table exists.
func (c *DBReadinessChecker) CheckReady(ctx context.Context) error {
	if c.pool == nil {
		return errors.New("database pool is not initialized")
	}
	if err := c.pool.Ping(ctx); err != nil {
		return fmt.Errorf("database ping failed: %w", err)
	}
	row, err := c.queries.CheckFoundationReady(ctx)
	if err != nil {
		return fmt.Errorf("foundation readiness check failed: %w", err)
	}
	if !row.Ready {
		return errors.New("pmrg foundation schema is not ready")
	}
	return nil
}

// NewRouter builds the Chi router with foundation middlewares, probes, and /api/v1 group.
func NewRouter(cfg config.Config, logger *slog.Logger, readiness ReadinessChecker, registerV1 ...func(chi.Router)) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP(cfg.TrustedProxies))
	r.Use(middleware.SecurityHeaders)
	r.Use(middleware.CORS(cfg.CORSAllowedOrigins))
	r.Use(middleware.StructuredLogger(logger))
	r.Use(middleware.Recoverer(logger))
	r.Use(middleware.MaxBodySize(cfg.HTTPMaxBodyBytes))
	r.Use(chimw.Timeout(cfg.HTTPWriteTimeout))

	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, r, http.StatusNotFound, "NOT_FOUND", "Resource not found", nil)
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed", nil)
	})

	healthHandler := handleHealth()
	readyHandler := handleReady(cfg.DBQueryTimeout, logger, readiness)

	// Root infrastructure probes
	r.Get("/health", healthHandler)
	r.Get("/ready", readyHandler)

	// Versioned API prefix (/api/v1)
	r.Route("/api/v1", func(v1 chi.Router) {
		v1.Get("/health", healthHandler)
		v1.Get("/ready", readyHandler)
		for _, fn := range registerV1 {
			if fn != nil {
				fn(v1)
			}
		}
	})

	return r
}

// NewHTTPServer constructs a configured *http.Server with explicit timeouts.
func NewHTTPServer(cfg config.Config, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:         cfg.Address(),
		Handler:      handler,
		ReadTimeout:  cfg.HTTPReadTimeout,
		WriteTimeout: cfg.HTTPWriteTimeout,
		IdleTimeout:  cfg.HTTPIdleTimeout,
	}
}

func handleHealth() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{
			"status":    "ok",
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		})
	}
}

func handleReady(timeout time.Duration, logger *slog.Logger, readiness ReadinessChecker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()

		if readiness == nil {
			WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status":    "not_ready",
				"checks":    map[string]string{"database": "unavailable"},
				"timestamp": time.Now().UTC().Format(time.RFC3339),
			})
			return
		}

		if err := readiness.CheckReady(ctx); err != nil {
			logger.Warn("readiness_check_failed",
				slog.String("request_id", middleware.GetRequestID(r.Context())),
				slog.String("reason", "database_unavailable"),
			)
			WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status":    "not_ready",
				"checks":    map[string]string{"database": "unavailable"},
				"timestamp": time.Now().UTC().Format(time.RFC3339),
			})
			return
		}

		WriteJSON(w, http.StatusOK, map[string]any{
			"status":    "ready",
			"checks":    map[string]string{"database": "ok"},
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		})
	}
}
