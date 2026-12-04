package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/logging"
)

// Phase 1 worker skeleton: validates configuration, initializes logging and
// the restricted database pool, and handles graceful shutdown signals.
// Domain background workers (outbox, ClamAV scan, notification dispatch) are
// deferred to Phases 3-6.
func main() {
	cfg, err := config.Load()
	if err != nil {
		logger := logging.New(slog.LevelError, os.Stderr)
		logger.Error("invalid_configuration", slog.String("error", err.Error()))
		os.Exit(1)
	}

	logger := logging.New(cfg.LogLevel, os.Stdout)
	logger.Info("worker_skeleton_starting", slog.Any("config", cfg))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.NewPool(ctx, cfg)
	if err != nil {
		logger.Error("database_initialization_failed", slog.String("error", err.Error()))
		os.Exit(1)
	}
	defer pool.Close()

	logger.Info("worker_skeleton_ready")
	<-ctx.Done()
	logger.Info("worker_skeleton_stopping")
}
