package identity

import (
	"sync"
	"time"

	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
)

type revocationEntry struct {
	revokedAt time.Time
	expiresAt time.Time
}

type revocationCache struct {
	mu       sync.RWMutex
	subjects map[string]revocationEntry
	sessions map[string]revocationEntry
}

func newRevocationCache() *revocationCache {
	return &revocationCache{
		subjects: make(map[string]revocationEntry),
		sessions: make(map[string]revocationEntry),
	}
}

func (c *revocationCache) revokeSubject(subject string, ttl time.Duration) {
	if subject == "" || c == nil {
		return
	}
	if ttl <= 0 {
		ttl = 20 * time.Minute
	}
	now := time.Now().UTC()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(now)
	c.subjects[subject] = revocationEntry{
		revokedAt: now.Truncate(time.Second).Add(time.Second),
		expiresAt: now.Add(ttl),
	}
}

func (c *revocationCache) revokeSession(sessionID string, ttl time.Duration) {
	if sessionID == "" || c == nil {
		return
	}
	if ttl <= 0 {
		ttl = 20 * time.Minute
	}
	now := time.Now().UTC()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(now)
	c.sessions[sessionID] = revocationEntry{
		revokedAt: now,
		expiresAt: now.Add(ttl),
	}
}

func (c *revocationCache) isRevoked(subject, sessionID string, issuedAt time.Time) bool {
	if c == nil {
		return false
	}
	now := time.Now().UTC()
	c.mu.RLock()
	defer c.mu.RUnlock()
	if sessionID != "" {
		if entry, ok := c.sessions[sessionID]; ok && now.Before(entry.expiresAt) {
			return true
		}
	}
	if subject != "" {
		if entry, ok := c.subjects[subject]; ok && now.Before(entry.expiresAt) {
			if !issuedAt.After(entry.revokedAt) {
				return true
			}
		}
	}
	return false
}

func (c *revocationCache) pruneLocked(now time.Time) {
	for k, v := range c.subjects {
		if !now.Before(v.expiresAt) {
			delete(c.subjects, k)
		}
	}
	for k, v := range c.sessions {
		if !now.Before(v.expiresAt) {
			delete(c.sessions, k)
		}
	}
}

// RevokeSubjectInMemory immediately invalidates existing access JWTs for authSubject
// in RAM (with zero DB cost on stateless sync probes).
func (s *Service) RevokeSubjectInMemory(authSubject string) {
	s.revocations.revokeSubject(authSubject, s.cfg.AccessTokenTTL+time.Minute)
}

// RevokeSessionInMemory immediately invalidates existing access JWTs for sessionID in RAM.
func (s *Service) RevokeSessionInMemory(sessionID string) {
	s.revocations.revokeSession(sessionID, s.cfg.AccessTokenTTL+time.Minute)
}

// IsTokenRevokedInMemory reports whether subject or sessionID has an active in-memory revocation.
func (s *Service) IsTokenRevokedInMemory(subject, sessionID string, issuedAt time.Time) bool {
	return s.revocations.isRevoked(subject, sessionID, issuedAt)
}

// VerifyAccessTokenFast validates the JWT signature, issuer, audience, expiration,
// and in-memory revocation cache with zero database queries.
func (s *Service) VerifyAccessTokenFast(token string) (auth.VerifiedClaims, bool) {
	claims, err := s.verifier.Verify(token)
	if err != nil {
		return auth.VerifiedClaims{}, false
	}
	if s.revocations.isRevoked(claims.Subject, claims.SessionID, claims.IssuedAt) {
		return auth.VerifiedClaims{}, false
	}
	return claims, true
}
