package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
	"golang.org/x/crypto/bcrypt"
)

// PostgresProvider implements persistent authentication backed by PostgreSQL
// (pmrg.local_auth_credentials and pmrg.local_auth_refresh_tokens) with
// deterministic ES256 JWT signing keys derived from a backend secret.
type PostgresProvider struct {
	pool       *pgxpool.Pool
	queries    *db.Queries
	issuer     string
	audience   string
	accessTTL  time.Duration
	refreshTTL time.Duration
	kid        string
	privKey    *ecdsa.PrivateKey
	verifier   *JWTVerifier
}

// NewPostgresProvider creates a persistent PostgreSQL-backed auth provider.
func NewPostgresProvider(pool *pgxpool.Pool, issuer, audience, signingSecret string, accessTTL, refreshTTL time.Duration) (*PostgresProvider, error) {
	if pool == nil {
		return nil, errors.New("postgres auth provider requires a database pool")
	}
	if len(signingSecret) < 32 {
		return nil, errors.New("postgres auth provider requires a signing secret of at least 32 characters")
	}
	if accessTTL <= 0 {
		accessTTL = 15 * time.Minute
	}
	if refreshTTL <= 0 {
		refreshTTL = 7 * 24 * time.Hour
	}
	priv := deriveP256Key(signingSecret)
	p := &PostgresProvider{
		pool:       pool,
		queries:    db.New(pool),
		issuer:     issuer,
		audience:   audience,
		accessTTL:  accessTTL,
		refreshTTL: refreshTTL,
		kid:        "pmrg-pg-es256-1",
		privKey:    priv,
	}
	p.verifier = NewJWTVerifier(issuer, audience, p.KeyFunc())
	return p, nil
}

func deriveP256Key(secret string) *ecdsa.PrivateKey {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("pmrg:postgres-auth-es256:v1"))
	d := new(big.Int).SetBytes(mac.Sum(nil))
	curve := elliptic.P256()
	nMinus1 := new(big.Int).Sub(curve.Params().N, big.NewInt(1))
	d.Mod(d, nMinus1)
	d.Add(d, big.NewInt(1))
	x, y := curve.ScalarBaseMult(d.Bytes())
	return &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{Curve: curve, X: x, Y: y},
		D:         d,
	}
}

func (p *PostgresProvider) Name() string {
	return "postgres"
}

func (p *PostgresProvider) KeyFunc() jwt.Keyfunc {
	return func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)
		if kid != p.kid {
			return nil, fmt.Errorf("unknown key id %q", kid)
		}
		return &p.privKey.PublicKey, nil
	}
}

func (p *PostgresProvider) CreateUser(ctx context.Context, req CreateProviderUserRequest) (ProviderUser, error) {
	normEmail := strings.ToLower(strings.TrimSpace(req.Email))
	if normEmail == "" || req.Password == "" {
		return ProviderUser{}, ErrInvalidCredentials
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return ProviderUser{}, ErrProviderUnavailable
	}
	sub := uuid.New()
	row, err := p.queries.CreateLocalAuthCredential(ctx, db.CreateLocalAuthCredentialParams{
		AuthSubject:   pgtype.UUID{Bytes: sub, Valid: true},
		Lower:         normEmail,
		PasswordHash:  string(hash),
		EmailVerified: req.EmailConfirm,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ProviderUser{}, ErrUserAlreadyExists
		}
		return ProviderUser{}, ErrProviderUnavailable
	}
	return ProviderUser{
		AuthSubject:   uuid.UUID(row.AuthSubject.Bytes).String(),
		Email:         row.Email,
		EmailVerified: row.EmailVerified,
		AAL:           "aal1",
	}, nil
}

func (p *PostgresProvider) DeleteUser(ctx context.Context, authSubject string) error {
	id, err := uuid.Parse(authSubject)
	if err != nil {
		return ErrInvalidCredentials
	}
	if err := p.queries.DeleteLocalAuthCredential(ctx, pgtype.UUID{Bytes: id, Valid: true}); err != nil {
		return ErrProviderUnavailable
	}
	return nil
}

func (p *PostgresProvider) Login(ctx context.Context, email, password string) (SessionTokens, error) {
	normEmail := strings.ToLower(strings.TrimSpace(email))
	cred, err := p.queries.GetLocalAuthCredentialByEmail(ctx, normEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionTokens{}, ErrInvalidCredentials
	}
	if err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}
	if !cred.EmailVerified {
		return SessionTokens{}, ErrInvalidCredentials
	}
	if err := bcrypt.CompareHashAndPassword([]byte(cred.PasswordHash), []byte(password)); err != nil {
		return SessionTokens{}, ErrInvalidCredentials
	}
	return p.issueSession(ctx, cred.AuthSubject, cred.Email, "aal1")
}

func (p *PostgresProvider) Refresh(ctx context.Context, refreshToken string) (SessionTokens, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return SessionTokens{}, ErrInvalidCredentials
	}
	tokenHash := hashRefreshToken(refreshToken)
	var out SessionTokens
	err := pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
		q := p.queries.WithTx(tx)
		consumed, err := q.ConsumeLocalAuthRefreshToken(ctx, tokenHash)
		if err != nil {
			return err
		}
		cred, err := q.GetLocalAuthCredentialBySubject(ctx, consumed.AuthSubject)
		if err != nil {
			return err
		}
		out, err = p.issueSessionWithQueries(ctx, q, cred.AuthSubject, cred.Email, consumed.Aal)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionTokens{}, ErrInvalidCredentials
	}
	if err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}
	return out, nil
}

func (p *PostgresProvider) Logout(ctx context.Context, accessToken string) error {
	claims, err := p.verifier.Verify(accessToken)
	if err != nil {
		return nil
	}
	if sid, err := uuid.Parse(claims.SessionID); err == nil {
		_ = p.queries.RevokeLocalAuthRefreshTokensBySession(ctx, pgtype.UUID{Bytes: sid, Valid: true})
		return nil
	}
	if sub, err := uuid.Parse(claims.Subject); err == nil {
		_ = p.queries.RevokeLocalAuthRefreshTokensBySubject(ctx, pgtype.UUID{Bytes: sub, Valid: true})
	}
	return nil
}

func (p *PostgresProvider) VerifyEmail(ctx context.Context, email, _ string, _ string) (SessionTokens, error) {
	// Registration OTP verification is handled transactionally via ConfirmRegistration.
	return SessionTokens{}, ErrInvalidOTP
}

func (p *PostgresProvider) ConfirmRegistration(ctx context.Context, email, authSubject string) (SessionTokens, error) {
	sub, err := uuid.Parse(authSubject)
	if err != nil {
		return SessionTokens{}, ErrInvalidOTP
	}
	subUUID := pgtype.UUID{Bytes: sub, Valid: true}
	if err := p.queries.MarkLocalAuthEmailVerified(ctx, subUUID); err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}
	return p.issueSession(ctx, subUUID, strings.ToLower(strings.TrimSpace(email)), "aal1")
}

type sqlExecer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

func updatePendingPasswordWithExec(ctx context.Context, exec sqlExecer, authSubject, newPassword string) error {
	sub, err := uuid.Parse(authSubject)
	if err != nil || strings.TrimSpace(newPassword) == "" {
		return ErrInvalidCredentials
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return ErrProviderUnavailable
	}
	tag, err := exec.Exec(ctx, `
		UPDATE pmrg.local_auth_credentials
		SET password_hash = $2, updated_at = now()
		WHERE auth_subject = $1 AND email_verified = false
	`, pgtype.UUID{Bytes: sub, Valid: true}, string(hash))
	if err != nil {
		return ErrProviderUnavailable
	}
	if tag.RowsAffected() != 1 {
		return ErrUserAlreadyExists
	}
	return nil
}

// UpdatePendingPassword updates the password hash only while the credential remains unverified.
func (p *PostgresProvider) UpdatePendingPassword(ctx context.Context, authSubject, newPassword string) error {
	return updatePendingPasswordWithExec(ctx, p.pool, authSubject, newPassword)
}

// UpdatePendingPasswordTx updates the password hash inside an existing transaction while unverified.
func (p *PostgresProvider) UpdatePendingPasswordTx(ctx context.Context, tx pgx.Tx, authSubject, newPassword string) error {
	return updatePendingPasswordWithExec(ctx, tx, authSubject, newPassword)
}

func (p *PostgresProvider) UpgradeToAAL2(ctx context.Context, accessToken string) (SessionTokens, error) {
	claims, err := p.verifier.Verify(accessToken)
	if err != nil {
		return SessionTokens{}, ErrUnauthorized
	}
	sub, err := uuid.Parse(claims.Subject)
	if err != nil {
		return SessionTokens{}, ErrUnauthorized
	}
	return p.issueSession(ctx, pgtype.UUID{Bytes: sub, Valid: true}, strings.ToLower(strings.TrimSpace(claims.Email)), "aal2")
}

func (p *PostgresProvider) ResendVerification(_ context.Context, _ string) error {
	// Handled by identity service via pmrg.registration_verifications + outbox_events.
	return nil
}

func (p *PostgresProvider) ForgotPassword(_ context.Context, _ string) error {
	return nil
}

// VerifyCurrentPassword checks that currentPassword matches the stored bcrypt hash for accessToken's subject.
func (p *PostgresProvider) VerifyCurrentPassword(ctx context.Context, accessToken, currentPassword string) error {
	if strings.TrimSpace(currentPassword) == "" {
		return ErrInvalidCredentials
	}
	claims, err := p.verifier.Verify(accessToken)
	if err != nil {
		return ErrUnauthorized
	}
	sub, err := uuid.Parse(claims.Subject)
	if err != nil {
		return ErrUnauthorized
	}
	cred, err := p.queries.GetLocalAuthCredentialBySubject(ctx, pgtype.UUID{Bytes: sub, Valid: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnauthorized
	}
	if err != nil {
		return ErrProviderUnavailable
	}
	if err := bcrypt.CompareHashAndPassword([]byte(cred.PasswordHash), []byte(currentPassword)); err != nil {
		return ErrInvalidCredentials
	}
	return nil
}

func (p *PostgresProvider) setPasswordBySubjectWithQueries(ctx context.Context, q *db.Queries, sub uuid.UUID, newPassword string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return ErrProviderUnavailable
	}
	subUUID := pgtype.UUID{Bytes: sub, Valid: true}
	if err := q.UpdateLocalAuthPasswordHash(ctx, db.UpdateLocalAuthPasswordHashParams{
		AuthSubject:  subUUID,
		PasswordHash: string(hash),
	}); err != nil {
		return ErrProviderUnavailable
	}
	_ = q.RevokeLocalAuthRefreshTokensBySubject(ctx, subUUID)
	return nil
}

// SetPasswordBySubject updates the password hash by auth_subject and revokes refresh tokens.
func (p *PostgresProvider) SetPasswordBySubject(ctx context.Context, authSubject, newPassword string) error {
	sub, err := uuid.Parse(authSubject)
	if err != nil {
		return ErrUnauthorized
	}
	return p.setPasswordBySubjectWithQueries(ctx, p.queries, sub, newPassword)
}

// SetPasswordBySubjectTx updates the password hash by auth_subject inside tx and revokes refresh tokens.
func (p *PostgresProvider) SetPasswordBySubjectTx(ctx context.Context, tx pgx.Tx, authSubject, newPassword string) error {
	sub, err := uuid.Parse(authSubject)
	if err != nil {
		return ErrUnauthorized
	}
	return p.setPasswordBySubjectWithQueries(ctx, p.queries.WithTx(tx), sub, newPassword)
}

func (p *PostgresProvider) ResetPassword(ctx context.Context, accessToken, newPassword string) error {
	claims, err := p.verifier.Verify(accessToken)
	if err != nil {
		return ErrUnauthorized
	}
	sub, err := uuid.Parse(claims.Subject)
	if err != nil {
		return ErrUnauthorized
	}
	return p.setPasswordBySubjectWithQueries(ctx, p.queries, sub, newPassword)
}

func (p *PostgresProvider) GetUser(ctx context.Context, accessToken string) (ProviderUser, error) {
	claims, err := p.verifier.Verify(accessToken)
	if err != nil {
		return ProviderUser{}, ErrUnauthorized
	}
	sub, err := uuid.Parse(claims.Subject)
	if err != nil {
		return ProviderUser{}, ErrUnauthorized
	}
	cred, err := p.queries.GetLocalAuthCredentialBySubject(ctx, pgtype.UUID{Bytes: sub, Valid: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return ProviderUser{}, ErrUnauthorized
	}
	if err != nil {
		return ProviderUser{}, ErrProviderUnavailable
	}
	return ProviderUser{
		AuthSubject:   uuid.UUID(cred.AuthSubject.Bytes).String(),
		Email:         cred.Email,
		EmailVerified: cred.EmailVerified,
		AAL:           claims.AAL,
	}, nil
}

func (p *PostgresProvider) EnrollMFA(ctx context.Context, accessToken, friendlyName string) (MFAEnrollment, error) {
	claims, err := p.verifier.Verify(accessToken)
	if err != nil {
		return MFAEnrollment{}, ErrUnauthorized
	}
	sub, err := uuid.Parse(claims.Subject)
	if err != nil {
		return MFAEnrollment{}, ErrUnauthorized
	}
	subUUID := pgtype.UUID{Bytes: sub, Valid: true}
	cred, err := p.queries.GetLocalAuthCredentialBySubject(ctx, subUUID)
	if errors.Is(err, pgx.ErrNoRows) {
		return MFAEnrollment{}, ErrUnauthorized
	}
	if err != nil {
		return MFAEnrollment{}, ErrProviderUnavailable
	}
	if cred.MfaEnrolled && cred.MfaSecret != "" {
		return MFAEnrollment{FactorID: "totp_" + sub.String()}, nil
	}
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return MFAEnrollment{}, ErrProviderUnavailable
	}
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	if err := p.queries.SetLocalAuthMFASecret(ctx, db.SetLocalAuthMFASecretParams{
		AuthSubject: subUUID,
		MfaSecret:   secret,
	}); err != nil {
		return MFAEnrollment{}, ErrProviderUnavailable
	}
	label := url.PathEscape("PMRG Solution:" + claims.Email)
	if friendlyName != "" {
		label = url.PathEscape(friendlyName + ":" + claims.Email)
	}
	uri := fmt.Sprintf("otpauth://totp/%s?secret=%s&issuer=%s", label, secret, url.QueryEscape("PMRG Solution"))
	return MFAEnrollment{
		FactorID: "totp_" + sub.String(),
		QRCode:   uri,
		Secret:   secret,
		URI:      uri,
	}, nil
}

func (p *PostgresProvider) VerifyMFA(ctx context.Context, accessToken, _ string, code string) (SessionTokens, error) {
	claims, err := p.verifier.Verify(accessToken)
	if err != nil {
		return SessionTokens{}, ErrUnauthorized
	}
	sub, err := uuid.Parse(claims.Subject)
	if err != nil {
		return SessionTokens{}, ErrUnauthorized
	}
	subUUID := pgtype.UUID{Bytes: sub, Valid: true}
	cred, err := p.queries.GetLocalAuthCredentialBySubject(ctx, subUUID)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionTokens{}, ErrUnauthorized
	}
	if err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}
	if cred.MfaSecret == "" || !verifyTOTPCode(cred.MfaSecret, strings.TrimSpace(code), time.Now().UTC()) {
		return SessionTokens{}, ErrInvalidMFACode
	}
	if !cred.MfaEnrolled {
		if err := p.queries.EnableLocalAuthMFA(ctx, subUUID); err != nil {
			return SessionTokens{}, ErrProviderUnavailable
		}
	}
	return p.issueSession(ctx, subUUID, cred.Email, "aal2")
}

func (p *PostgresProvider) issueSession(ctx context.Context, sub pgtype.UUID, email, aal string) (SessionTokens, error) {
	return p.issueSessionWithQueries(ctx, p.queries, sub, email, aal)
}

func (p *PostgresProvider) issueSessionWithQueries(ctx context.Context, q *db.Queries, sub pgtype.UUID, email, aal string) (SessionTokens, error) {
	now := time.Now().UTC()
	sessionID := uuid.New()
	claims := rawClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    p.issuer,
			Subject:   uuid.UUID(sub.Bytes).String(),
			Audience:  jwt.ClaimStrings{p.audience},
			ExpiresAt: jwt.NewNumericDate(now.Add(p.accessTTL)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
		Email:     email,
		AAL:       aal,
		SessionID: sessionID.String(),
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	tok.Header["kid"] = p.kid
	accessToken, err := tok.SignedString(p.privKey)
	if err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}

	rawRefresh := make([]byte, 32)
	if _, err := rand.Read(rawRefresh); err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}
	refreshToken := hex.EncodeToString(rawRefresh)
	if err := q.InsertLocalAuthRefreshToken(ctx, db.InsertLocalAuthRefreshTokenParams{
		TokenHash:   hashRefreshToken(refreshToken),
		AuthSubject: sub,
		SessionID:   pgtype.UUID{Bytes: sessionID, Valid: true},
		Aal:         aal,
		ExpiresAt:   pgtype.Timestamptz{Time: now.Add(p.refreshTTL), Valid: true},
	}); err != nil {
		return SessionTokens{}, ErrProviderUnavailable
	}
	return SessionTokens{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		ExpiresIn:    int64(p.accessTTL.Seconds()),
		TokenType:    "bearer",
		AAL:          aal,
	}, nil
}

func hashRefreshToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func verifyTOTPCode(secret, code string, now time.Time) bool {
	if len(code) != 6 {
		return false
	}
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(secret))
	if err != nil {
		return false
	}
	step := now.Unix() / 30
	for _, offset := range []int64{-1, 0, 1} {
		var buf [8]byte
		binary.BigEndian.PutUint64(buf[:], uint64(step+offset))
		mac := hmac.New(sha1.New, key)
		mac.Write(buf[:])
		sum := mac.Sum(nil)
		idx := sum[len(sum)-1] & 0x0f
		bin := (int(sum[idx]&0x7f) << 24) | (int(sum[idx+1]) << 16) | (int(sum[idx+2]) << 8) | int(sum[idx+3])
		candidate := fmt.Sprintf("%06d", bin%1_000_000)
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(code)) == 1 {
			return true
		}
	}
	return false
}
