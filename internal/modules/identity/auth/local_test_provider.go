package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

type localUserRecord struct {
	Subject       string
	Email         string
	Password      string
	EmailVerified bool
	MFAEnrolled   bool
	MFAFactorID   string
	MFACode       string
}

// LocalTestProvider is a strictly development/test-only authentication provider
// using ephemeral ES256 signing keys and synthetic in-memory test identities.
type LocalTestProvider struct {
	issuer   string
	audience string
	ttl      time.Duration
	kid      string
	privKey  *ecdsa.PrivateKey

	mu            sync.RWMutex
	usersByEmail  map[string]*localUserRecord
	usersBySub    map[string]*localUserRecord
	refreshTokens map[string]refreshEntry
	injectedErr   error
}

type refreshEntry struct {
	Subject string
	AAL     string
}

// NewLocalTestProvider creates a local_test provider with an ephemeral ES256 keypair.
func NewLocalTestProvider(issuer, audience string, accessTTL time.Duration) (*LocalTestProvider, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ephemeral ES256 key: %w", err)
	}
	return &LocalTestProvider{
		issuer:        issuer,
		audience:      audience,
		ttl:           accessTTL,
		kid:           "local-test-es256-1",
		privKey:       priv,
		usersByEmail:  make(map[string]*localUserRecord),
		usersBySub:    make(map[string]*localUserRecord),
		refreshTokens: make(map[string]refreshEntry),
	}, nil
}

func (p *LocalTestProvider) Name() string {
	return "local_test"
}

// SetSimulatedFailure injects a deterministic error for testing provider outages.
func (p *LocalTestProvider) SetSimulatedFailure(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.injectedErr = err
}

// SeedTestUser registers a synthetic test user in memory for local/test workflows.
func (p *LocalTestProvider) SeedTestUser(subject, email, password string, verified bool, mfaCode string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	norm := strings.ToLower(strings.TrimSpace(email))
	rec := &localUserRecord{
		Subject:       subject,
		Email:         norm,
		Password:      password,
		EmailVerified: verified,
		MFAEnrolled:   mfaCode != "",
		MFAFactorID:   "factor_" + subject,
		MFACode:       mfaCode,
	}
	p.usersByEmail[norm] = rec
	p.usersBySub[subject] = rec
}

func (p *LocalTestProvider) KeyFunc() jwt.Keyfunc {
	return func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)
		if kid != p.kid {
			return nil, fmt.Errorf("unknown key id %q", kid)
		}
		return &p.privKey.PublicKey, nil
	}
}

func (p *LocalTestProvider) Login(_ context.Context, email, password string) (SessionTokens, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectedErr != nil {
		return SessionTokens{}, p.injectedErr
	}
	norm := strings.ToLower(strings.TrimSpace(email))
	u, ok := p.usersByEmail[norm]
	if !ok || !u.EmailVerified || u.Password != password {
		return SessionTokens{}, ErrInvalidCredentials
	}
	return p.issueSessionLocked(u, "aal1")
}

func (p *LocalTestProvider) Refresh(_ context.Context, refreshToken string) (SessionTokens, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectedErr != nil {
		return SessionTokens{}, p.injectedErr
	}
	entry, ok := p.refreshTokens[refreshToken]
	if !ok {
		return SessionTokens{}, ErrInvalidCredentials
	}
	u, ok := p.usersBySub[entry.Subject]
	if !ok {
		return SessionTokens{}, ErrInvalidCredentials
	}
	// Rotate refresh token.
	delete(p.refreshTokens, refreshToken)
	return p.issueSessionLocked(u, entry.AAL)
}

func (p *LocalTestProvider) Logout(_ context.Context, _ string) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.injectedErr
}

func (p *LocalTestProvider) VerifyEmail(_ context.Context, email, token, _ string) (SessionTokens, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectedErr != nil {
		return SessionTokens{}, p.injectedErr
	}
	norm := strings.ToLower(strings.TrimSpace(email))
	u, ok := p.usersByEmail[norm]
	if !ok || token != "valid-otp" {
		return SessionTokens{}, ErrInvalidOTP
	}
	u.EmailVerified = true
	return p.issueSessionLocked(u, "aal1")
}

func (p *LocalTestProvider) ResendVerification(_ context.Context, _ string) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.injectedErr
}

// ConfirmRegistration follows the identity service's transactional OTP check.
func (p *LocalTestProvider) ConfirmRegistration(_ context.Context, email, subject string) (SessionTokens, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectedErr != nil {
		return SessionTokens{}, p.injectedErr
	}
	u := p.usersByEmail[email]
	if u == nil || u.Subject != subject {
		return SessionTokens{}, ErrInvalidOTP
	}
	tokens, err := p.issueSessionLocked(u, "aal1")
	if err == nil {
		u.EmailVerified = true
	}
	return tokens, err
}

// UpdatePendingPassword updates the password for an unverified in-memory test user.
func (p *LocalTestProvider) UpdatePendingPassword(_ context.Context, authSubject, newPassword string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectedErr != nil {
		return p.injectedErr
	}
	u, ok := p.usersBySub[authSubject]
	if !ok || u.EmailVerified {
		return ErrUserAlreadyExists
	}
	u.Password = newPassword
	return nil
}

func (p *LocalTestProvider) ForgotPassword(_ context.Context, _ string) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.injectedErr
}

func (p *LocalTestProvider) VerifyCurrentPassword(_ context.Context, accessToken, currentPassword string) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.injectedErr != nil {
		return p.injectedErr
	}
	claims, err := NewJWTVerifier(p.issuer, p.audience, p.KeyFunc()).Verify(accessToken)
	if err != nil {
		return ErrUnauthorized
	}
	u, ok := p.usersBySub[claims.Subject]
	if !ok {
		return ErrUnauthorized
	}
	if u.Password != currentPassword {
		return ErrInvalidCredentials
	}
	return nil
}

func (p *LocalTestProvider) SetPasswordBySubject(_ context.Context, authSubject, newPassword string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectedErr != nil {
		return p.injectedErr
	}
	u, ok := p.usersBySub[authSubject]
	if !ok {
		return ErrUnauthorized
	}
	u.Password = newPassword
	return nil
}

func (p *LocalTestProvider) ResetPassword(_ context.Context, accessToken, newPassword string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectedErr != nil {
		return p.injectedErr
	}
	claims, err := NewJWTVerifier(p.issuer, p.audience, p.KeyFunc()).Verify(accessToken)
	if err != nil {
		return ErrUnauthorized
	}
	u, ok := p.usersBySub[claims.Subject]
	if !ok {
		return ErrUnauthorized
	}
	u.Password = newPassword
	return nil
}

func (p *LocalTestProvider) CreateUser(_ context.Context, req CreateProviderUserRequest) (ProviderUser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectedErr != nil {
		return ProviderUser{}, p.injectedErr
	}
	norm := strings.ToLower(strings.TrimSpace(req.Email))
	if _, exists := p.usersByEmail[norm]; exists {
		return ProviderUser{}, ErrUserAlreadyExists
	}
	sub := uuid.NewString()
	rec := &localUserRecord{
		Subject:       sub,
		Email:         norm,
		Password:      req.Password,
		EmailVerified: req.EmailConfirm,
		MFAFactorID:   "factor_" + sub,
		MFACode:       "123456",
	}
	p.usersByEmail[norm] = rec
	p.usersBySub[sub] = rec
	return ProviderUser{
		AuthSubject:   sub,
		Email:         norm,
		EmailVerified: req.EmailConfirm,
		AAL:           "aal1",
	}, nil
}

func (p *LocalTestProvider) DeleteUser(_ context.Context, authSubject string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectedErr != nil {
		return p.injectedErr
	}
	if u, ok := p.usersBySub[authSubject]; ok {
		delete(p.usersByEmail, u.Email)
		delete(p.usersBySub, authSubject)
	}
	return nil
}

func (p *LocalTestProvider) GetUser(_ context.Context, accessToken string) (ProviderUser, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.injectedErr != nil {
		return ProviderUser{}, p.injectedErr
	}
	claims, err := NewJWTVerifier(p.issuer, p.audience, p.KeyFunc()).Verify(accessToken)
	if err != nil {
		return ProviderUser{}, ErrUnauthorized
	}
	u, ok := p.usersBySub[claims.Subject]
	if !ok {
		return ProviderUser{}, ErrUnauthorized
	}
	return ProviderUser{
		AuthSubject:   u.Subject,
		Email:         u.Email,
		EmailVerified: u.EmailVerified,
		AAL:           claims.AAL,
	}, nil
}

func (p *LocalTestProvider) EnrollMFA(_ context.Context, accessToken, _ string) (MFAEnrollment, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectedErr != nil {
		return MFAEnrollment{}, p.injectedErr
	}
	claims, err := NewJWTVerifier(p.issuer, p.audience, p.KeyFunc()).Verify(accessToken)
	if err != nil {
		return MFAEnrollment{}, ErrUnauthorized
	}
	u, ok := p.usersBySub[claims.Subject]
	if !ok {
		return MFAEnrollment{}, ErrUnauthorized
	}
	u.MFAEnrolled = true
	if u.MFACode == "" {
		u.MFACode = "123456"
	}
	return MFAEnrollment{
		FactorID: u.MFAFactorID,
		QRCode:   "<svg>local-test-qr</svg>",
		Secret:   "LOCALTESTSECRET",
		URI:      fmt.Sprintf("otpauth://totp/PMRG:%s?secret=LOCALTESTSECRET&issuer=PMRG", u.Email),
	}, nil
}

func (p *LocalTestProvider) VerifyMFA(_ context.Context, accessToken, factorID, code string) (SessionTokens, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectedErr != nil {
		return SessionTokens{}, p.injectedErr
	}
	claims, err := NewJWTVerifier(p.issuer, p.audience, p.KeyFunc()).Verify(accessToken)
	if err != nil {
		return SessionTokens{}, ErrUnauthorized
	}
	u, ok := p.usersBySub[claims.Subject]
	if !ok || !u.MFAEnrolled || u.MFAFactorID != factorID || u.MFACode != code {
		return SessionTokens{}, ErrInvalidMFACode
	}
	return p.issueSessionLocked(u, "aal2")
}

// IssueTestToken signs a token for a seeded user with custom AAL and issued/expiry offsets (for tests).
func (p *LocalTestProvider) IssueTestToken(subject, aal, sessionID string, issuedAt, expiresAt time.Time) (string, error) {
	p.mu.RLock()
	u, ok := p.usersBySub[subject]
	p.mu.RUnlock()
	if !ok {
		return "", ErrUnauthorized
	}
	return p.signJWT(u.Subject, u.Email, aal, sessionID, issuedAt, expiresAt)
}

func (p *LocalTestProvider) issueSessionLocked(u *localUserRecord, aal string) (SessionTokens, error) {
	now := time.Now().UTC().Truncate(time.Second)
	sessionID := uuid.NewString()
	accessToken, err := p.signJWT(u.Subject, u.Email, aal, sessionID, now, now.Add(p.ttl))
	if err != nil {
		return SessionTokens{}, err
	}
	refresh := "rt_" + uuid.NewString()
	p.refreshTokens[refresh] = refreshEntry{Subject: u.Subject, AAL: aal}
	return SessionTokens{
		AccessToken:  accessToken,
		RefreshToken: refresh,
		ExpiresIn:    int64(p.ttl.Seconds()),
		TokenType:    "bearer",
		AAL:          aal,
	}, nil
}

func (p *LocalTestProvider) signJWT(subject, email, aal, sessionID string, issuedAt, expiresAt time.Time) (string, error) {
	claims := rawClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    p.issuer,
			Subject:   subject,
			Audience:  jwt.ClaimStrings{p.audience},
			IssuedAt:  jwt.NewNumericDate(issuedAt),
			NotBefore: jwt.NewNumericDate(issuedAt),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
		},
		Email:     email,
		AAL:       aal,
		SessionID: sessionID,
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	tok.Header["kid"] = p.kid
	return tok.SignedString(p.privKey)
}
