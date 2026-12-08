package identity

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/notifications"
)

type passwordResetPayload struct {
	FailedAttempts int  `json:"failed_attempts"`
	Consumed       bool `json:"consumed"`
}

func (s *Service) localPasswordResetEnabled() bool {
	return s.cfg.SMTP.Enabled && (s.provider.Name() == "local_test" || s.provider.Name() == "postgres")
}

func (s *Service) requestPasswordResetOTP(ctx context.Context, rawEmail string) error {
	normEmail := strings.ToLower(strings.TrimSpace(rawEmail))
	if normEmail == "" || s.pool == nil || strings.TrimSpace(s.cfg.SMTP.OTPSecret) == "" {
		return nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var (
		userID      pgtype.UUID
		authSubject pgtype.UUID
	)
	err = tx.QueryRow(ctx, `
		SELECT u.id, u.auth_subject
		FROM pmrg.app_users u
		JOIN pmrg.user_emails ue ON ue.user_id = u.id
		WHERE ue.email = $1
		  AND ue.verified_at IS NOT NULL
		  AND ue.is_login_enabled = true
		  AND u.status = 'active'
		  AND u.deleted_at IS NULL
		LIMIT 1
		FOR UPDATE OF u
	`, normEmail).Scan(&userID, &authSubject)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || !authSubject.Valid {
		return err
	}

	var (
		prevEventID pgtype.UUID
		prevRaw     []byte
		inCooldown  bool
		expired     bool
	)
	cErr := tx.QueryRow(ctx, `
		SELECT id,
		       payload,
		       (created_at + interval '60 seconds' > clock_timestamp()) AS in_cooldown,
		       (created_at + interval '10 minutes' <= clock_timestamp()) AS expired
		FROM pmrg.outbox_events
		WHERE event_type = 'password_reset_otp'
		  AND aggregate_id = $1
		ORDER BY created_at DESC
		LIMIT 1
		FOR UPDATE
	`, userID).Scan(&prevEventID, &prevRaw, &inCooldown, &expired)
	if cErr != nil && !errors.Is(cErr, pgx.ErrNoRows) {
		return cErr
	}
	if cErr == nil {
		var p passwordResetPayload
		_ = json.Unmarshal(prevRaw, &p)
		if inCooldown && !expired && !p.Consumed && p.FailedAttempts < 5 {
			return nil
		}
	}

	// Mark prior unconsumed reset challenges consumed and drop unsent pending rows.
	if _, err := tx.Exec(ctx, `
		UPDATE pmrg.outbox_events
		SET payload = jsonb_set(COALESCE(payload, '{}'::jsonb), '{consumed}', 'true')
		WHERE event_type = 'password_reset_otp'
		  AND aggregate_id = $1
		  AND COALESCE((payload->>'consumed')::boolean, false) = false
	`, userID); err != nil {
		return err
	}
	_, _ = tx.Exec(ctx, `
		DELETE FROM pmrg.outbox_events
		WHERE event_type = 'password_reset_otp'
		  AND aggregate_id = $1
		  AND status = 'pending'
	`, userID)

	eventID := uuid.New()
	dedupeKey := "password_reset_otp." + eventID.String()
	initialPayload, _ := json.Marshal(passwordResetPayload{FailedAttempts: 0, Consumed: false})

	if _, err := tx.Exec(ctx, `
		INSERT INTO pmrg.notifications (user_id, event_type, title, body, dedupe_key)
		VALUES ($1, 'password_reset_otp', 'Reset your PMRG Solution password', '', $2)
	`, userID, dedupeKey); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO pmrg.outbox_events (id, event_type, aggregate_type, aggregate_id, dedupe_key, payload)
		VALUES ($1, 'password_reset_otp', 'app_user', $2, $3, $4::jsonb)
	`, pgtype.UUID{Bytes: eventID, Valid: true}, userID, dedupeKey, string(initialPayload)); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func (s *Service) confirmPasswordResetWithOTP(ctx context.Context, rawEmail, token, newPassword, clientIP, userAgent, reqID string) error {
	normEmail := strings.ToLower(strings.TrimSpace(rawEmail))
	trimmedToken := strings.TrimSpace(token)
	if err := ValidateCandidateEmail(normEmail); err != nil {
		return err
	}
	if len(trimmedToken) != 6 {
		return auth.ErrInvalidOTP
	}
	if err := ValidateCandidatePassword(newPassword); err != nil {
		return err
	}
	if !s.localPasswordResetEnabled() || s.pool == nil || strings.TrimSpace(s.cfg.SMTP.OTPSecret) == "" {
		return auth.ErrProviderUnavailable
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	qtx := s.queries.WithTx(tx)

	var (
		userID      pgtype.UUID
		authSubject pgtype.UUID
	)
	err = tx.QueryRow(ctx, `
		SELECT u.id, u.auth_subject
		FROM pmrg.app_users u
		JOIN pmrg.user_emails ue ON ue.user_id = u.id
		WHERE ue.email = $1
		  AND ue.verified_at IS NOT NULL
		  AND ue.is_login_enabled = true
		  AND u.status = 'active'
		  AND u.deleted_at IS NULL
		LIMIT 1
		FOR UPDATE OF u
	`, normEmail).Scan(&userID, &authSubject)
	if errors.Is(err, pgx.ErrNoRows) || !authSubject.Valid {
		return auth.ErrInvalidOTP
	}
	if err != nil {
		return err
	}

	var (
		eventID pgtype.UUID
		raw     []byte
		expired bool
	)
	err = tx.QueryRow(ctx, `
		SELECT id,
		       payload,
		       (created_at + interval '10 minutes' <= clock_timestamp()) AS expired
		FROM pmrg.outbox_events
		WHERE event_type = 'password_reset_otp'
		  AND aggregate_id = $1
		ORDER BY created_at DESC
		LIMIT 1
		FOR UPDATE
	`, userID).Scan(&eventID, &raw, &expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.ErrInvalidOTP
	}
	if err != nil {
		return err
	}

	var p passwordResetPayload
	_ = json.Unmarshal(raw, &p)
	if expired || p.Consumed || p.FailedAttempts >= 5 {
		return auth.ErrInvalidOTP
	}

	expectedCode := notifications.PasswordResetCode(s.cfg.SMTP.OTPSecret, eventID.Bytes)
	if subtle.ConstantTimeCompare([]byte(expectedCode), []byte(trimmedToken)) != 1 {
		p.FailedAttempts++
		updatedPayload, _ := json.Marshal(p)
		_, _ = tx.Exec(ctx, `UPDATE pmrg.outbox_events SET payload = $2::jsonb WHERE id = $1`, eventID, string(updatedPayload))
		_ = tx.Commit(ctx)
		return auth.ErrInvalidOTP
	}

	p.Consumed = true
	consumedPayload, _ := json.Marshal(p)
	if _, err := tx.Exec(ctx, `UPDATE pmrg.outbox_events SET payload = $2::jsonb WHERE id = $1`, eventID, string(consumedPayload)); err != nil {
		return err
	}

	subStr := uuid.UUID(authSubject.Bytes).String()
	if txUpdater, ok := s.provider.(auth.TxPasswordResetUpdater); ok {
		if err := txUpdater.SetPasswordBySubjectTx(ctx, tx, subStr, newPassword); err != nil {
			return err
		}
	} else if updater, ok := s.provider.(auth.PasswordResetUpdater); ok {
		if err := updater.SetPasswordBySubject(ctx, subStr, newPassword); err != nil {
			return err
		}
	} else {
		return auth.ErrProviderUnavailable
	}

	if err := qtx.RevokeAllUserSessions(ctx, userID); err != nil {
		return err
	}
	if err := qtx.BumpTokensValidAfter(ctx, userID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}

	s.RevokeSubjectInMemory(subStr)
	roles, _ := s.queries.ListActiveUserRoles(ctx, userID)
	s.writeAudit(ctx, &userID, strings.Join(roles, ","), reqID, clientIP, userAgent, "PASSWORD_RESET_OTP", "app_user", uuid.UUID(userID.Bytes).String(), nil)
	return nil
}
