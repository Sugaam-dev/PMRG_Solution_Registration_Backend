package notifications

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

func Run(ctx context.Context, pool *pgxpool.Pool, cfg config.Config, log *slog.Logger) {
	if (cfg.AppEnv != "local" && cfg.AppEnv != "test") || cfg.AuthProvider != "local_test" ||
		config.ValidateLocalDevSeedDatabaseURL(cfg.DatabaseURL) != nil {
		return
	}
	switch cfg.SMTPHost {
	case "127.0.0.1", "::1", "localhost", "mailpit":
	default:
		return
	}
	q := db.New(pool)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := q.ExpireLocalNotificationLeases(ctx); err != nil {
				log.Warn("outbox_lease_cleanup_failed")
				continue
			}
			message, err := q.ClaimLocalNotification(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				log.Warn("outbox_claim_failed")
				continue
			}
			delivered := send(ctx, cfg, message) == nil
			if err := q.FinishLocalNotification(ctx, db.FinishLocalNotificationParams{
				ID: message.ID, ClaimAttempt: message.Attempts, Delivered: delivered,
			}); err != nil || !delivered {
				log.Warn("local_notification_delivery_incomplete", "event", message.DedupeKey, "attempt", message.Attempts)
			}
		}
	}
}

func send(ctx context.Context, cfg config.Config, m db.ClaimLocalNotificationRow) error {
	from, err := mail.ParseAddress(cfg.SMTPFrom)
	if err != nil {
		return err
	}
	to, err := mail.ParseAddress(m.PrimaryEmail)
	if err != nil {
		return err
	}
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(cfg.SMTPHost, strconv.Itoa(cfg.SMTPPort)))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	client, err := smtp.NewClient(conn, cfg.SMTPHost)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := client.Mail(from.Address); err != nil {
		return err
	}
	if err := client.Rcpt(to.Address); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\nMessage-ID: <%s@pmrg.test>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s",
		from.String(), to.String(), strings.NewReplacer("\r", " ", "\n", " ").Replace(m.Title), m.ID, m.Body)
	if err != nil {
		return err
	}
	return w.Close()
}
