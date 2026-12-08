package identity

import (
	"context"
	"crypto/subtle"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/notifications"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

func (s *Service) localRegistrationEmail() bool {
	return s.cfg.SMTP.Enabled && (s.provider.Name() == "local_test" || s.provider.Name() == "postgres")
}

func queueRegistrationCode(ctx context.Context, q *db.Queries, userID pgtype.UUID) error {
	return q.QueueRegistrationVerification(ctx, db.QueueRegistrationVerificationParams{
		UserID: userID, EventID: pgtype.UUID{Bytes: uuid.New(), Valid: true},
	})
}

func replaceRegistrationCode(ctx context.Context, tx pgx.Tx, q *db.Queries, userID, prevEventID pgtype.UUID) error {
	if err := queueRegistrationCode(ctx, q, userID); err != nil {
		return err
	}
	if prevEventID.Valid {
		// Remove superseded unsent event so stale pending outbox rows don't accumulate.
		_, _ = tx.Exec(ctx, `DELETE FROM pmrg.outbox_events WHERE id = $1 AND status = 'pending'`, prevEventID)
	}
	return nil
}

func (s *Service) resendRegistrationCode(ctx context.Context, email string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.queries.WithTx(tx)
		user, err := q.LockPendingRegistration(ctx, email)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		challenge, err := q.GetRegistrationVerification(ctx, user.ID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if challenge.Cooldown || challenge.ConsumedAt.Valid {
			return nil
		}
		return replaceRegistrationCode(ctx, tx, q, user.ID, challenge.EventID)
	})
}

func (s *Service) verifyRegistrationCode(ctx context.Context, email, token string) (auth.SessionTokens, error) {
	provider, ok := s.provider.(auth.RegistrationConfirmer)
	if !ok {
		return auth.SessionTokens{}, auth.ErrProviderUnavailable
	}
	var tokens auth.SessionTokens
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.queries.WithTx(tx)
		user, err := q.LockPendingRegistration(ctx, email)
		if err != nil {
			return err
		}
		challenge, err := q.GetRegistrationVerification(ctx, user.ID)
		if err != nil {
			return err
		}
		if challenge.Expired || challenge.ConsumedAt.Valid || challenge.FailedAttempts >= 5 {
			return auth.ErrInvalidOTP
		}
		code := notifications.RegistrationCode(s.cfg.SMTP.OTPSecret, challenge.EventID.Bytes)
		if subtle.ConstantTimeCompare([]byte(code), []byte(token)) != 1 {
			return q.IncrementRegistrationVerificationAttempts(ctx, user.ID)
		}
		rows, err := q.ConsumeRegistrationVerification(ctx, user.ID)
		if err != nil {
			return err
		}
		if rows != 1 {
			return auth.ErrInvalidOTP
		}
		if _, err := q.UpdateAppUserStatus(ctx, db.UpdateAppUserStatusParams{ID: user.ID, Status: "active"}); err != nil {
			return err
		}
		if _, err := q.MarkUserEmailVerified(ctx, db.MarkUserEmailVerifiedParams{UserID: user.ID, Email: email}); err != nil {
			return err
		}
		tokens, err = provider.ConfirmRegistration(ctx, email, uuid.UUID(user.AuthSubject.Bytes).String())
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && tokens.AccessToken == "") {
		return auth.SessionTokens{}, auth.ErrInvalidOTP
	}
	return tokens, err
}
