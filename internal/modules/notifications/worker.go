package notifications

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

func Run(ctx context.Context, pool *pgxpool.Pool, cfg config.Config, log *slog.Logger) {
	if !cfg.SMTP.Enabled {
		return
	}
	var deliver func(context.Context, db.ClaimEmailNotificationRow) smtpFailure
	if cfg.SMTP.Provider == "azure" {
		azure := newAzureSender(cfg.SMTP)
		deliver = azure.Send
	} else {
		deliver = func(ctx context.Context, message db.ClaimEmailNotificationRow) smtpFailure {
			return send(ctx, cfg.SMTP, message)
		}
	}
	q := db.New(pool)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := q.ExpireEmailNotifications(ctx); err != nil {
				log.Warn("outbox_lease_cleanup_failed")
				continue
			}
			message, err := q.ClaimEmailNotification(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				log.Warn("outbox_claim_failed")
				continue
			}
			failure := deliver(ctx, message)
			if ctx.Err() != nil && failure.code != "" {
				return
			}
			finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			rows, err := q.FinishEmailNotification(finishCtx, db.FinishEmailNotificationParams{
				ID: message.ID, ClaimAttempt: message.Attempts, Delivered: failure.code == "",
				ErrorCode: failure.code, Permanent: failure.permanent,
			})
			cancel()
			if err != nil || rows != 1 {
				log.Warn("email_notification_status_write_failed", "event_id", message.ID.String(), "attempt", message.Attempts)
			}
			if failure.code != "" {
				log.Warn("email_notification_delivery_failed", "event_id", message.ID.String(),
					"attempt", message.Attempts, "reason", failure.code, "permanent", failure.permanent)
			}
		}
	}
}
