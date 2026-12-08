package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

var (
	ErrForbidden          = errors.New("forbidden")
	ErrNotFound           = errors.New("not found")
	ErrConflict           = errors.New("conflict")
	ErrValidation         = errors.New("validation error")
	ErrSelfActionBlocked  = errors.New("cannot modify own role or status")
	ErrEmailAlreadyExists = errors.New("email already exists")
)

// AuthenticatedUser represents a verified, DB-backed application identity.
type AuthenticatedUser struct {
	UserID       uuid.UUID
	AuthSubject  uuid.UUID
	PrimaryEmail string
	FullName     string
	Status       string
	Roles        []string
	AAL          string
	SessionID    string
}

func (u AuthenticatedUser) HasRole(role string) bool {
	for _, r := range u.Roles {
		if r == role {
			return true
		}
	}
	return false
}

// LoginResult holds authenticated user info and provider tokens for cookie setting.
type LoginResult struct {
	User   AuthenticatedUser
	Tokens auth.SessionTokens
}

// ProvisionIdentityRequest models atomic cross-system identity creation (ARCH-03).
type ProvisionIdentityRequest struct {
	FullName      string
	Email         string
	Password      string
	Phone         string
	Role          string
	EmailVerified bool
	ConsentPolicy string
}

// Service implements Phase 2 identity, RBAC, session revocation, consent, and privacy workflows.
type Service struct {
	pool        *pgxpool.Pool
	queries     *db.Queries
	provider    auth.Provider
	verifier    *auth.JWTVerifier
	cfg         config.Config
	logger      *slog.Logger
	emailMFA    *emailMFAStore
	revocations *revocationCache
}

// NewService constructs the identity Service.
func NewService(pool *pgxpool.Pool, provider auth.Provider, cfg config.Config, logger *slog.Logger) *Service {
	return &Service{
		pool:        pool,
		queries:     db.New(pool),
		provider:    provider,
		verifier:    auth.NewJWTVerifier(cfg.AuthIssuer, cfg.AuthAudience, provider.KeyFunc()),
		cfg:         cfg,
		logger:      logger,
		emailMFA:    newEmailMFAStore(),
		revocations: newRevocationCache(),
	}
}

// DeleteAuthSubject deletes an external/local auth provider identity by auth_subject.
func (s *Service) DeleteAuthSubject(ctx context.Context, authSubject string) error {
	return s.provider.DeleteUser(ctx, authSubject)
}

// AuthenticateRequest verifies a bearer/cookie JWT and loads authoritative DB identity & roles.
func (s *Service) AuthenticateRequest(ctx context.Context, token string) (AuthenticatedUser, error) {
	claims, err := s.verifier.Verify(token)
	if err != nil {
		return AuthenticatedUser{}, auth.ErrUnauthorized
	}
	if s.IsTokenRevokedInMemory(claims.Subject, claims.SessionID, claims.IssuedAt) {
		return AuthenticatedUser{}, auth.ErrUnauthorized
	}

	subUUID, err := uuid.Parse(claims.Subject)
	if err != nil {
		return AuthenticatedUser{}, auth.ErrUnauthorized
	}

	userRow, err := s.queries.GetAppUserByAuthSubject(ctx, pgtype.UUID{Bytes: subUUID, Valid: true})
	if err != nil {
		return AuthenticatedUser{}, auth.ErrUnauthorized
	}
	if userRow.Status != "active" {
		return AuthenticatedUser{}, auth.ErrUnauthorized
	}

	// ARCH-05: Check global tokens_valid_after truncated to seconds (matching JWT iat precision).
	validAfterSec := userRow.TokensValidAfter.Time.UTC().Truncate(time.Second)
	if claims.IssuedAt.Before(validAfterSec) {
		return AuthenticatedUser{}, auth.ErrUnauthorized
	}

	// ARCH-05: If session_id is present, verify it has not been explicitly revoked
	// (prevents same-second bypass after logout/suspension).
	if claims.SessionID != "" {
		sess, err := s.queries.GetUserSession(ctx, claims.SessionID)
		if err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				return AuthenticatedUser{}, auth.ErrUnauthorized
			}
			// If no session row exists (e.g. direct token issued outside BFF),
			// tokens_valid_after check above still applies.
		} else {
			if sess.RevokedAt.Valid || time.Now().UTC().After(sess.ExpiresAt.Time.UTC()) {
				return AuthenticatedUser{}, auth.ErrUnauthorized
			}
		}
	}

	roles, err := s.queries.ListActiveUserRoles(ctx, userRow.ID)
	if err != nil {
		return AuthenticatedUser{}, auth.ErrUnauthorized
	}

	return AuthenticatedUser{
		UserID:       uuid.UUID(userRow.ID.Bytes),
		AuthSubject:  subUUID,
		PrimaryEmail: userRow.PrimaryEmail,
		FullName:     userRow.FullName,
		Status:       userRow.Status,
		Roles:        roles,
		AAL:          claims.AAL,
		SessionID:    claims.SessionID,
	}, nil
}

// Login performs dual-email alias resolution (ARCH-02) and authenticates via the active Provider.
func (s *Service) Login(ctx context.Context, email, password, clientIP, userAgent, reqID string) (LoginResult, error) {
	normEmail := strings.ToLower(strings.TrimSpace(email))
	if normEmail == "" || password == "" {
		return LoginResult{}, auth.ErrInvalidCredentials
	}

	resolved, err := s.queries.ResolveLoginEmail(ctx, normEmail)
	if err != nil || !resolved.IsLoginEnabled || !resolved.VerifiedAt.Valid || resolved.UserStatus != "active" {
		// Uniform failure to prevent account enumeration.
		return LoginResult{}, auth.ErrInvalidCredentials
	}

	tokens, err := s.provider.Login(ctx, resolved.CanonicalEmail, password)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			return LoginResult{}, auth.ErrInvalidCredentials
		}
		return LoginResult{}, err
	}

	return s.completeSession(ctx, tokens, "USER_LOGIN", clientIP, userAgent, reqID)
}

// Refresh rotates session tokens and registers the new session in PostgreSQL.
func (s *Service) Refresh(ctx context.Context, refreshToken, clientIP, userAgent, reqID string) (LoginResult, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return LoginResult{}, auth.ErrUnauthorized
	}
	tokens, err := s.provider.Refresh(ctx, refreshToken)
	if err != nil {
		return LoginResult{}, err
	}
	return s.completeSession(ctx, tokens, "SESSION_REFRESHED", clientIP, userAgent, reqID)
}

func (s *Service) completeSession(ctx context.Context, tokens auth.SessionTokens, auditAction, clientIP, userAgent, reqID string) (LoginResult, error) {
	claims, err := s.verifier.Verify(tokens.AccessToken)
	if err != nil {
		return LoginResult{}, auth.ErrUnauthorized
	}

	subUUID, err := uuid.Parse(claims.Subject)
	if err != nil {
		return LoginResult{}, auth.ErrUnauthorized
	}
	userRow, err := s.queries.GetAppUserByAuthSubject(ctx, pgtype.UUID{Bytes: subUUID, Valid: true})
	if err != nil || userRow.Status != "active" {
		return LoginResult{}, auth.ErrUnauthorized
	}

	if claims.SessionID != "" {
		_ = s.queries.UpsertUserSession(ctx, db.UpsertUserSessionParams{
			SessionID: claims.SessionID,
			UserID:    userRow.ID,
			IssuedAt:  pgtype.Timestamptz{Time: claims.IssuedAt, Valid: true},
			ExpiresAt: pgtype.Timestamptz{Time: claims.ExpiresAt, Valid: true},
		})
	}
	_ = s.queries.TouchUserLogin(ctx, userRow.ID)

	roles, err := s.queries.ListActiveUserRoles(ctx, userRow.ID)
	if err != nil {
		return LoginResult{}, err
	}

	s.writeAudit(ctx, &userRow.ID, strings.Join(roles, ","), reqID, clientIP, userAgent, auditAction, "app_user", uuid.UUID(userRow.ID.Bytes).String(), nil)

	tokens.AAL = claims.AAL
	return LoginResult{
		User: AuthenticatedUser{
			UserID:       uuid.UUID(userRow.ID.Bytes),
			AuthSubject:  subUUID,
			PrimaryEmail: userRow.PrimaryEmail,
			FullName:     userRow.FullName,
			Status:       userRow.Status,
			Roles:        roles,
			AAL:          claims.AAL,
			SessionID:    claims.SessionID,
		},
		Tokens: tokens,
	}, nil
}

// Logout revokes the active session (or all sessions) in PostgreSQL and notifies the provider.
func (s *Service) Logout(ctx context.Context, actor AuthenticatedUser, accessToken string, allSessions bool, clientIP, userAgent, reqID string) error {
	_ = s.provider.Logout(ctx, accessToken)

	uid := pgtype.UUID{Bytes: actor.UserID, Valid: true}
	if allSessions {
		if err := s.queries.RevokeAllUserSessions(ctx, uid); err != nil {
			return err
		}
		if err := s.queries.BumpTokensValidAfter(ctx, uid); err != nil {
			return err
		}
		s.RevokeSubjectInMemory(actor.AuthSubject.String())
	} else if actor.SessionID != "" {
		if err := s.queries.RevokeUserSession(ctx, actor.SessionID); err != nil {
			return err
		}
		s.RevokeSessionInMemory(actor.SessionID)
	} else {
		if err := s.queries.BumpTokensValidAfter(ctx, uid); err != nil {
			return err
		}
		s.RevokeSubjectInMemory(actor.AuthSubject.String())
	}

	s.writeAudit(ctx, &uid, strings.Join(actor.Roles, ","), reqID, clientIP, userAgent, "USER_LOGOUT", "app_user", actor.UserID.String(), map[string]any{"all_sessions": allSessions})
	return nil
}

// VerifyEmail verifies an OTP/signup token, activates the user & email, and establishes a session.
func (s *Service) VerifyEmail(ctx context.Context, email, token, verifyType, clientIP, userAgent, reqID string) (LoginResult, error) {
	normEmail := strings.ToLower(strings.TrimSpace(email))
	if s.localRegistrationEmail() {
		if verifyType != "signup" {
			return LoginResult{}, auth.ErrInvalidOTP
		}
		tokens, err := s.verifyRegistrationCode(ctx, normEmail, token)
		if err != nil {
			return LoginResult{}, err
		}
		return s.completeSession(ctx, tokens, "EMAIL_VERIFIED", clientIP, userAgent, reqID)
	}
	tokens, err := s.provider.VerifyEmail(ctx, normEmail, token, verifyType)
	if err != nil {
		return LoginResult{}, err
	}

	claims, err := s.verifier.Verify(tokens.AccessToken)
	if err != nil {
		return LoginResult{}, auth.ErrUnauthorized
	}
	subUUID, err := uuid.Parse(claims.Subject)
	if err != nil {
		return LoginResult{}, auth.ErrUnauthorized
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return LoginResult{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.queries.WithTx(tx)

	userRow, err := qtx.GetAppUserByAuthSubject(ctx, pgtype.UUID{Bytes: subUUID, Valid: true})
	if err != nil {
		return LoginResult{}, auth.ErrUnauthorized
	}
	if userRow.Status == "pending_verification" {
		if _, err := qtx.UpdateAppUserStatus(ctx, db.UpdateAppUserStatusParams{
			ID:     userRow.ID,
			Status: "active",
		}); err != nil {
			return LoginResult{}, err
		}
	}
	if _, err := qtx.MarkUserEmailVerified(ctx, db.MarkUserEmailVerifiedParams{
		UserID: userRow.ID,
		Email:  normEmail,
	}); err != nil {
		return LoginResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return LoginResult{}, err
	}

	return s.completeSession(ctx, tokens, "EMAIL_VERIFIED", clientIP, userAgent, reqID)
}

func (s *Service) ResendVerification(ctx context.Context, email string) error {
	normEmail := strings.ToLower(strings.TrimSpace(email))
	if s.localRegistrationEmail() {
		return s.resendRegistrationCode(ctx, normEmail)
	}
	return s.provider.ResendVerification(ctx, normEmail)
}

func (s *Service) ForgotPassword(ctx context.Context, email string) error {
	normEmail := strings.ToLower(strings.TrimSpace(email))
	if s.localPasswordResetEnabled() {
		_ = s.requestPasswordResetOTP(ctx, normEmail)
		return nil
	}
	_ = s.provider.ForgotPassword(ctx, normEmail)
	return nil
}

// ConfirmForgotPassword validates the 6-digit password-reset OTP and updates the user's password.
func (s *Service) ConfirmForgotPassword(ctx context.Context, email, token, newPassword, clientIP, userAgent, reqID string) error {
	return s.confirmPasswordResetWithOTP(ctx, email, token, newPassword, clientIP, userAgent, reqID)
}

func (s *Service) ResetPassword(ctx context.Context, actor AuthenticatedUser, accessToken, currentPassword, newPassword, clientIP, userAgent, reqID string) error {
	if err := ValidateCandidatePassword(newPassword); err != nil {
		return err
	}
	if verifier, ok := s.provider.(auth.CurrentPasswordVerifier); ok {
		if strings.TrimSpace(currentPassword) == "" {
			return fmt.Errorf("%w: current password is required", ErrValidation)
		}
		if err := verifier.VerifyCurrentPassword(ctx, accessToken, currentPassword); err != nil {
			return err
		}
		if currentPassword == newPassword {
			return fmt.Errorf("%w: new password must be different from your current password", ErrValidation)
		}
	}
	if err := s.provider.ResetPassword(ctx, accessToken, newPassword); err != nil {
		return err
	}
	uid := pgtype.UUID{Bytes: actor.UserID, Valid: true}
	if err := s.queries.RevokeAllUserSessions(ctx, uid); err != nil {
		return err
	}
	if err := s.queries.BumpTokensValidAfter(ctx, uid); err != nil {
		return err
	}
	s.RevokeSubjectInMemory(actor.AuthSubject.String())
	s.writeAudit(ctx, &uid, strings.Join(actor.Roles, ","), reqID, clientIP, userAgent, "PASSWORD_RESET", "app_user", actor.UserID.String(), nil)
	return nil
}

func (s *Service) EnrollMFA(ctx context.Context, actor AuthenticatedUser, accessToken, friendlyName, clientIP, userAgent, reqID string) (auth.MFAEnrollment, error) {
	var enrollment auth.MFAEnrollment
	var err error
	if s.localRegistrationEmail() {
		enrollment, err = s.enrollEmailMFA(ctx, actor)
	} else {
		enrollment, err = s.provider.EnrollMFA(ctx, accessToken, friendlyName)
	}
	if err != nil {
		return auth.MFAEnrollment{}, err
	}
	uid := pgtype.UUID{Bytes: actor.UserID, Valid: true}
	s.writeAudit(ctx, &uid, strings.Join(actor.Roles, ","), reqID, clientIP, userAgent, "MFA_ENROLLED", "app_user", actor.UserID.String(), map[string]any{"factor_id": enrollment.FactorID})
	return enrollment, nil
}

func (s *Service) VerifyMFA(ctx context.Context, accessToken, factorID, code, clientIP, userAgent, reqID string) (LoginResult, error) {
	var tokens auth.SessionTokens
	var err error
	if strings.HasPrefix(factorID, "email_") {
		tokens, err = s.verifyEmailMFA(ctx, accessToken, factorID, code)
	} else {
		tokens, err = s.provider.VerifyMFA(ctx, accessToken, factorID, code)
	}
	if err != nil {
		return LoginResult{}, err
	}
	return s.completeSession(ctx, tokens, "MFA_VERIFIED", clientIP, userAgent, reqID)
}

// ProvisionIdentity creates an external auth identity and local DB records atomically
// with safe compensating deletion ONLY for newly created external identities (ARCH-03).
func (s *Service) ProvisionIdentity(ctx context.Context, req ProvisionIdentityRequest, clientIP, userAgent, reqID string) (AuthenticatedUser, error) {
	return s.provisionIdentity(ctx, req, clientIP, userAgent, reqID, false)
}

func (s *Service) provisionIdentity(ctx context.Context, req ProvisionIdentityRequest, clientIP, userAgent, reqID string, queueVerification bool) (AuthenticatedUser, error) {
	normEmail := strings.ToLower(strings.TrimSpace(req.Email))
	if normEmail == "" || len(req.Password) < 8 || len(strings.TrimSpace(req.FullName)) < 2 {
		return AuthenticatedUser{}, ErrValidation
	}
	role := req.Role
	if role == "" {
		role = "student"
	}

	// Pre-check local email uniqueness before calling external provider.
	if _, err := s.queries.ResolveLoginEmail(ctx, normEmail); err == nil {
		return AuthenticatedUser{}, ErrEmailAlreadyExists
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return AuthenticatedUser{}, err
	}

	provUser, err := s.provider.CreateUser(ctx, auth.CreateProviderUserRequest{
		Email:        normEmail,
		Password:     req.Password,
		EmailConfirm: req.EmailVerified,
		FullName:     strings.TrimSpace(req.FullName),
	})
	if err != nil {
		if errors.Is(err, auth.ErrUserAlreadyExists) {
			return AuthenticatedUser{}, ErrEmailAlreadyExists
		}
		return AuthenticatedUser{}, err
	}

	// Only compensate by deleting provUser.AuthSubject if DB commit fails
	// (we know we just created it because ErrUserAlreadyExists returned above).
	subUUID, err := uuid.Parse(provUser.AuthSubject)
	if err != nil {
		_ = s.provider.DeleteUser(context.Background(), provUser.AuthSubject)
		return AuthenticatedUser{}, fmt.Errorf("invalid provider subject: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		_ = s.provider.DeleteUser(context.Background(), provUser.AuthSubject)
		return AuthenticatedUser{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.queries.WithTx(tx)

	status := "pending_verification"
	var verifiedAt pgtype.Timestamptz
	if req.EmailVerified {
		status = "active"
		verifiedAt = pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
	}

	userRow, err := qtx.CreateAppUser(ctx, db.CreateAppUserParams{
		AuthSubject:  pgtype.UUID{Bytes: subUUID, Valid: true},
		FullName:     strings.TrimSpace(req.FullName),
		PrimaryEmail: normEmail,
		Phone:        pgtype.Text{String: strings.TrimSpace(req.Phone), Valid: strings.TrimSpace(req.Phone) != ""},
		Status:       status,
	})
	if err != nil {
		_ = s.provider.DeleteUser(context.Background(), provUser.AuthSubject)
		return AuthenticatedUser{}, err
	}

	if _, err := qtx.GrantUserRole(ctx, db.GrantUserRoleParams{
		UserID: userRow.ID,
		Role:   role,
	}); err != nil {
		_ = s.provider.DeleteUser(context.Background(), provUser.AuthSubject)
		return AuthenticatedUser{}, err
	}

	if _, err := qtx.CreateUserEmail(ctx, db.CreateUserEmailParams{
		UserID:         userRow.ID,
		Email:          normEmail,
		EmailType:      "personal",
		IsPrimaryLogin: true,
		IsLoginEnabled: req.EmailVerified,
		VerifiedAt:     verifiedAt,
	}); err != nil {
		_ = s.provider.DeleteUser(context.Background(), provUser.AuthSubject)
		return AuthenticatedUser{}, err
	}

	if req.ConsentPolicy != "" {
		if _, err := qtx.InsertConsentRecord(ctx, db.InsertConsentRecordParams{
			UserID:        userRow.ID,
			SubjectEmail:  normEmail,
			ConsentType:   "privacy_policy",
			PolicyVersion: req.ConsentPolicy,
			Granted:       true,
			Column6:       clientIP,
			UserAgent:     pgtype.Text{String: userAgent, Valid: userAgent != ""},
		}); err != nil {
			_ = s.provider.DeleteUser(context.Background(), provUser.AuthSubject)
			return AuthenticatedUser{}, err
		}
	}
	if queueVerification {
		if err := queueRegistrationCode(ctx, qtx, userRow.ID); err != nil {
			_ = s.provider.DeleteUser(context.Background(), provUser.AuthSubject)
			return AuthenticatedUser{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		_ = s.provider.DeleteUser(context.Background(), provUser.AuthSubject)
		return AuthenticatedUser{}, err
	}

	uid := userRow.ID
	s.writeAudit(ctx, &uid, role, reqID, clientIP, userAgent, "IDENTITY_PROVISIONED", "app_user", uuid.UUID(uid.Bytes).String(), map[string]any{"role": role})

	return AuthenticatedUser{
		UserID:       uuid.UUID(userRow.ID.Bytes),
		AuthSubject:  subUUID,
		PrimaryEmail: userRow.PrimaryEmail,
		FullName:     userRow.FullName,
		Status:       userRow.Status,
		Roles:        []string{role},
		AAL:          "aal1",
	}, nil
}

// GrantRole assigns a role to targetUserID (enforcing no self-escalation and revoking target sessions).
func (s *Service) GrantRole(ctx context.Context, actor AuthenticatedUser, targetUserID uuid.UUID, role, clientIP, userAgent, reqID string) error {
	if actor.UserID == targetUserID {
		return ErrSelfActionBlocked
	}
	switch role {
	case "student", "mentor", "hr", "admin":
	default:
		return ErrValidation
	}

	targetUID := pgtype.UUID{Bytes: targetUserID, Valid: true}
	if _, err := s.queries.GetAppUserByID(ctx, targetUID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}

	actorUID := pgtype.UUID{Bytes: actor.UserID, Valid: true}
	if _, err := s.queries.GrantUserRole(ctx, db.GrantUserRoleParams{
		UserID:    targetUID,
		Role:      role,
		GrantedBy: actorUID,
	}); err != nil {
		return err
	}
	_ = s.queries.RevokeAllUserSessions(ctx, targetUID)
	_ = s.queries.BumpTokensValidAfter(ctx, targetUID)
	if uRow, uerr := s.queries.GetAppUserByID(ctx, targetUID); uerr == nil && uRow.AuthSubject.Valid {
		s.RevokeSubjectInMemory(uuid.UUID(uRow.AuthSubject.Bytes).String())
	}

	s.writeAudit(ctx, &actorUID, strings.Join(actor.Roles, ","), reqID, clientIP, userAgent, "ROLE_GRANTED", "app_user", targetUserID.String(), map[string]any{"role": role})
	return nil
}

// RevokeRole revokes a role from targetUserID (preventing self-demotion and revoking target sessions).
func (s *Service) RevokeRole(ctx context.Context, actor AuthenticatedUser, targetUserID uuid.UUID, role, clientIP, userAgent, reqID string) error {
	if actor.UserID == targetUserID {
		return ErrSelfActionBlocked
	}
	targetUID := pgtype.UUID{Bytes: targetUserID, Valid: true}
	rows, err := s.queries.RevokeUserRole(ctx, db.RevokeUserRoleParams{
		UserID: targetUID,
		Role:   role,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	_ = s.queries.RevokeAllUserSessions(ctx, targetUID)
	_ = s.queries.BumpTokensValidAfter(ctx, targetUID)
	if uRow, uerr := s.queries.GetAppUserByID(ctx, targetUID); uerr == nil && uRow.AuthSubject.Valid {
		s.RevokeSubjectInMemory(uuid.UUID(uRow.AuthSubject.Bytes).String())
	}

	actorUID := pgtype.UUID{Bytes: actor.UserID, Valid: true}
	s.writeAudit(ctx, &actorUID, strings.Join(actor.Roles, ","), reqID, clientIP, userAgent, "ROLE_REVOKED", "app_user", targetUserID.String(), map[string]any{"role": role})
	return nil
}

// UpdateUserStatus suspends or reactivates a user account.
func (s *Service) UpdateUserStatus(ctx context.Context, actor AuthenticatedUser, targetUserID uuid.UUID, status, clientIP, userAgent, reqID string) error {
	if actor.UserID == targetUserID {
		return ErrSelfActionBlocked
	}
	if status != "active" && status != "suspended" {
		return ErrValidation
	}
	targetUID := pgtype.UUID{Bytes: targetUserID, Valid: true}
	if _, err := s.queries.UpdateAppUserStatus(ctx, db.UpdateAppUserStatusParams{
		ID:     targetUID,
		Status: status,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if status == "suspended" {
		_ = s.queries.RevokeAllUserSessions(ctx, targetUID)
		_ = s.queries.BumpTokensValidAfter(ctx, targetUID)
		if uRow, uerr := s.queries.GetAppUserByID(ctx, targetUID); uerr == nil && uRow.AuthSubject.Valid {
			s.RevokeSubjectInMemory(uuid.UUID(uRow.AuthSubject.Bytes).String())
		}
	}
	actorUID := pgtype.UUID{Bytes: actor.UserID, Valid: true}
	s.writeAudit(ctx, &actorUID, strings.Join(actor.Roles, ","), reqID, clientIP, userAgent, "USER_STATUS_UPDATED", "app_user", targetUserID.String(), map[string]any{"status": status})
	return nil
}

// AdminStaffUserDTO represents an administrative/staff user account visible to administrators.
type AdminStaffUserDTO struct {
	UserID      uuid.UUID  `json:"user_id"`
	FullName    string     `json:"full_name"`
	Email       string     `json:"email"`
	Status      string     `json:"status"`
	Roles       []string   `json:"roles"`
	LastLoginAt *time.Time `json:"last_login_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// ListAdminStaffUsers returns all non-deleted users holding admin, hr, or mentor roles.
func (s *Service) ListAdminStaffUsers(ctx context.Context) ([]AdminStaffUserDTO, error) {
	if s.pool == nil {
		return nil, ErrValidation
	}
	rows, err := s.pool.Query(ctx, `
		SELECT u.id, u.full_name, u.primary_email, u.status, u.last_login_at, u.created_at,
		       array_agg(DISTINCT ur.role ORDER BY ur.role)::text[] AS roles
		FROM pmrg.app_users u
		JOIN pmrg.user_roles ur ON ur.user_id = u.id AND ur.revoked_at IS NULL
		WHERE u.deleted_at IS NULL
		  AND ur.role IN ('admin', 'hr', 'mentor')
		GROUP BY u.id, u.full_name, u.primary_email, u.status, u.last_login_at, u.created_at
		ORDER BY u.created_at ASC, u.full_name ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AdminStaffUserDTO, 0)
	for rows.Next() {
		var item AdminStaffUserDTO
		var lastLogin pgtype.Timestamptz
		var createdAt pgtype.Timestamptz
		if err := rows.Scan(&item.UserID, &item.FullName, &item.Email, &item.Status, &lastLogin, &createdAt, &item.Roles); err != nil {
			return nil, err
		}
		if lastLogin.Valid {
			t := lastLogin.Time.UTC()
			item.LastLoginAt = &t
		}
		item.CreatedAt = createdAt.Time.UTC()
		out = append(out, item)
	}
	return out, rows.Err()
}

// DeleteAdminStaffUser soft-deletes a non-self admin/staff account, preventing deletion of the last active admin.
func (s *Service) DeleteAdminStaffUser(ctx context.Context, actor AuthenticatedUser, targetUserID uuid.UUID, clientIP, userAgent, reqID string) error {
	if targetUserID == uuid.Nil {
		return ErrValidation
	}
	if actor.UserID == targetUserID {
		return ErrSelfActionBlocked
	}
	if s.pool == nil {
		return ErrValidation
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var authSubject pgtype.UUID
	var primaryEmail string
	if err := tx.QueryRow(ctx, `
		SELECT auth_subject, primary_email
		FROM pmrg.app_users
		WHERE id = $1 AND deleted_at IS NULL
		FOR UPDATE
	`, targetUserID).Scan(&authSubject, &primaryEmail); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}

	roleRows, err := tx.Query(ctx, `
		SELECT role
		FROM pmrg.user_roles
		WHERE user_id = $1 AND revoked_at IS NULL
	`, targetUserID)
	if err != nil {
		return err
	}
	var roles []string
	hasStaff := false
	isAdminTarget := false
	for roleRows.Next() {
		var r string
		if scanErr := roleRows.Scan(&r); scanErr != nil {
			roleRows.Close()
			return scanErr
		}
		roles = append(roles, r)
		if r == "admin" || r == "hr" || r == "mentor" {
			hasStaff = true
		}
		if r == "admin" {
			isAdminTarget = true
		}
	}
	if err := roleRows.Err(); err != nil {
		roleRows.Close()
		return err
	}
	roleRows.Close()

	if !hasStaff {
		return ErrForbidden
	}

	if isAdminTarget {
		var otherActiveAdmins int64
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(DISTINCT u.id)
			FROM pmrg.app_users u
			JOIN pmrg.user_roles ur ON ur.user_id = u.id AND ur.revoked_at IS NULL
			WHERE u.deleted_at IS NULL
			  AND u.status = 'active'
			  AND ur.role = 'admin'
			  AND u.id <> $1
		`, targetUserID).Scan(&otherActiveAdmins); err != nil {
			return err
		}
		if otherActiveAdmins == 0 {
			return ErrConflict
		}
	}

	// Unassign from future open unbooked slots so those slots stay available.
	_, _ = tx.Exec(ctx, `
		UPDATE pmrg.interview_slots
		SET interviewer_user_id = NULL, updated_at = now()
		WHERE interviewer_user_id = $1 AND booked_count = 0 AND starts_at > now()
	`, targetUserID)

	if _, err := tx.Exec(ctx, `UPDATE pmrg.user_roles SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, targetUserID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE pmrg.user_sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, targetUserID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pmrg.user_emails WHERE user_id = $1`, targetUserID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE pmrg.app_users
		SET status = 'deleted',
			deleted_at = now(),
			tokens_valid_after = date_trunc('second', now()) + interval '1 second',
			primary_email = 'deleted+' || id::text || '@deleted.invalid',
			updated_at = now()
		WHERE id = $1
	`, targetUserID); err != nil {
		return err
	}

	if authSubject.Valid {
		if err := s.provider.DeleteUser(ctx, uuid.UUID(authSubject.Bytes).String()); err != nil {
			return err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if authSubject.Valid {
		s.RevokeSubjectInMemory(uuid.UUID(authSubject.Bytes).String())
	}

	actorUID := pgtype.UUID{Bytes: actor.UserID, Valid: true}
	s.writeAudit(ctx, &actorUID, strings.Join(actor.Roles, ","), reqID, clientIP, userAgent, "ADMIN_USER_DELETED", "app_user", targetUserID.String(), map[string]any{
		"deleted_email": primaryEmail,
		"roles":         roles,
	})
	return nil
}

// RecordConsent appends an immutable consent record for the authenticated user (ARCH-06).
func (s *Service) RecordConsent(ctx context.Context, actor AuthenticatedUser, consentType, policyVersion string, granted bool, clientIP, userAgent, reqID string) (db.InsertConsentRecordRow, error) {
	switch consentType {
	case "programme_terms", "privacy_policy", "marketing_newsletter", "cookie_analytics", "parental_consent":
	default:
		return db.InsertConsentRecordRow{}, ErrValidation
	}
	if strings.TrimSpace(policyVersion) == "" {
		return db.InsertConsentRecordRow{}, ErrValidation
	}

	uid := pgtype.UUID{Bytes: actor.UserID, Valid: true}
	row, err := s.queries.InsertConsentRecord(ctx, db.InsertConsentRecordParams{
		UserID:        uid,
		SubjectEmail:  actor.PrimaryEmail,
		ConsentType:   consentType,
		PolicyVersion: strings.TrimSpace(policyVersion),
		Granted:       granted,
		Column6:       clientIP,
		UserAgent:     pgtype.Text{String: userAgent, Valid: userAgent != ""},
	})
	if err != nil {
		return db.InsertConsentRecordRow{}, err
	}
	s.writeAudit(ctx, &uid, strings.Join(actor.Roles, ","), reqID, clientIP, userAgent, "CONSENT_RECORDED", "consent_record", uuid.UUID(row.ID.Bytes).String(), map[string]any{"consent_type": consentType, "granted": granted})
	return row, nil
}

// ListConsents returns consent history strictly for the authenticated user.
func (s *Service) ListConsents(ctx context.Context, actor AuthenticatedUser, limit, offset int32) ([]db.ListUserConsentRecordsRow, error) {
	return s.queries.ListUserConsentRecords(ctx, db.ListUserConsentRecordsParams{
		UserID: pgtype.UUID{Bytes: actor.UserID, Valid: true},
		Limit:  limit,
		Offset: offset,
	})
}

// CreatePrivacyRequest submits a DPDP privacy request for the authenticated user.
func (s *Service) CreatePrivacyRequest(ctx context.Context, actor AuthenticatedUser, reqType, details, clientIP, userAgent, reqID string) (db.InsertPrivacyRequestRow, error) {
	switch reqType {
	case "access", "correction", "erasure", "withdraw_consent", "grievance":
	default:
		return db.InsertPrivacyRequestRow{}, ErrValidation
	}
	if len(strings.TrimSpace(details)) < 5 {
		return db.InsertPrivacyRequestRow{}, ErrValidation
	}

	uid := pgtype.UUID{Bytes: actor.UserID, Valid: true}
	row, err := s.queries.InsertPrivacyRequest(ctx, db.InsertPrivacyRequestParams{
		UserID:         uid,
		RequesterEmail: actor.PrimaryEmail,
		RequestType:    reqType,
		Details:        strings.TrimSpace(details),
	})
	if err != nil {
		return db.InsertPrivacyRequestRow{}, err
	}
	s.writeAudit(ctx, &uid, strings.Join(actor.Roles, ","), reqID, clientIP, userAgent, "PRIVACY_REQUEST_CREATED", "privacy_request", uuid.UUID(row.ID.Bytes).String(), map[string]any{"request_type": reqType})
	return row, nil
}

// ListPrivacyRequests returns privacy requests strictly for the authenticated user.
func (s *Service) ListPrivacyRequests(ctx context.Context, actor AuthenticatedUser, limit, offset int32) ([]db.ListUserPrivacyRequestsRow, error) {
	return s.queries.ListUserPrivacyRequests(ctx, db.ListUserPrivacyRequestsParams{
		UserID: pgtype.UUID{Bytes: actor.UserID, Valid: true},
		Limit:  limit,
		Offset: offset,
	})
}

// WriteAudit records an append-only audit event in pmrg.audit_logs.
func (s *Service) WriteAudit(ctx context.Context, actor AuthenticatedUser, reqID, clientIP, userAgent, action, resType, resID string, meta map[string]any) {
	uid := pgtype.UUID{Bytes: actor.UserID, Valid: true}
	s.writeAudit(ctx, &uid, strings.Join(actor.Roles, ","), reqID, clientIP, userAgent, action, resType, resID, meta)
}

func (s *Service) writeAudit(ctx context.Context, actorID *pgtype.UUID, actorRole, reqID, clientIP, userAgent, action, resType, resID string, meta map[string]any) {
	if host, _, err := net.SplitHostPort(strings.TrimSpace(clientIP)); err == nil && host != "" {
		clientIP = host
	}
	var uid pgtype.UUID
	if actorID != nil {
		uid = *actorID
	}
	metaBytes := []byte(`{}`)
	if meta != nil {
		if b, err := json.Marshal(meta); err == nil {
			metaBytes = b
		}
	}
	if _, err := s.queries.InsertAuditLog(ctx, db.InsertAuditLogParams{
		ActorUserID:  uid,
		ActorRole:    pgtype.Text{String: actorRole, Valid: actorRole != ""},
		RequestID:    pgtype.Text{String: reqID, Valid: reqID != ""},
		Column4:      clientIP,
		UserAgent:    pgtype.Text{String: userAgent, Valid: userAgent != ""},
		Action:       action,
		ResourceType: resType,
		ResourceID:   resID,
		Metadata:     metaBytes,
	}); err != nil {
		s.logger.Error("audit_log_insert_failed", slog.String("action", action), slog.String("error", err.Error()))
	}
}
