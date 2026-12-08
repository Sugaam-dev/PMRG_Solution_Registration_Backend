package identity

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/middleware"
)

var (
	ErrUnderageCandidate = errors.New("candidate must be at least 18 years old")
	ErrInvalidBirthDate  = errors.New("invalid or future date_of_birth")
	e164PhonePattern     = regexp.MustCompile(`^\+[1-9]\d{6,14}$`)
	indiaPhonePattern    = regexp.MustCompile(`^\+91[6-9]\d{9}$`)
)

// ValidateCandidateFullName checks that fullName contains only letters and spaces (2..150 chars, no digits or special characters).
func ValidateCandidateFullName(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 2 || len(trimmed) > 150 {
		return fmt.Errorf("%w: full name must be between 2 and 150 characters", ErrValidation)
	}
	letterCount := 0
	for _, r := range trimmed {
		if unicode.IsLetter(r) {
			letterCount++
			continue
		}
		if r == ' ' {
			continue
		}
		return fmt.Errorf("%w: full name must contain only letters and spaces (no numbers or special characters)", ErrValidation)
	}
	if letterCount < 2 {
		return fmt.Errorf("%w: full name must contain at least 2 letters", ErrValidation)
	}
	return nil
}

// ValidateCandidateEmail checks standard email formatting and length constraints.
func ValidateCandidateEmail(raw string) error {
	normEmail := strings.ToLower(strings.TrimSpace(raw))
	if normEmail == "" || len(normEmail) > 254 || strings.ContainsAny(normEmail, "<> \t\r\n\x00") {
		return fmt.Errorf("%w: valid email address is required", ErrValidation)
	}
	address, err := mail.ParseAddress(normEmail)
	if err != nil || address.Address != normEmail {
		return fmt.Errorf("%w: valid email address is required", ErrValidation)
	}
	parts := strings.Split(normEmail, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return fmt.Errorf("%w: valid email address is required", ErrValidation)
	}
	local, domain := parts[0], parts[1]
	if strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return fmt.Errorf("%w: valid email address is required", ErrValidation)
	}
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return fmt.Errorf("%w: valid email domain is required", ErrValidation)
	}
	labels := strings.Split(domain, ".")
	tld := labels[len(labels)-1]
	if len(tld) < 2 {
		return fmt.Errorf("%w: valid email domain is required", ErrValidation)
	}
	return nil
}

// ValidateCandidatePhone checks E.164 formatting and country-specific digit counts.
func ValidateCandidatePhone(raw string) error {
	phone := strings.TrimSpace(raw)
	if !e164PhonePattern.MatchString(phone) {
		return fmt.Errorf("%w: valid phone number with country code is required", ErrValidation)
	}
	if strings.HasPrefix(phone, "+91") && !indiaPhonePattern.MatchString(phone) {
		return fmt.Errorf("%w: Indian (+91) phone numbers must be 10 digits starting with 6-9", ErrValidation)
	}
	return nil
}

// ValidateCandidatePassword enforces standardized password complexity (8..72 chars, upper, lower, digit, special, no spaces).
func ValidateCandidatePassword(pw string) error {
	if len(pw) < 8 || len(pw) > 72 {
		return fmt.Errorf("%w: password must be between 8 and 72 characters", ErrValidation)
	}
	var hasUpper, hasLower, hasDigit, hasSpecial bool
	for _, r := range pw {
		switch {
		case unicode.IsSpace(r):
			return fmt.Errorf("%w: password must not contain spaces", ErrValidation)
		case unicode.IsUpper(r):
			hasUpper = true
		case unicode.IsLower(r):
			hasLower = true
		case unicode.IsDigit(r):
			hasDigit = true
		default:
			hasSpecial = true
		}
	}
	if !hasUpper || !hasLower || !hasDigit || !hasSpecial {
		return fmt.Errorf("%w: password must include uppercase, lowercase, number, and special character", ErrValidation)
	}
	return nil
}

// CalculateAgeYears computes exact calendar age in completed years as of refDate.
func CalculateAgeYears(dob, refDate time.Time) int {
	years := refDate.Year() - dob.Year()
	if refDate.Month() < dob.Month() || (refDate.Month() == dob.Month() && refDate.Day() < dob.Day()) {
		years--
	}
	return years
}

// ParseAndValidateAdultDOB parses a YYYY-MM-DD birth date and enforces BIZ-01 (18+ years old).
// Note: Reference-date timezone policy remains open in BIZ-01; UTC calendar date is used here.
func ParseAndValidateAdultDOB(raw string, refDate time.Time) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, ErrInvalidBirthDate
	}
	dob, err := time.Parse("2006-01-02", trimmed)
	if err != nil {
		return time.Time{}, ErrInvalidBirthDate
	}
	refDay := time.Date(refDate.Year(), refDate.Month(), refDate.Day(), 0, 0, 0, 0, time.UTC)
	dobDay := time.Date(dob.Year(), dob.Month(), dob.Day(), 0, 0, 0, 0, time.UTC)
	if dobDay.After(refDay) {
		return time.Time{}, ErrInvalidBirthDate
	}
	if CalculateAgeYears(dobDay, refDay) < 18 {
		return time.Time{}, ErrUnderageCandidate
	}
	return dobDay, nil
}

// RegisterCandidateRequest models public candidate registration (student role only).
type RegisterCandidateRequest struct {
	FullName        string `json:"full_name"`
	Email           string `json:"email"`
	Phone           string `json:"phone"`
	Password        string `json:"password"`
	DateOfBirth     string `json:"date_of_birth"`
	AcceptedTerms   bool   `json:"accepted_terms"`
	AcceptedPrivacy bool   `json:"accepted_privacy"`
}

// RegisterCandidateResult returns non-sensitive registration confirmation.
type RegisterCandidateResult struct {
	UserID               uuid.UUID `json:"user_id"`
	Email                string    `json:"email"`
	Role                 string    `json:"role"`
	VerificationRequired bool      `json:"verification_required"`
	OTPSent              bool      `json:"otp_sent"`
}

// isEligiblePendingStudentReregistration ensures only unverified, non-deleted, student-only
// accounts with an unverified email can be refreshed when re-submitting registration.
func isEligiblePendingStudentReregistration(status string, deletedAtValid, hasVerifiedEmail, authSubjectValid bool, roles []string) bool {
	if deletedAtValid || hasVerifiedEmail || !authSubjectValid || status != "pending_verification" {
		return false
	}
	return len(roles) == 1 && roles[0] == "student"
}

func (s *Service) tryReregisterPendingCandidate(
	ctx context.Context,
	normEmail string,
	req RegisterCandidateRequest,
	dob time.Time,
	clientIP, userAgent, reqID string,
) (*RegisterCandidateResult, error) {
	if s.pool == nil {
		return nil, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	qtx := s.queries.WithTx(tx)

	var (
		userID           pgtype.UUID
		authSubject      pgtype.UUID
		primaryEmail     string
		status           string
		deletedAt        pgtype.Timestamptz
		roles            []string
		hasVerifiedEmail bool
	)
	err = tx.QueryRow(ctx, `
		SELECT u.id,
		       u.auth_subject,
		       u.primary_email,
		       u.status,
		       u.deleted_at,
		       COALESCE(ARRAY(
		           SELECT ur.role
		           FROM pmrg.user_roles ur
		           WHERE ur.user_id = u.id AND ur.revoked_at IS NULL
		       ), '{}') AS roles,
		       EXISTS (
		           SELECT 1
		           FROM pmrg.user_emails ue
		           WHERE ue.user_id = u.id AND ue.verified_at IS NOT NULL
		       ) AS has_verified_email
		FROM pmrg.app_users u
		WHERE u.primary_email = $1
		   OR EXISTS (
		       SELECT 1 FROM pmrg.user_emails ue
		       WHERE ue.user_id = u.id AND ue.email = $1
		   )
		LIMIT 1
		FOR UPDATE OF u
	`, normEmail).Scan(&userID, &authSubject, &primaryEmail, &status, &deletedAt, &roles, &hasVerifiedEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if !isEligiblePendingStudentReregistration(status, deletedAt.Valid, hasVerifiedEmail, authSubject.Valid, roles) {
		return nil, ErrEmailAlreadyExists
	}
	txUpdater, hasTxUpdater := s.provider.(auth.TxPendingPasswordUpdater)
	updater, hasUpdater := s.provider.(auth.PendingPasswordUpdater)
	if !hasTxUpdater && !hasUpdater {
		return nil, ErrEmailAlreadyExists
	}

	if _, err := tx.Exec(ctx, `
		UPDATE pmrg.app_users
		SET full_name = $2,
		    phone = $3,
		    date_of_birth = $4,
		    updated_at = now()
		WHERE id = $1 AND status = 'pending_verification' AND deleted_at IS NULL
	`, userID, strings.TrimSpace(req.FullName), pgtype.Text{String: strings.TrimSpace(req.Phone), Valid: strings.TrimSpace(req.Phone) != ""}, pgtype.Date{Time: dob, Valid: true}); err != nil {
		return nil, err
	}

	otpSent := false
	if s.localRegistrationEmail() {
		challenge, cErr := qtx.GetRegistrationVerification(ctx, userID)
		shouldQueue := errors.Is(cErr, pgx.ErrNoRows)
		if cErr == nil {
			shouldQueue = !challenge.Cooldown || challenge.Expired || challenge.ConsumedAt.Valid || challenge.FailedAttempts >= 5
		} else if !errors.Is(cErr, pgx.ErrNoRows) {
			return nil, cErr
		}
		if shouldQueue {
			if err := replaceRegistrationCode(ctx, tx, qtx, userID, challenge.EventID); err != nil {
				return nil, err
			}
			otpSent = true
		}
	}

	var pwErr error
	if hasTxUpdater {
		pwErr = txUpdater.UpdatePendingPasswordTx(ctx, tx, uuid.UUID(authSubject.Bytes).String(), req.Password)
	} else {
		pwErr = updater.UpdatePendingPassword(ctx, uuid.UUID(authSubject.Bytes).String(), req.Password)
	}
	if pwErr != nil {
		if errors.Is(pwErr, auth.ErrUserAlreadyExists) {
			return nil, ErrEmailAlreadyExists
		}
		return nil, pwErr
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	uid := userID
	s.writeAudit(ctx, &uid, "student", reqID, clientIP, userAgent, "PENDING_REGISTRATION_REFRESHED", "app_user", uuid.UUID(userID.Bytes).String(), nil)
	return &RegisterCandidateResult{
		UserID:               uuid.UUID(userID.Bytes),
		Email:                primaryEmail,
		Role:                 "student",
		VerificationRequired: true,
		OTPSent:              otpSent,
	}, nil
}

// RegisterCandidate provisions a new unverified student identity and records required consents.
// If the email belongs to an unverified pending student, it refreshes their pending details
// and re-issues an OTP challenge so they can complete verification without hitting a conflict.
func (s *Service) RegisterCandidate(ctx context.Context, req RegisterCandidateRequest, clientIP, userAgent, reqID string) (RegisterCandidateResult, error) {
	if host, _, err := net.SplitHostPort(strings.TrimSpace(clientIP)); err == nil && host != "" {
		clientIP = host
	}
	normEmail := strings.ToLower(strings.TrimSpace(req.Email))
	if err := ValidateCandidateEmail(normEmail); err != nil {
		return RegisterCandidateResult{}, err
	}
	if err := ValidateCandidateFullName(req.FullName); err != nil {
		return RegisterCandidateResult{}, err
	}
	phone := strings.TrimSpace(req.Phone)
	if err := ValidateCandidatePhone(phone); err != nil {
		return RegisterCandidateResult{}, err
	}
	if err := ValidateCandidatePassword(req.Password); err != nil {
		return RegisterCandidateResult{}, err
	}
	if !req.AcceptedTerms || !req.AcceptedPrivacy {
		return RegisterCandidateResult{}, fmt.Errorf("%w: programme terms and privacy policy acceptance are required", ErrValidation)
	}
	dob, err := ParseAndValidateAdultDOB(req.DateOfBirth, time.Now().UTC())
	if err != nil {
		return RegisterCandidateResult{}, err
	}

	if refreshed, err := s.tryReregisterPendingCandidate(ctx, normEmail, req, dob, clientIP, userAgent, reqID); err != nil {
		return RegisterCandidateResult{}, err
	} else if refreshed != nil {
		return *refreshed, nil
	}

	user, err := s.provisionIdentity(ctx, ProvisionIdentityRequest{
		FullName:      strings.TrimSpace(req.FullName),
		Email:         normEmail,
		Password:      req.Password,
		Phone:         strings.TrimSpace(req.Phone),
		Role:          "student",
		EmailVerified: false,
		ConsentPolicy: "v1.0",
	}, clientIP, userAgent, reqID, s.localRegistrationEmail())
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return RegisterCandidateResult{}, ErrEmailAlreadyExists
		}
		return RegisterCandidateResult{}, err
	}

	uid := pgtype.UUID{Bytes: user.UserID, Valid: true}
	_, _ = s.pool.Exec(ctx, `UPDATE pmrg.app_users SET date_of_birth = $2 WHERE id = $1`, user.UserID, pgtype.Date{Time: dob, Valid: true})
	_, _ = s.queries.InsertConsentRecord(ctx, db.InsertConsentRecordParams{
		UserID:        uid,
		SubjectEmail:  normEmail,
		ConsentType:   "programme_terms",
		PolicyVersion: "v1.0",
		Granted:       true,
		Column6:       clientIP,
		UserAgent:     pgtype.Text{String: userAgent, Valid: userAgent != ""},
	})

	return RegisterCandidateResult{
		UserID:               user.UserID,
		Email:                user.PrimaryEmail,
		Role:                 "student",
		VerificationRequired: true,
		OTPSent:              true,
	}, nil
}

func handleRegister(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req RegisterCandidateRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "Invalid registration payload", nil)
			return
		}
		res, err := svc.RegisterCandidate(r.Context(), req, r.RemoteAddr, r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			switch {
			case errors.Is(err, ErrUnderageCandidate):
				httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "AGE_ELIGIBILITY_FAILED", "Candidates must be at least 18 years old", nil)
			case errors.Is(err, ErrInvalidBirthDate):
				httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_BIRTH_DATE", "A valid non-future date_of_birth (YYYY-MM-DD) is required", nil)
			case errors.Is(err, ErrValidation):
				msg := strings.TrimPrefix(err.Error(), ErrValidation.Error()+": ")
				if msg == ErrValidation.Error() {
					msg = "Valid full_name, email, phone, password, accepted_terms, and accepted_privacy are required"
				}
				httpserver.WriteError(w, r, http.StatusBadRequest, "VALIDATION_ERROR", msg, nil)
			case errors.Is(err, ErrEmailAlreadyExists):
				httpserver.WriteError(w, r, http.StatusConflict, "EMAIL_ALREADY_EXISTS", "An account with this email already exists", nil)
			case errors.Is(err, auth.ErrProviderUnavailable):
				httpserver.WriteError(w, r, http.StatusServiceUnavailable, "AUTH_PROVIDER_UNAVAILABLE", "Authentication service unavailable", nil)
			default:
				httpserver.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Registration failed", nil)
			}
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, res)
	}
}
