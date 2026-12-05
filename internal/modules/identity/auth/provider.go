package auth

import (
	"context"
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

var (
	ErrInvalidCredentials  = errors.New("invalid credentials")
	ErrInvalidOTP          = errors.New("invalid or expired verification token")
	ErrInvalidMFACode      = errors.New("invalid MFA verification code")
	ErrUserAlreadyExists   = errors.New("provider user already exists")
	ErrProviderUnavailable = errors.New("authentication provider unavailable")
	ErrUnauthorized        = errors.New("unauthorized")
)

// SessionTokens represents tokens returned by an authentication provider.
// Tokens must never be logged.
type SessionTokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int64
	TokenType    string
	AAL          string
}

// ProviderUser represents an external auth identity.
type ProviderUser struct {
	AuthSubject   string
	Email         string
	EmailVerified bool
	AAL           string
}

// CreateProviderUserRequest holds inputs to create an external auth identity.
type CreateProviderUserRequest struct {
	Email        string
	Password     string
	EmailConfirm bool
	FullName     string
}

// MFAEnrollment represents TOTP enrollment details from the auth provider.
type MFAEnrollment struct {
	FactorID string
	QRCode   string
	Secret   string
	URI      string
}

// Provider abstracts external authentication operations (local_test or supabase).
type Provider interface {
	Name() string
	Login(ctx context.Context, email, password string) (SessionTokens, error)
	Refresh(ctx context.Context, refreshToken string) (SessionTokens, error)
	Logout(ctx context.Context, accessToken string) error
	VerifyEmail(ctx context.Context, email, token, verifyType string) (SessionTokens, error)
	ResendVerification(ctx context.Context, email string) error
	ForgotPassword(ctx context.Context, email string) error
	ResetPassword(ctx context.Context, accessToken, newPassword string) error
	CreateUser(ctx context.Context, req CreateProviderUserRequest) (ProviderUser, error)
	DeleteUser(ctx context.Context, authSubject string) error
	GetUser(ctx context.Context, accessToken string) (ProviderUser, error)
	EnrollMFA(ctx context.Context, accessToken, friendlyName string) (MFAEnrollment, error)
	VerifyMFA(ctx context.Context, accessToken, factorID, code string) (SessionTokens, error)
	KeyFunc() jwt.Keyfunc
}

// RegistrationConfirmer is implemented by providers whose registration OTP
// verification is driven transactionally by the identity service.
type RegistrationConfirmer interface {
	ConfirmRegistration(ctx context.Context, email, authSubject string) (SessionTokens, error)
}

// AAL2Upgrader upgrades an authenticated aal1 session to aal2 after email OTP verification.
type AAL2Upgrader interface {
	UpgradeToAAL2(ctx context.Context, accessToken string) (SessionTokens, error)
}

// VerifiedClaims holds validated, trusted JWT claims.
type VerifiedClaims struct {
	Subject   string
	Email     string
	SessionID string
	AAL       string
	IssuedAt  time.Time
	ExpiresAt time.Time
}
