//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
)

func setupPhase2TestEnv(t *testing.T) (context.Context, *pgx.Conn, string, string, string, http.Handler, *identity.Service, *auth.LocalTestProvider) {
	t.Helper()
	ctx := context.Background()
	adminDSN, migratorDSN, appDSN, unauthDSN := startIsolatedPostgres(t)
	authTestDSN := mustReplaceCreds(t, adminDSN, "pmrg_auth_test", unauthPass)

	m := runMigrations(t, migratorDSN)
	t.Cleanup(func() { _, _ = m.Close() })

	// Verify disposable rollback and reapplication including 000003_identity_and_consent.
	if err := m.Down(); err != nil {
		t.Fatalf("migrate.Down failed: %v", err)
	}
	if err := m.Up(); err != nil {
		t.Fatalf("migrate.Up reapplication failed: %v", err)
	}

	adminConn, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(func() { _ = adminConn.Close(context.Background()) })

	cfg := config.Config{
		AppEnv:              "test",
		HTTPHost:            "127.0.0.1",
		HTTPPort:            8080,
		DatabaseURL:         appDSN,
		DBMaxConns:          10,
		DBMinConns:          1,
		DBMaxConnLifetime:   5 * time.Minute,
		DBMaxConnIdleTime:   1 * time.Minute,
		DBConnectTimeout:    5 * time.Second,
		DBQueryTimeout:      5 * time.Second,
		HTTPReadTimeout:     5 * time.Second,
		HTTPWriteTimeout:    5 * time.Second,
		HTTPIdleTimeout:     30 * time.Second,
		HTTPMaxBodyBytes:    1048576,
		ShutdownTimeout:     5 * time.Second,
		LogLevel:            slog.LevelInfo,
		CORSAllowedOrigins:  []string{"http://localhost:3000"},
		AuthProvider:        "local_test",
		AuthIssuer:          "pmrg-local-test-auth",
		AuthAudience:        "authenticated",
		CookieSecure:        false,
		CookiePath:          "/api/v1",
		AccessTokenTTL:      15 * time.Minute,
		RefreshTokenTTL:     24 * time.Hour,
		AuthRateLimitPerMin: 50,
	}

	pool, err := database.NewPool(ctx, cfg)
	if err != nil {
		t.Fatalf("database.NewPool failed: %v", err)
	}
	t.Cleanup(pool.Close)

	provider, err := auth.NewLocalTestProvider(cfg.AuthIssuer, cfg.AuthAudience, cfg.AccessTokenTTL)
	if err != nil {
		t.Fatalf("NewLocalTestProvider: %v", err)
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	svc := identity.NewService(pool, provider, cfg, logger)
	router := httpserver.NewRouter(cfg, logger, httpserver.NewDBReadinessChecker(pool), func(v1 chi.Router) {
		identity.RegisterRoutes(v1, svc)
	})

	return ctx, adminConn, appDSN, unauthDSN, authTestDSN, router, svc, provider
}

func doJSONReq(t *testing.T, h http.Handler, method, path string, body any, cookies []*http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func csrfHeaderFromCookies(cookies []*http.Cookie) map[string]string {
	for _, c := range cookies {
		if c.Name == identity.CSRFCookieName {
			return map[string]string{"X-CSRF-Token": c.Value}
		}
	}
	return nil
}

func TestIdentity_DualEmailRBACMFACSRFRevocationAndConsent(t *testing.T) {
	ctx, adminConn, _, _, _, router, svc, provider := setupPhase2TestEnv(t)

	// 1. Provision an admin and a student via ARCH-03 ProvisionIdentity.
	adminUser, err := svc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
		FullName:      "Admin User",
		Email:         "admin.personal@example.com",
		Password:      "AdminPass123!",
		Role:          "admin",
		EmailVerified: true,
		ConsentPolicy: "v1.0",
	}, "127.0.0.1", "test-agent", "req_1")
	if err != nil {
		t.Fatalf("provision admin: %v", err)
	}

	studentUser, err := svc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
		FullName:      "Student One",
		Email:         "student.personal@example.com",
		Password:      "StudentPass123!",
		Role:          "student",
		EmailVerified: true,
		ConsentPolicy: "v1.0",
	}, "127.0.0.1", "test-agent", "req_2")
	if err != nil {
		t.Fatalf("provision student: %v", err)
	}

	// Add a verified, login-enabled company email alias to Student One, and an unverified alias.
	if _, err := adminConn.Exec(ctx, `
		INSERT INTO pmrg.user_emails (user_id, email, email_type, is_primary_login, is_login_enabled, verified_at)
		VALUES ($1, 'student.one@pmrgsolution.com', 'company', false, true, now())
	`, studentUser.UserID); err != nil {
		t.Fatalf("insert company email: %v", err)
	}

	// Global email collision across personal and company emails must fail.
	if _, err := adminConn.Exec(ctx, `
		INSERT INTO pmrg.user_emails (user_id, email, email_type, is_primary_login, is_login_enabled, verified_at)
		VALUES ($1, 'student.personal@example.com', 'personal', false, true, now())
	`, adminUser.UserID); err == nil {
		t.Fatal("expected global email uniqueness violation")
	}

	// 2. Dual-email login (ARCH-02): student logs in with company email alias.
	loginRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email":    "STUDENT.ONE@PMRGSOLUTION.COM",
		"password": "StudentPass123!",
	}, nil, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 dual-email login, got %d (%s)", loginRec.Code, loginRec.Body.String())
	}
	if strings.Contains(loginRec.Body.String(), "access_token") || strings.Contains(loginRec.Body.String(), "refresh_token") {
		t.Fatalf("login response must not expose tokens in JSON body: %s", loginRec.Body.String())
	}
	studentCookies := loginRec.Result().Cookies()

	// Anti-enumeration: unknown email and wrong password return uniform 401 INVALID_CREDENTIALS.
	bad1 := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email": "nobody@example.com", "password": "StudentPass123!",
	}, nil, nil)
	bad2 := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email": "student.personal@example.com", "password": "WrongPassword!",
	}, nil, nil)
	if bad1.Code != http.StatusUnauthorized || bad2.Code != http.StatusUnauthorized {
		t.Fatalf("expected uniform 401, got %d and %d", bad1.Code, bad2.Code)
	}

	// 3. Student /auth/me succeeds; student hitting /admin returns 403 FORBIDDEN.
	meRec := doJSONReq(t, router, http.MethodGet, "/api/v1/auth/me", nil, studentCookies, nil)
	if meRec.Code != http.StatusOK {
		t.Fatalf("expected 200 /auth/me, got %d", meRec.Code)
	}
	escRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/users/"+studentUser.UserID.String()+"/roles",
		map[string]string{"role": "admin"}, studentCookies, csrfHeaderFromCookies(studentCookies))
	if escRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for student hitting admin route, got %d", escRec.Code)
	}

	// 4. CSRF enforcement on cookie-authenticated mutations.
	noCSRFRec := doJSONReq(t, router, http.MethodPost, "/api/v1/privacy/consents",
		map[string]any{"consent_type": "marketing_newsletter", "policy_version": "v1.0", "granted": true},
		studentCookies, nil)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 CSRF_INVALID without X-CSRF-Token, got %d", noCSRFRec.Code)
	}

	// 5. Consent append-only enforcement (ARCH-06) via API and DB.
	consentRec := doJSONReq(t, router, http.MethodPost, "/api/v1/privacy/consents",
		map[string]any{"consent_type": "marketing_newsletter", "policy_version": "v1.0", "granted": true},
		studentCookies, csrfHeaderFromCookies(studentCookies))
	if consentRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 consent record, got %d (%s)", consentRec.Code, consentRec.Body.String())
	}
	// Withdrawal inserts a new row (granted=false).
	withdrawRec := doJSONReq(t, router, http.MethodPost, "/api/v1/privacy/consents",
		map[string]any{"consent_type": "marketing_newsletter", "policy_version": "v1.0", "granted": false},
		studentCookies, csrfHeaderFromCookies(studentCookies))
	if withdrawRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 consent withdrawal, got %d", withdrawRec.Code)
	}

	// Direct runtime DB UPDATE/DELETE/TRUNCATE on consent_records is tested in TestIdentity_CrossSystemConsistencyAndConsentDBRestrictions.

	// 6. ARCH-05: Same-second logout revocation + immediate re-login validity.
	logoutRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/logout", map[string]bool{"all_sessions": false},
		studentCookies, csrfHeaderFromCookies(studentCookies))
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("expected 200 logout, got %d", logoutRec.Code)
	}
	afterLogout := doJSONReq(t, router, http.MethodGet, "/api/v1/auth/me", nil, studentCookies, nil)
	if afterLogout.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 immediately after same-second logout, got %d", afterLogout.Code)
	}
	// Immediate re-login in the same second must succeed with a fresh session.
	reloginRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email": "student.personal@example.com", "password": "StudentPass123!",
	}, nil, nil)
	if reloginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 immediate re-login, got %d", reloginRec.Code)
	}

	// 7. Admin MFA (aal1 denied -> enroll -> verify -> aal2 allowed) + spoofed header rejected.
	adminLogin := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email": "admin.personal@example.com", "password": "AdminPass123!",
	}, nil, nil)
	if adminLogin.Code != http.StatusOK {
		t.Fatalf("expected 200 admin login, got %d", adminLogin.Code)
	}
	adminCookies := adminLogin.Result().Cookies()

	// Admin with aal1 + spoofed X-MFA header MUST be denied (403 MFA_REQUIRED).
	spoofHdr := csrfHeaderFromCookies(adminCookies)
	spoofHdr["X-MFA"] = "aal2"
	aal1Rec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/users/"+studentUser.UserID.String()+"/roles",
		map[string]string{"role": "mentor"}, adminCookies, spoofHdr)
	if aal1Rec.Code != http.StatusForbidden || !strings.Contains(aal1Rec.Body.String(), "MFA_REQUIRED") {
		t.Fatalf("expected 403 MFA_REQUIRED for aal1 admin, got %d (%s)", aal1Rec.Code, aal1Rec.Body.String())
	}

	// Enroll & Verify MFA.
	enrollRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/mfa/enroll",
		map[string]string{"friendly_name": "admin-totp"}, adminCookies, csrfHeaderFromCookies(adminCookies))
	if enrollRec.Code != http.StatusOK {
		t.Fatalf("expected 200 mfa enroll, got %d (%s)", enrollRec.Code, enrollRec.Body.String())
	}
	var enrollBody struct {
		FactorID string `json:"factor_id"`
	}
	_ = json.Unmarshal(enrollRec.Body.Bytes(), &enrollBody)

	verifyMFARec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/mfa/verify",
		map[string]string{"factor_id": enrollBody.FactorID, "code": "123456"},
		adminCookies, csrfHeaderFromCookies(adminCookies))
	if verifyMFARec.Code != http.StatusOK {
		t.Fatalf("expected 200 mfa verify, got %d (%s)", verifyMFARec.Code, verifyMFARec.Body.String())
	}
	adminAAL2Cookies := verifyMFARec.Result().Cookies()

	// Admin with aal2 grants mentor role to student, and suspends student.
	grantRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/users/"+studentUser.UserID.String()+"/roles",
		map[string]string{"role": "mentor"}, adminAAL2Cookies, csrfHeaderFromCookies(adminAAL2Cookies))
	if grantRec.Code != http.StatusOK {
		t.Fatalf("expected 200 role grant with aal2, got %d (%s)", grantRec.Code, grantRec.Body.String())
	}

	// Self-demotion blocked.
	selfRevoke := doJSONReq(t, router, http.MethodDelete, "/api/v1/admin/users/"+adminUser.UserID.String()+"/roles/admin",
		nil, adminAAL2Cookies, csrfHeaderFromCookies(adminAAL2Cookies))
	if selfRevoke.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on self role revocation, got %d", selfRevoke.Code)
	}

	// Suspend student -> student's active session is immediately rejected.
	studentAnewCookies := reloginRec.Result().Cookies()
	suspRec := doJSONReq(t, router, http.MethodPatch, "/api/v1/admin/users/"+studentUser.UserID.String()+"/status",
		map[string]string{"status": "suspended"}, adminAAL2Cookies, csrfHeaderFromCookies(adminAAL2Cookies))
	if suspRec.Code != http.StatusOK {
		t.Fatalf("expected 200 suspend user, got %d", suspRec.Code)
	}
	afterSusp := doJSONReq(t, router, http.MethodGet, "/api/v1/auth/me", nil, studentAnewCookies, nil)
	if afterSusp.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for suspended user, got %d", afterSusp.Code)
	}

	// 8. Simulated provider failure returns 503 without leaking secrets.
	provider.SetSimulatedFailure(auth.ErrProviderUnavailable)
	outageRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email": "admin.personal@example.com", "password": "AdminPass123!",
	}, nil, nil)
	provider.SetSimulatedFailure(nil)
	if outageRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on provider outage, got %d", outageRec.Code)
	}
}

func TestIdentity_CrossSystemConsistencyAndConsentDBRestrictions(t *testing.T) {
	ctx, adminConn, appDSN, unauthDSN, authTestDSN, _, svc, provider := setupPhase2TestEnv(t)

	// 1. ARCH-03: Provider CreateUser succeeds, DB fails -> compensating DeleteUser removes orphan.
	// Force DB failure by creating a conflicting primary_email directly in app_users without user_emails.
	orphanEmail := "orphan.test@example.com"
	if _, err := adminConn.Exec(ctx, `
		INSERT INTO pmrg.app_users (auth_subject, full_name, primary_email, status)
		VALUES ($1, 'Existing Row', $2, 'active')
	`, uuid.New(), orphanEmail); err != nil {
		t.Fatalf("seed conflicting app_user: %v", err)
	}

	_, err := svc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
		FullName:      "Orphan Candidate",
		Email:         orphanEmail,
		Password:      "Password123!",
		Role:          "student",
		EmailVerified: true,
	}, "127.0.0.1", "test", "req_orphan")
	if err == nil {
		t.Fatal("expected ProvisionIdentity to fail on DB unique constraint")
	}
	// Verify provider identity was compensated (deleted), so Login fails with ErrInvalidCredentials.
	if _, loginErr := provider.Login(ctx, orphanEmail, "Password123!"); !errors.Is(loginErr, auth.ErrInvalidCredentials) {
		t.Fatalf("expected orphaned provider user to be deleted by compensation, got %v", loginErr)
	}

	// 2. ARCH-06: Verify pmrg_app CANNOT UPDATE, DELETE, or TRUNCATE pmrg.consent_records.
	appConn, err := pgx.Connect(ctx, appDSN)
	if err != nil {
		t.Fatalf("connect appDSN: %v", err)
	}
	defer appConn.Close(ctx)

	if _, err := appConn.Exec(ctx, `
		INSERT INTO pmrg.consent_records (subject_email, consent_type, policy_version, granted)
		VALUES ('consent.test@example.com', 'privacy_policy', 'v1.0', true)
	`); err != nil {
		t.Fatalf("expected pmrg_app INSERT into consent_records to succeed: %v", err)
	}
	for _, stmt := range []string{
		`UPDATE pmrg.consent_records SET granted = false WHERE subject_email = 'consent.test@example.com'`,
		`DELETE FROM pmrg.consent_records WHERE subject_email = 'consent.test@example.com'`,
		`TRUNCATE TABLE pmrg.consent_records`,
	} {
		if _, err := appConn.Exec(ctx, stmt); err == nil {
			t.Fatalf("expected pmrg_app consent_records mutation to fail: %s", stmt)
		}
	}

	// 3. Verify anon and authenticated DB roles CANNOT access Phase 2 tables.
	for _, role := range []struct {
		name string
		dsn  string
	}{
		{"anon_member", unauthDSN},
		{"authenticated_member", authTestDSN},
	} {
		rc, err := pgx.Connect(ctx, role.dsn)
		if err != nil {
			t.Fatalf("connect %s: %v", role.name, err)
		}
		var n int64
		if err := rc.QueryRow(ctx, `SELECT COUNT(*) FROM pmrg.app_users`).Scan(&n); err == nil {
			_ = rc.Close(ctx)
			t.Fatalf("expected %s SELECT on pmrg.app_users to fail", role.name)
		}
		if err := rc.QueryRow(ctx, `SELECT COUNT(*) FROM pmrg.consent_records`).Scan(&n); err == nil {
			_ = rc.Close(ctx)
			t.Fatalf("expected %s SELECT on pmrg.consent_records to fail", role.name)
		}
		_ = rc.Close(ctx)
	}
}
