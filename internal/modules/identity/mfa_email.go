package identity

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
)

type emailMFAChallenge struct {
	userID    uuid.UUID
	email     string
	code      string
	expiresAt time.Time
	attempts  int
}

type emailMFAStore struct {
	mu    sync.Mutex
	items map[string]*emailMFAChallenge
}

func newEmailMFAStore() *emailMFAStore {
	return &emailMFAStore{items: make(map[string]*emailMFAChallenge)}
}

func generate6DigitOTP() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", binary.BigEndian.Uint64(b[:])%1_000_000), nil
}

func (s *Service) enrollEmailMFA(ctx context.Context, actor AuthenticatedUser) (auth.MFAEnrollment, error) {
	code, err := generate6DigitOTP()
	if err != nil {
		return auth.MFAEnrollment{}, err
	}
	eventID := uuid.New()
	factorID := "email_" + eventID.String()
	dedupeKey := "admin_mfa_otp." + eventID.String()
	title := "PMRG Admin Login Verification Code"
	body := fmt.Sprintf("Your PMRG Admin login verification code is %s.\n\nThis code is valid for 10 minutes. If you did not attempt to sign in, please ignore this email.", code)

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO pmrg.notifications (user_id, event_type, title, body, dedupe_key)
			VALUES ($1, 'admin_mfa_otp', $2, $3, $4)`,
			actor.UserID, title, body, dedupeKey,
		); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO pmrg.outbox_events (id, event_type, aggregate_type, aggregate_id, dedupe_key)
			VALUES ($1, 'admin_mfa_otp', 'app_user', $2, $3)`,
			eventID, actor.UserID, dedupeKey,
		)
		return err
	})
	if err != nil {
		return auth.MFAEnrollment{}, err
	}

	s.emailMFA.mu.Lock()
	for k, v := range s.emailMFA.items {
		if time.Now().UTC().After(v.expiresAt) || v.userID == actor.UserID {
			delete(s.emailMFA.items, k)
		}
	}
	s.emailMFA.items[factorID] = &emailMFAChallenge{
		userID:    actor.UserID,
		email:     strings.ToLower(strings.TrimSpace(actor.PrimaryEmail)),
		code:      code,
		expiresAt: time.Now().UTC().Add(10 * time.Minute),
	}
	s.emailMFA.mu.Unlock()

	return auth.MFAEnrollment{FactorID: factorID}, nil
}

func (s *Service) verifyEmailMFA(ctx context.Context, accessToken, factorID, code string) (auth.SessionTokens, error) {
	claims, err := s.verifier.Verify(accessToken)
	if err != nil {
		return auth.SessionTokens{}, auth.ErrUnauthorized
	}
	upgrader, ok := s.provider.(auth.AAL2Upgrader)
	if !ok {
		return auth.SessionTokens{}, auth.ErrProviderUnavailable
	}

	trimmed := strings.TrimSpace(code)
	s.emailMFA.mu.Lock()
	ch, exists := s.emailMFA.items[factorID]
	if !exists {
		s.emailMFA.mu.Unlock()
		return auth.SessionTokens{}, auth.ErrInvalidMFACode
	}
	if time.Now().UTC().After(ch.expiresAt) || ch.attempts >= 5 || !strings.EqualFold(claims.Email, ch.email) {
		delete(s.emailMFA.items, factorID)
		s.emailMFA.mu.Unlock()
		return auth.SessionTokens{}, auth.ErrInvalidMFACode
	}
	if subtle.ConstantTimeCompare([]byte(ch.code), []byte(trimmed)) != 1 {
		ch.attempts++
		if ch.attempts >= 5 {
			delete(s.emailMFA.items, factorID)
		}
		s.emailMFA.mu.Unlock()
		return auth.SessionTokens{}, auth.ErrInvalidMFACode
	}
	delete(s.emailMFA.items, factorID)
	s.emailMFA.mu.Unlock()

	return upgrader.UpgradeToAAL2(ctx, accessToken)
}
