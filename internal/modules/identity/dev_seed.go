package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
)

// DevSeedAccount describes a synthetic local-only test identity.
type DevSeedAccount struct {
	FullName string
	Email    string
	Password string
	Role     string
}

// DefaultLocalDevSeedAccounts returns the synthetic local accounts for candidate and admin workflows.
func DefaultLocalDevSeedAccounts() []DevSeedAccount {
	return []DevSeedAccount{
		{
			FullName: "Local Dev Candidate",
			Email:    "candidate.local@pmrg.test",
			Password: "LocalDevCandidate!2026",
			Role:     "student",
		},
		{
			FullName: "Local Dev Admin",
			Email:    "admin.local@pmrg.test",
			Password: "LocalDevAdmin!2026",
			Role:     "admin",
		},
		{
			FullName: "Local Dev Interviewer",
			Email:    "interviewer.local@pmrg.test",
			Password: "LocalDevInterviewer!2026",
			Role:     "mentor",
		},
		{
			FullName: "Local Dev HR",
			Email:    "hr.local@pmrg.test",
			Password: "LocalDevHR!2026",
			Role:     "hr",
		},
	}
}

// SeedLocalDevUsers idempotently provisions or synchronizes synthetic local test accounts
// for LocalTestProvider. It fails closed outside local/test environments, non-local databases,
// or non-local_test auth providers.
func SeedLocalDevUsers(ctx context.Context, cfg config.Config, svc *Service, localProv *auth.LocalTestProvider, logger *slog.Logger) error {
	if !cfg.LocalDevSeedUsers {
		return errors.New("local dev user seeding is disabled")
	}
	if cfg.AppEnv != "local" && cfg.AppEnv != "test" {
		return fmt.Errorf("local dev user seeding is prohibited in APP_ENV=%q", cfg.AppEnv)
	}
	if cfg.AuthProvider != "local_test" {
		return fmt.Errorf("local dev user seeding requires AUTH_PROVIDER=local_test (got %q)", cfg.AuthProvider)
	}
	if err := config.ValidateLocalDevSeedDatabaseURL(cfg.DatabaseURL); err != nil {
		return fmt.Errorf("local dev user seeding prohibited against unauthorized database: %w", err)
	}
	if svc == nil || localProv == nil {
		return errors.New("identity service and local_test provider are required")
	}
	if svc.pool != nil {
		var dbName, dbUser string
		if err := svc.pool.QueryRow(ctx, "SELECT current_database(), current_user").Scan(&dbName, &dbUser); err != nil {
			return fmt.Errorf("verify local dev database identity: %w", err)
		}
		if (dbName != "pmrg_dev" && dbName != "pmrg_test" && dbName != "pmrg_race_init") || dbUser != "pmrg_app" {
			return fmt.Errorf("refusing local dev seeding against database %q as user %q", dbName, dbUser)
		}
	}

	for _, acc := range DefaultLocalDevSeedAccounts() {
		normEmail := strings.ToLower(strings.TrimSpace(acc.Email))
		resolved, err := svc.queries.ResolveLoginEmail(ctx, normEmail)
		if err == nil {
			sub := uuid.UUID(resolved.AuthSubject.Bytes).String()
			localProv.SeedTestUser(sub, resolved.CanonicalEmail, acc.Password, true, "")
			if logger != nil {
				logger.Info("local_dev_user_synced", slog.String("role", acc.Role))
			}
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lookup dev seed user (%s): %w", acc.Role, err)
		}

		if _, err := svc.ProvisionIdentity(ctx, ProvisionIdentityRequest{
			FullName:      acc.FullName,
			Email:         normEmail,
			Password:      acc.Password,
			Role:          acc.Role,
			EmailVerified: true,
			ConsentPolicy: "local-dev-v1",
		}, "127.0.0.1", "local-dev-seeder", "local-dev-seed"); err != nil {
			return fmt.Errorf("provision dev seed user (%s): %w", acc.Role, err)
		}
		if logger != nil {
			logger.Info("local_dev_user_provisioned", slog.String("role", acc.Role))
		}
	}

	return nil
}
