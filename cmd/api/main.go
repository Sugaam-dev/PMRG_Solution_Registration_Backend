package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/go-chi/chi/v5"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/admission"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/documents"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/interviews"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/notifications"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/payments"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/programme"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/logging"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		logger := logging.New(slog.LevelError, os.Stderr)
		logger.Error("invalid_configuration", slog.String("error", err.Error()))
		os.Exit(1)
	}

	logger := logging.New(cfg.LogLevel, os.Stdout)
	logger.Info("api_starting", slog.Any("config", cfg))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.NewPool(ctx, cfg)
	if err != nil {
		logger.Error("database_initialization_failed", slog.String("error", err.Error()))
		os.Exit(1)
	}
	defer pool.Close()

	var authProvider auth.Provider
	var localTestProv *auth.LocalTestProvider
	switch cfg.AuthProvider {
	case "local_test":
		localTestProv, err = auth.NewLocalTestProvider(cfg.AuthIssuer, cfg.AuthAudience, cfg.AccessTokenTTL)
		if err != nil {
			logger.Error("local_test_auth_init_failed", slog.String("error", err.Error()))
			os.Exit(1)
		}
		authProvider = localTestProv
	case "postgres":
		authProvider, err = auth.NewPostgresProvider(pool, cfg.AuthIssuer, cfg.AuthAudience, cfg.CSRFSecret, cfg.AccessTokenTTL, cfg.RefreshTokenTTL)
		if err != nil {
			logger.Error("postgres_auth_init_failed", slog.String("error", err.Error()))
			os.Exit(1)
		}
	case "supabase":
		authProvider = auth.NewSupabaseProvider(cfg.SupabaseURL, cfg.SupabaseAnonKey, cfg.SupabaseServiceRoleKey, cfg.AuthJWKSURL, cfg.AuthHTTPTimeout)
	default:
		logger.Error("unsupported_auth_provider", slog.String("provider", cfg.AuthProvider))
		os.Exit(1)
	}

	identitySvc := identity.NewService(pool, authProvider, cfg, logger)
	if cfg.LocalDevSeedUsers {
		if err := identity.SeedLocalDevUsers(ctx, cfg, identitySvc, localTestProv, logger); err != nil {
			logger.Error("local_dev_seed_failed", slog.String("error", err.Error()))
			os.Exit(1)
		}
	}
	if err := identity.EnsureSuperadmin(ctx, cfg, identitySvc, logger); err != nil {
		logger.Error("superadmin_bootstrap_failed", slog.String("error", err.Error()))
		os.Exit(1)
	}

	var storageProv documents.StorageProvider
	switch cfg.StorageProvider {
	case "local":
		storageProv, err = documents.NewLocalStorageProvider(cfg.LocalStorageDir, cfg.CSRFSecret)
		if err != nil {
			logger.Error("local_storage_init_failed", slog.String("error", err.Error()))
			os.Exit(1)
		}
	case "supabase":
		storageProv = documents.NewSupabaseStorageProvider(cfg.SupabaseURL, cfg.SupabaseServiceRoleKey, cfg.AuthHTTPTimeout)
	default:
		logger.Error("unsupported_storage_provider", slog.String("provider", cfg.StorageProvider))
		os.Exit(1)
	}

	var scanner documents.Scanner
	switch cfg.FileScanner {
	case "local_test":
		scanner = documents.LocalTestScanner{}
	case "pdf_guard":
		scanner = documents.PDFGuardScanner{}
	case "clamav":
		scanner = documents.NewClamAVScanner(cfg.ClamAVAddr, cfg.ClamAVTimeout)
	}

	programmeSvc := programme.NewService(pool, identitySvc)
	documentsSvc := documents.NewService(pool, storageProv, scanner, identitySvc).WithBuckets(cfg.StorageResumesBucket, cfg.StorageAppealsBucket)
	admissionSvc := admission.NewService(pool, identitySvc)
	interviewsSvc := interviews.NewService(pool, identitySvc, cfg, logger)

	readiness := httpserver.NewDBReadinessChecker(pool)
	syncTracker := httpserver.NewRevisionTracker()
	paymentSvc := payments.New(pool, cfg.Payment, logger)
	go paymentSvc.Run(ctx)
	emailStopped := make(chan struct{})
	go func() {
		defer close(emailStopped)
		notifications.Run(ctx, pool, cfg, logger)
	}()
	router := httpserver.NewRouter(cfg, logger, readiness, func(v1 chi.Router) {
		v1.With(identity.RequireStatelessAuth(identitySvc)).Get("/sync/revision", syncTracker.ServeSyncRevision)
		identity.RegisterRoutes(v1, identitySvc)
		programme.RegisterRoutes(v1, programmeSvc, identitySvc, cfg.CORSAllowedOrigins)
		documents.RegisterRoutes(v1, documentsSvc, identitySvc, cfg.CORSAllowedOrigins)
		admission.RegisterRoutes(v1, admissionSvc, identitySvc, cfg.CORSAllowedOrigins)
		interviews.RegisterRoutes(v1, interviewsSvc, identitySvc, cfg.CORSAllowedOrigins)
		payments.RegisterRoutes(v1, paymentSvc, identitySvc, cfg.CORSAllowedOrigins)
	})
	srv := httpserver.NewHTTPServer(cfg, syncTracker.Middleware(router))

	errCh := make(chan error, 1)
	go func() {
		logger.Info("http_server_listening", slog.String("addr", cfg.Address()))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("http_server_failed", slog.String("error", err.Error()))
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutdown_signal_received")
	}
	stop()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("http_server_shutdown_error", slog.String("error", err.Error()))
		os.Exit(1)
	}
	select {
	case <-emailStopped:
	case <-shutdownCtx.Done():
		logger.Warn("email_worker_shutdown_deadline")
	}

	logger.Info("api_stopped")
}
