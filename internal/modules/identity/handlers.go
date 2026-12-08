package identity

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/middleware"
)

// RegisterRoutes mounts all Phase 2 identity, auth, RBAC, consent, and privacy routes under /api/v1.
func RegisterRoutes(v1 chi.Router, svc *Service) {
	rl := NewAuthRateLimiter(svc.cfg.AuthRateLimitPerMin)
	csrf := RequireCSRF(svc.cfg.CORSAllowedOrigins)
	authMW := RequireAuth(svc)

	v1.Route("/auth", func(r chi.Router) {
		r.With(rl.Middleware).Post("/register", handleRegister(svc))
		r.With(rl.Middleware).Post("/login", handleLogin(svc))
		r.With(csrf).Post("/refresh", handleRefresh(svc))
		r.With(rl.Middleware).Post("/verify-email", handleVerifyEmail(svc))
		r.With(rl.Middleware).Post("/resend-verification", handleResendVerification(svc))
		r.With(rl.Middleware).Post("/forgot-password", handleForgotPassword(svc))
		r.With(rl.Middleware).Post("/forgot-password/confirm", handleConfirmForgotPassword(svc))

		r.Group(func(authed chi.Router) {
			authed.Use(authMW)
			authed.Use(csrf)
			authed.Get("/me", handleMe())
			authed.Post("/logout", handleLogout(svc))
			authed.Post("/reset-password", handleResetPassword(svc))
			authed.With(RequireRoles("mentor", "hr", "admin")).Post("/mfa/enroll", handleEnrollMFA(svc))
			authed.Post("/mfa/verify", handleVerifyMFA(svc))
		})
	})

	v1.Route("/privacy", func(r chi.Router) {
		r.Use(authMW)
		r.Use(csrf)
		r.Get("/consents", handleListConsents(svc))
		r.Post("/consents", handleRecordConsent(svc))
		r.Get("/requests", handleListPrivacyRequests(svc))
		r.Post("/requests", handleCreatePrivacyRequest(svc))
	})

	v1.Route("/admin", func(r chi.Router) {
		r.Use(authMW)
		r.Use(csrf)
		r.Use(RequireRoles("admin"))
		r.Use(RequireMFA_AAL2)
		r.Get("/users", handleListAdminUsers(svc))
		r.Post("/users", handleCreateAdminUser(svc))
		r.Delete("/users/{userId}", handleDeleteAdminUser(svc))
		r.Post("/users/{userId}/roles", handleGrantRole(svc))
		r.Delete("/users/{userId}/roles/{role}", handleRevokeRole(svc))
		r.Patch("/users/{userId}/status", handleUpdateUserStatus(svc))
	})
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func setSessionCookies(w http.ResponseWriter, svc *Service, tokens auth.SessionTokens) {
	csrfToken := generateCSRFToken()
	http.SetCookie(w, &http.Cookie{
		Name:     AccessCookieName,
		Value:    tokens.AccessToken,
		Path:     svc.cfg.CookiePath,
		Domain:   svc.cfg.CookieDomain,
		MaxAge:   int(svc.cfg.AccessTokenTTL.Seconds()),
		HttpOnly: true,
		Secure:   svc.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     RefreshCookieName,
		Value:    tokens.RefreshToken,
		Path:     svc.cfg.CookiePath,
		Domain:   svc.cfg.CookieDomain,
		MaxAge:   int(svc.cfg.RefreshTokenTTL.Seconds()),
		HttpOnly: true,
		Secure:   svc.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    csrfToken,
		Path:     "/",
		Domain:   svc.cfg.CookieDomain,
		MaxAge:   int(svc.cfg.RefreshTokenTTL.Seconds()),
		HttpOnly: false,
		Secure:   svc.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookies(w http.ResponseWriter, svc *Service) {
	for _, spec := range []struct {
		name     string
		path     string
		httpOnly bool
	}{
		{AccessCookieName, svc.cfg.CookiePath, true},
		{RefreshCookieName, svc.cfg.CookiePath, true},
		{CSRFCookieName, "/", false},
	} {
		http.SetCookie(w, &http.Cookie{
			Name:     spec.name,
			Value:    "",
			Path:     spec.path,
			Domain:   svc.cfg.CookieDomain,
			MaxAge:   -1,
			Expires:  time.Unix(0, 0),
			HttpOnly: spec.httpOnly,
			Secure:   svc.cfg.CookieSecure,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

func generateCSRFToken() string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func handleLogin(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid request payload", nil)
			return
		}
		res, err := svc.Login(r.Context(), req.Email, req.Password, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			if errors.Is(err, auth.ErrInvalidCredentials) || errors.Is(err, auth.ErrUnauthorized) {
				httpserver.WriteError(w, r, http.StatusUnauthorized, "INVALID_CREDENTIALS", "Invalid email or password", nil)
				return
			}
			httpserver.WriteError(w, r, http.StatusServiceUnavailable, "AUTH_PROVIDER_UNAVAILABLE", "Authentication service unavailable", nil)
			return
		}
		setSessionCookies(w, svc, res.Tokens)
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"user": map[string]any{
				"id":            res.User.UserID,
				"primary_email": res.User.PrimaryEmail,
				"full_name":     res.User.FullName,
				"status":        res.User.Status,
			},
			"roles":        res.User.Roles,
			"aal":          res.User.AAL,
			"mfa_required": (res.User.HasRole("admin") || res.User.HasRole("hr") || res.User.HasRole("mentor")) && res.User.AAL != "aal2",
		})
	}
}

func handleRefresh(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(RefreshCookieName)
		if err != nil || c.Value == "" {
			httpserver.WriteError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing refresh cookie", nil)
			return
		}
		res, err := svc.Refresh(r.Context(), c.Value, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Invalid or expired refresh session", nil)
			return
		}
		setSessionCookies(w, svc, res.Tokens)
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"aal":        res.User.AAL,
			"expires_in": res.Tokens.ExpiresIn,
		})
	}
}

func handleLogout(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		var req struct {
			AllSessions bool `json:"all_sessions"`
		}
		if r.ContentLength > 0 {
			_ = decodeJSON(r, &req)
		}
		if err := svc.Logout(r.Context(), actor, GetAccessToken(r.Context()), req.AllSessions, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context())); err != nil {
			httpserver.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to complete logout", nil)
			return
		}
		clearSessionCookies(w, svc)
		httpserver.WriteJSON(w, http.StatusOK, map[string]bool{"logged_out": true})
	}
}

func handleMe() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"user": map[string]any{
				"id":            actor.UserID,
				"primary_email": actor.PrimaryEmail,
				"full_name":     actor.FullName,
				"status":        actor.Status,
			},
			"roles":        actor.Roles,
			"aal":          actor.AAL,
			"mfa_enrolled": actor.AAL == "aal2",
		})
	}
}

func handleVerifyEmail(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Email string `json:"email"`
			Token string `json:"token"`
			Type  string `json:"type"`
		}
		if err := decodeJSON(r, &req); err != nil || req.Email == "" || req.Token == "" {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid verification payload", nil)
			return
		}
		if req.Type == "" {
			req.Type = "signup"
		}
		res, err := svc.VerifyEmail(r.Context(), req.Email, req.Token, req.Type, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_OTP", "Invalid or expired verification token", nil)
			return
		}
		setSessionCookies(w, svc, res.Tokens)
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"verified": true,
			"user": map[string]any{
				"id":            res.User.UserID,
				"primary_email": res.User.PrimaryEmail,
				"full_name":     res.User.FullName,
				"status":        res.User.Status,
			},
		})
	}
}

func handleResendVerification(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Email string `json:"email"`
		}
		if err := decodeJSON(r, &req); err != nil || req.Email == "" {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Email is required", nil)
			return
		}
		if err := svc.ResendVerification(r.Context(), req.Email); err != nil {
			svc.logger.Warn("registration_verification_resend_incomplete")
		}
		httpserver.WriteJSON(w, http.StatusAccepted, map[string]string{
			"message": "If an unverified account exists for that email, verification instructions will be sent.",
		})
	}
}

func handleForgotPassword(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Email string `json:"email"`
		}
		if err := decodeJSON(r, &req); err != nil || req.Email == "" {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Email is required", nil)
			return
		}
		_ = svc.ForgotPassword(r.Context(), req.Email)
		httpserver.WriteJSON(w, http.StatusAccepted, map[string]string{
			"message": "If an account exists for that email, password recovery instructions have been sent.",
		})
	}
}

func handleConfirmForgotPassword(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Email       string `json:"email"`
			Token       string `json:"token"`
			NewPassword string `json:"new_password"`
		}
		if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Email) == "" || strings.TrimSpace(req.Token) == "" || req.NewPassword == "" {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Email, verification code, and new password are required", nil)
			return
		}
		if err := svc.ConfirmForgotPassword(r.Context(), req.Email, req.Token, req.NewPassword, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context())); err != nil {
			switch {
			case errors.Is(err, ErrValidation):
				msg := strings.TrimPrefix(err.Error(), ErrValidation.Error()+": ")
				httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", msg, nil)
			case errors.Is(err, auth.ErrInvalidOTP):
				httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_OTP", "Invalid or expired password reset code", nil)
			case errors.Is(err, auth.ErrProviderUnavailable):
				httpserver.WriteError(w, r, http.StatusServiceUnavailable, "AUTH_PROVIDER_UNAVAILABLE", "Password recovery service unavailable", nil)
			default:
				httpserver.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Unable to reset password", nil)
			}
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]bool{"reset": true})
	}
}

func handleResetPassword(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		var req struct {
			CurrentPassword string `json:"current_password"`
			NewPassword     string `json:"new_password"`
		}
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid request payload", nil)
			return
		}
		if err := svc.ResetPassword(r.Context(), actor, GetAccessToken(r.Context()), req.CurrentPassword, req.NewPassword, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context())); err != nil {
			switch {
			case errors.Is(err, ErrValidation):
				msg := strings.TrimPrefix(err.Error(), ErrValidation.Error()+": ")
				httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", msg, nil)
			case errors.Is(err, auth.ErrInvalidCredentials):
				httpserver.WriteError(w, r, http.StatusUnauthorized, "INVALID_CREDENTIALS", "Current password is incorrect", nil)
			default:
				httpserver.WriteError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Failed to update password", nil)
			}
			return
		}
		clearSessionCookies(w, svc)
		httpserver.WriteJSON(w, http.StatusOK, map[string]bool{"reset": true})
	}
}

func handleEnrollMFA(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		var req struct {
			FriendlyName string `json:"friendly_name"`
		}
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid request payload", nil)
			return
		}
		enrollment, err := svc.EnrollMFA(r.Context(), actor, GetAccessToken(r.Context()), req.FriendlyName, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadGateway, "AUTH_PROVIDER_UNAVAILABLE", "Failed to enroll MFA", nil)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"factor_id": enrollment.FactorID,
			"qr_code":   enrollment.QRCode,
			"secret":    enrollment.Secret,
			"uri":       enrollment.URI,
		})
	}
}

func handleVerifyMFA(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			FactorID string `json:"factor_id"`
			Code     string `json:"code"`
		}
		if err := decodeJSON(r, &req); err != nil || req.FactorID == "" || req.Code == "" {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "factor_id and code are required", nil)
			return
		}
		res, err := svc.VerifyMFA(r.Context(), GetAccessToken(r.Context()), req.FactorID, req.Code, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusUnauthorized, "INVALID_MFA_CODE", "Invalid MFA verification code", nil)
			return
		}
		setSessionCookies(w, svc, res.Tokens)
		httpserver.WriteJSON(w, http.StatusOK, map[string]string{"aal": res.User.AAL})
	}
}

func handleGrantRole(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		targetID, err := uuid.Parse(chi.URLParam(r, "userId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid userId", nil)
			return
		}
		var req struct {
			Role string `json:"role"`
		}
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid request payload", nil)
			return
		}
		if err := svc.GrantRole(r.Context(), actor, targetID, req.Role, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context())); err != nil {
			writeServiceErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"user_id": targetID, "role": req.Role, "granted": true})
	}
}

func handleRevokeRole(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		targetID, err := uuid.Parse(chi.URLParam(r, "userId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid userId", nil)
			return
		}
		role := chi.URLParam(r, "role")
		if err := svc.RevokeRole(r.Context(), actor, targetID, role, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context())); err != nil {
			writeServiceErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"user_id": targetID, "role": role, "revoked": true})
	}
}

func handleUpdateUserStatus(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		targetID, err := uuid.Parse(chi.URLParam(r, "userId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid userId", nil)
			return
		}
		var req struct {
			Status string `json:"status"`
		}
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid request payload", nil)
			return
		}
		if err := svc.UpdateUserStatus(r.Context(), actor, targetID, req.Status, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context())); err != nil {
			writeServiceErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"user_id": targetID, "status": req.Status})
	}
}

func handleRecordConsent(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		var req struct {
			ConsentType   string `json:"consent_type"`
			PolicyVersion string `json:"policy_version"`
			Granted       bool   `json:"granted"`
		}
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid request payload", nil)
			return
		}
		row, err := svc.RecordConsent(r.Context(), actor, req.ConsentType, req.PolicyVersion, req.Granted, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeServiceErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, row)
	}
}

func handleListConsents(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		items, err := svc.ListConsents(ctxWithDefault(r), actor, 50, 0)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to list consents", nil)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}

func handleCreatePrivacyRequest(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		var req struct {
			RequestType string `json:"request_type"`
			Details     string `json:"details"`
		}
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid request payload", nil)
			return
		}
		row, err := svc.CreatePrivacyRequest(r.Context(), actor, req.RequestType, req.Details, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context()))
		if err != nil {
			writeServiceErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, row)
	}
}

func handleListPrivacyRequests(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		items, err := svc.ListPrivacyRequests(ctxWithDefault(r), actor, 50, 0)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to list privacy requests", nil)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}

func ctxWithDefault(r *http.Request) (ctx interface {
	Done() <-chan struct{}
	Value(any) any
	Deadline() (time.Time, bool)
	Err() error
}) {
	return r.Context()
}

type createAdminUserRequest struct {
	FullName string `json:"full_name"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

func handleListAdminUsers(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		users, err := svc.ListAdminStaffUsers(r.Context())
		if err != nil {
			writeServiceErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"users": users})
	}
}

func handleDeleteAdminUser(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		targetID, err := uuid.Parse(chi.URLParam(r, "userId"))
		if err != nil {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Invalid userId", nil)
			return
		}
		if err := svc.DeleteAdminStaffUser(r.Context(), actor, targetID, middleware.GetClientIP(r.Context()), r.UserAgent(), middleware.GetRequestID(r.Context())); err != nil {
			if errors.Is(err, ErrConflict) {
				httpserver.WriteError(w, r, http.StatusConflict, "LAST_ADMIN_PROTECTED", "Cannot delete the last active administrator account", nil)
				return
			}
			writeServiceErr(w, r, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "user_id": targetID})
	}
}

func handleCreateAdminUser(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := GetAuthenticatedUser(r.Context())
		var req createAdminUserRequest
		if err := decodeJSON(r, &req); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error(), nil)
			return
		}
		role := strings.ToLower(strings.TrimSpace(req.Role))
		if role == "" {
			role = "admin"
		}
		if role != "admin" && role != "hr" && role != "mentor" {
			httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "role must be admin, hr, or mentor", nil)
			return
		}
		reqID := middleware.GetRequestID(r.Context())
		clientIP := middleware.GetClientIP(r.Context())
		created, err := svc.ProvisionIdentity(ctxWithDefault(r), ProvisionIdentityRequest{
			FullName:      req.FullName,
			Email:         req.Email,
			Password:      req.Password,
			Role:          role,
			EmailVerified: true,
		}, clientIP, r.UserAgent(), reqID)
		if err != nil {
			writeServiceErr(w, r, err)
			return
		}
		svc.WriteAudit(ctxWithDefault(r), actor, reqID, clientIP, r.UserAgent(),
			"ADMIN_USER_CREATED", "app_user", created.UserID.String(), map[string]any{"role": role})
		httpserver.WriteJSON(w, http.StatusCreated, map[string]any{
			"user_id":   created.UserID,
			"email":     created.PrimaryEmail,
			"full_name": created.FullName,
			"roles":     created.Roles,
			"status":    created.Status,
		})
	}
}

func writeServiceErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrValidation):
		httpserver.WriteError(w, r, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Validation failed", nil)
	case errors.Is(err, ErrNotFound):
		httpserver.WriteError(w, r, http.StatusNotFound, "NOT_FOUND", "Resource not found", nil)
	case errors.Is(err, ErrSelfActionBlocked), errors.Is(err, ErrForbidden):
		httpserver.WriteError(w, r, http.StatusForbidden, "FORBIDDEN", err.Error(), nil)
	case errors.Is(err, ErrConflict), errors.Is(err, ErrEmailAlreadyExists):
		httpserver.WriteError(w, r, http.StatusConflict, "CONFLICT", err.Error(), nil)
	default:
		httpserver.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error", nil)
	}
}
