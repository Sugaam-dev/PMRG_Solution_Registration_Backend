package identity

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

// EnsureSuperadmin provisions or reconciles the env-configured superadmin account on startup.
func EnsureSuperadmin(ctx context.Context, cfg config.Config, svc *Service, log *slog.Logger) error {
	email := strings.ToLower(strings.TrimSpace(cfg.SuperadminEmail))
	if email == "" || cfg.SuperadminPassword == "" {
		return nil
	}
	user, err := svc.queries.ResolveLoginEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = svc.ProvisionIdentity(ctx, ProvisionIdentityRequest{
			FullName:      "PMRG Super Admin",
			Email:         email,
			Password:      cfg.SuperadminPassword,
			Role:          "admin",
			EmailVerified: true,
		}, "127.0.0.1", "startup-bootstrap", "bootstrap")
		if err != nil && !errors.Is(err, ErrEmailAlreadyExists) {
			return err
		}
		log.Info("superadmin_provisioned", "email", email)
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := svc.queries.UpdateAppUserStatus(ctx, db.UpdateAppUserStatusParams{
		ID:     user.UserID,
		Status: "active",
	}); err != nil {
		return err
	}
	if _, err := svc.queries.GrantUserRole(ctx, db.GrantUserRoleParams{
		UserID:    user.UserID,
		Role:      "admin",
		GrantedBy: pgtype.UUID{},
	}); err != nil {
		return err
	}
	return nil
}
