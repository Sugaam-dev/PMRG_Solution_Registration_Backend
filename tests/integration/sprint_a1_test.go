//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/admission"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/documents"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/interviews"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/payments"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/programme"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/httpserver"
)

func setupSprintA1TestEnv(t *testing.T, paymentConfig ...config.PaymentConfig) (context.Context, *pgx.Conn, http.Handler, *identity.Service, *auth.LocalTestProvider) {
	t.Helper()
	ctx := context.Background()
	adminDSN, migratorDSN, appDSN, _ := startIsolatedPostgres(t)

	m := runMigrations(t, migratorDSN)
	t.Cleanup(func() { _, _ = m.Close() })

	// Verify upgrade from previous migration version as well as fresh 1 -> latest.
	vBefore, dirtyBefore, err := m.Version()
	if err != nil || vBefore < 4 || dirtyBefore {
		t.Fatalf("expected v>=4 dirty=false, got v=%d dirty=%v err=%v", vBefore, dirtyBefore, err)
	}
	if err := m.Steps(-1); err != nil {
		t.Fatalf("migrate.Steps(-1) failed: %v", err)
	}
	v, dirty, err := m.Version()
	if err != nil || v != vBefore-1 || dirty {
		t.Fatalf("expected v=%d dirty=false, got v=%d dirty=%v err=%v", vBefore-1, v, dirty, err)
	}
	if err := m.Up(); err != nil {
		t.Fatalf("migrate.Up failed: %v", err)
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
		CSRFSecret:          "test-csrf-signing-secret-32-bytes-minimum",
		AuthRateLimitPerMin: 200,
		StorageProvider:     "local",
		LocalStorageDir:     t.TempDir(),
		FileScanner:         "local_test",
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
	idSvc := identity.NewService(pool, provider, cfg, logger)
	progSvc := programme.NewService(pool, idSvc)
	localStorage, err := documents.NewLocalStorageProvider(cfg.LocalStorageDir, cfg.CSRFSecret)
	if err != nil {
		t.Fatalf("NewLocalStorageProvider: %v", err)
	}
	cfg.AllowedMeetingHosts = []string{"meet.google.com", "teams.microsoft.com", "zoom.us"}
	docSvc := documents.NewService(pool, localStorage, documents.LocalTestScanner{}, idSvc)
	admSvc := admission.NewService(pool, idSvc)
	intSvc := interviews.NewService(pool, idSvc, cfg, logger)

	router := httpserver.NewRouter(cfg, logger, httpserver.NewDBReadinessChecker(pool), func(v1 chi.Router) {
		identity.RegisterRoutes(v1, idSvc)
		programme.RegisterRoutes(v1, progSvc, idSvc, cfg.CORSAllowedOrigins)
		documents.RegisterRoutes(v1, docSvc, idSvc, cfg.CORSAllowedOrigins)
		admission.RegisterRoutes(v1, admSvc, idSvc, cfg.CORSAllowedOrigins)
		interviews.RegisterRoutes(v1, intSvc, idSvc, cfg.CORSAllowedOrigins)
		if len(paymentConfig) > 0 {
			payments.RegisterRoutes(v1, payments.New(pool, paymentConfig[0], logger), idSvc, cfg.CORSAllowedOrigins)
		}
	})

	return ctx, adminConn, router, idSvc, provider
}

func doRawPut(t *testing.T, h http.Handler, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func loginWithCSRF(t *testing.T, h http.Handler, email, password string) ([]*http.Cookie, string) {
	t.Helper()
	rec := doJSONReq(t, h, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email":    email,
		"password": password,
	}, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed for %s: %d %s", email, rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	csrf := ""
	for _, c := range cookies {
		if c.Name == "pmrg_csrf" {
			csrf = c.Value
		}
	}
	return cookies, csrf
}

func TestSprintA1_EndToEndAdmissionWorkflowAndInvariants(t *testing.T) {
	ctx, adminConn, router, idSvc, provider := setupSprintA1TestEnv(t)

	// 1. Provision admin and upgrade to aal2.
	_, err := idSvc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
		FullName:      "Sprint A1 Admin",
		Email:         "admin.a1@pmrg.test",
		Password:      "AdminPass!2026",
		Role:          "admin",
		EmailVerified: true,
	}, "127.0.0.1", "test", "req-admin")
	if err != nil {
		t.Fatalf("provision admin: %v", err)
	}
	adminCookies, adminCSRF := loginWithCSRF(t, router, "admin.a1@pmrg.test", "AdminPass!2026")
	adminHdr := map[string]string{"X-CSRF-Token": adminCSRF, "Origin": "http://localhost:3000"}

	// aal1 admin blocked from programme creation
	if rec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/programmes", map[string]any{
		"code": "intern-2026", "name": "PMRG Internship",
	}, adminCookies, adminHdr); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 MFA_REQUIRED at aal1, got %d", rec.Code)
	}

	// Enroll & verify MFA -> aal2
	enrollRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/mfa/enroll", map[string]string{"friendly_name": "totp"}, adminCookies, adminHdr)
	if enrollRec.Code != http.StatusOK {
		t.Fatalf("mfa enroll failed: %d", enrollRec.Code)
	}
	var enrollOut struct {
		FactorID string `json:"factor_id"`
	}
	_ = json.Unmarshal(enrollRec.Body.Bytes(), &enrollOut)
	verifyRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/mfa/verify", map[string]string{"factor_id": enrollOut.FactorID, "code": "123456"}, adminCookies, adminHdr)
	if verifyRec.Code != http.StatusOK {
		t.Fatalf("mfa verify failed: %d", verifyRec.Code)
	}
	adminCookies = verifyRec.Result().Cookies()
	for _, c := range adminCookies {
		if c.Name == "pmrg_csrf" {
			adminCSRF = c.Value
		}
	}
	adminHdr["X-CSRF-Token"] = adminCSRF

	// 2. Admin configures programme WITHOUT max_tracks_selectable first, then cohort & tracks.
	progRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/programmes", map[string]any{
		"code": "pmrg-intern-2026", "name": "PMRG 6-Month Internship", "description": "Synthetic test programme",
	}, adminCookies, adminHdr)
	if progRec.Code != http.StatusCreated {
		t.Fatalf("create programme failed: %d %s", progRec.Code, progRec.Body.String())
	}
	var progOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(progRec.Body.Bytes(), &progOut)

	// Other programme track (to test cross-programme rejection)
	otherProgRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/programmes", map[string]any{
		"code": "other-prog", "name": "Other Programme", "max_tracks_selectable": 1,
	}, adminCookies, adminHdr)
	var otherProgOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(otherProgRec.Body.Bytes(), &otherProgOut)
	otherTrackRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/tracks", map[string]any{
		"programme_id": otherProgOut.ID, "slug": "other-track", "title": "Other Track", "short_title": "Other",
	}, adminCookies, adminHdr)
	var otherTrackOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(otherTrackRec.Body.Bytes(), &otherTrackOut)

	cohortRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/cohorts", map[string]any{
		"programme_id": progOut.ID, "code": "cohort-2026-a", "name": "2026 Cohort A", "status": "open", "registration_open": true, "max_seats": 10, "duration_months": 6,
	}, adminCookies, adminHdr)
	if cohortRec.Code != http.StatusCreated {
		t.Fatalf("create cohort failed: %d %s", cohortRec.Code, cohortRec.Body.String())
	}
	var cohortOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(cohortRec.Body.Bytes(), &cohortOut)

	var trackIDs []string
	for i, slug := range []string{"backend-go", "fullstack-web", "ai-agents"} {
		tRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/tracks", map[string]any{
			"programme_id": progOut.ID, "slug": slug, "title": "Track " + slug, "short_title": slug, "display_order": i + 1,
		}, adminCookies, adminHdr)
		if tRec.Code != http.StatusCreated {
			t.Fatalf("create track %s failed: %d %s", slug, tRec.Code, tRec.Body.String())
		}
		var tOut struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(tRec.Body.Bytes(), &tOut)
		trackIDs = append(trackIDs, tOut.ID)
	}

	// Public programme endpoint works without auth.
	if pubRec := doJSONReq(t, router, http.MethodGet, "/api/v1/public/programme", nil, nil, nil); pubRec.Code != http.StatusOK {
		t.Fatalf("public programme failed: %d", pubRec.Code)
	}

	// 3. Registration validations (underage, invalid DOB, privileged role injection, valid, concurrent duplicate).
	if rec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/register", map[string]any{
		"full_name": "Minor Candidate", "email": "minor@pmrg.test", "phone": "+919000000091", "password": "Password!123",
		"date_of_birth": "2010-01-01", "accepted_terms": true, "accepted_privacy": true,
	}, nil, nil); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for underage registration, got %d", rec.Code)
	}

	if rec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/register", map[string]any{
		"full_name": "Role Injector", "email": "injector@pmrg.test", "phone": "+919000000092", "password": "Password!123",
		"date_of_birth": "2000-01-01", "accepted_terms": true, "accepted_privacy": true, "role": "admin",
	}, nil, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for privileged role field injection, got %d", rec.Code)
	}

	// Concurrent duplicate registration race test
	var createdCount, conflictCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/register", map[string]any{
				"full_name": "Eligible Candidate", "email": "cand1@pmrg.test", "phone": "+919000000001",
				"password": "CandPassword!2026", "date_of_birth": "2004-02-29",
				"accepted_terms": true, "accepted_privacy": true,
			}, nil, nil)
			if rec.Code == http.StatusCreated {
				createdCount.Add(1)
			} else if rec.Code == http.StatusConflict {
				conflictCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if createdCount.Load() != 1 || conflictCount.Load() != 3 {
		t.Fatalf("expected 1 created and 3 conflicts in concurrent registration, got created=%d conflict=%d", createdCount.Load(), conflictCount.Load())
	}

	// Verify email & login as newly registered candidate
	verRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/verify-email", map[string]any{
		"email": "cand1@pmrg.test", "token": "valid-otp", "type": "signup",
	}, nil, nil)
	if verRec.Code != http.StatusOK {
		t.Fatalf("verify-email failed: %d %s", verRec.Code, verRec.Body.String())
	}
	candCookies, candCSRF := loginWithCSRF(t, router, "cand1@pmrg.test", "CandPassword!2026")
	candHdr := map[string]string{"X-CSRF-Token": candCSRF, "Origin": "http://localhost:3000"}

	// Candidate denied admin endpoints
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students", nil, candCookies, candHdr); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for candidate on /admin/students, got %d", rec.Code)
	}

	// 4. Complete candidate profile
	profRec := doJSONReq(t, router, http.MethodPut, "/api/v1/student/profile", map[string]any{
		"date_of_birth": "2004-02-29", "college": "Test Institute", "degree": "B.Tech", "graduation_year": 2026, "city": "Bengaluru",
	}, candCookies, candHdr)
	if profRec.Code != http.StatusOK {
		t.Fatalf("upsert profile failed: %d %s", profRec.Code, profRec.Body.String())
	}

	// 5. Missing max_tracks_selectable blocks application creation (422)
	if rec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications", map[string]any{
		"cohort_id": cohortOut.ID, "track_ids": []string{trackIDs[0]},
	}, candCookies, candHdr); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 PROGRAMME_CONFIG_INCOMPLETE, got %d %s", rec.Code, rec.Body.String())
	}

	// Admin configures max_tracks_selectable = 2
	if rec := doJSONReq(t, router, http.MethodPatch, "/api/v1/admin/programmes/"+progOut.ID, map[string]any{
		"max_tracks_selectable": 2,
	}, adminCookies, adminHdr); rec.Code != http.StatusOK {
		t.Fatalf("update programme max_tracks_selectable failed: %d", rec.Code)
	}

	// Reject >2 tracks, duplicate tracks, and cross-programme track
	if rec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications", map[string]any{
		"cohort_id": cohortOut.ID, "track_ids": trackIDs,
	}, candCookies, candHdr); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 TRACK_LIMIT_EXCEEDED, got %d", rec.Code)
	}
	if rec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications", map[string]any{
		"cohort_id": cohortOut.ID, "track_ids": []string{trackIDs[0], trackIDs[0]},
	}, candCookies, candHdr); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 DUPLICATE_TRACKS, got %d", rec.Code)
	}
	if rec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications", map[string]any{
		"cohort_id": cohortOut.ID, "track_ids": []string{otherTrackOut.ID},
	}, candCookies, candHdr); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 INVALID_TRACK for cross-programme track, got %d", rec.Code)
	}

	// Create valid draft application
	appRec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications", map[string]any{
		"cohort_id": cohortOut.ID, "track_ids": []string{trackIDs[0]},
	}, candCookies, candHdr)
	if appRec.Code != http.StatusCreated {
		t.Fatalf("create application failed: %d %s", appRec.Code, appRec.Body.String())
	}
	var appOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(appRec.Body.Bytes(), &appOut)

	// Submission blocked without clean resume
	if rec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications/"+appOut.ID+"/submit", nil, candCookies, candHdr); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 DOCUMENT_REQUIRED before resume upload, got %d", rec.Code)
	}

	// 6. Upload EICAR infected resume -> blocked from download & submission
	eicarInit := doJSONReq(t, router, http.MethodPost, "/api/v1/files/upload-init", map[string]any{
		"purpose": "resume", "filename": "eicar.pdf", "mime_type": "application/pdf", "size_bytes": 128,
	}, candCookies, candHdr)
	var eicarInitOut struct {
		FileID          string `json:"file_id"`
		SignedUploadURL string `json:"signed_upload_url"`
	}
	_ = json.Unmarshal(eicarInit.Body.Bytes(), &eicarInitOut)
	eicarBytes := []byte("%PDF-1.4 X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*")
	_ = doRawPut(t, router, eicarInitOut.SignedUploadURL, eicarBytes)
	_ = doJSONReq(t, router, http.MethodPost, "/api/v1/files/"+eicarInitOut.FileID+"/complete", nil, candCookies, candHdr)
	if dlRec := doJSONReq(t, router, http.MethodGet, "/api/v1/files/"+eicarInitOut.FileID+"/download-url", nil, candCookies, candHdr); dlRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 FILE_INFECTED, got %d", dlRec.Code)
	}

	// 7. Upload clean resume -> complete -> download URL -> attach to profile
	cleanInit := doJSONReq(t, router, http.MethodPost, "/api/v1/files/upload-init", map[string]any{
		"purpose": "resume", "filename": "resume.pdf", "mime_type": "application/pdf", "size_bytes": 64,
	}, candCookies, candHdr)
	if cleanInit.Code != http.StatusCreated {
		t.Fatalf("clean upload-init failed: %d", cleanInit.Code)
	}
	var cleanInitOut struct {
		FileID          string `json:"file_id"`
		SignedUploadURL string `json:"signed_upload_url"`
	}
	_ = json.Unmarshal(cleanInit.Body.Bytes(), &cleanInitOut)
	if putRec := doRawPut(t, router, cleanInitOut.SignedUploadURL, []byte("%PDF-1.4 synthetic resume")); putRec.Code != http.StatusOK {
		t.Fatalf("local upload put failed: %d %s", putRec.Code, putRec.Body.String())
	}
	if compRec := doJSONReq(t, router, http.MethodPost, "/api/v1/files/"+cleanInitOut.FileID+"/complete", nil, candCookies, candHdr); compRec.Code != http.StatusAccepted {
		t.Fatalf("complete upload failed: %d %s", compRec.Code, compRec.Body.String())
	}
	if dlRec := doJSONReq(t, router, http.MethodGet, "/api/v1/files/"+cleanInitOut.FileID+"/download-url", nil, candCookies, candHdr); dlRec.Code != http.StatusOK {
		t.Fatalf("expected 200 download-url for clean file, got %d %s", dlRec.Code, dlRec.Body.String())
	}

	if rec := doJSONReq(t, router, http.MethodPatch, "/api/v1/student/profile", map[string]any{
		"date_of_birth": "2004-02-29", "college": "Test Institute", "degree": "B.Tech", "graduation_year": 2026, "city": "Bengaluru",
		"resume_file_id": cleanInitOut.FileID,
	}, candCookies, candHdr); rec.Code != http.StatusOK {
		t.Fatalf("attach resume to profile failed: %d", rec.Code)
	}

	// Update draft tracks to 2 tracks
	if rec := doJSONReq(t, router, http.MethodPatch, "/api/v1/student/applications/"+appOut.ID, map[string]any{
		"track_ids": []string{trackIDs[0], trackIDs[1]},
	}, candCookies, candHdr); rec.Code != http.StatusOK {
		t.Fatalf("update draft application failed: %d %s", rec.Code, rec.Body.String())
	}

	// 8. Concurrent duplicate submission race test (5 goroutines -> 1 succeeds 200, 4 get 409)
	var subOK, subConflict atomic.Int32
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications/"+appOut.ID+"/submit", nil, candCookies, candHdr)
			if rec.Code == http.StatusOK {
				subOK.Add(1)
			} else if rec.Code == http.StatusConflict {
				subConflict.Add(1)
			}
		}()
	}
	wg.Wait()
	if subOK.Load() != 1 || subConflict.Load() != 4 {
		t.Fatalf("expected 1 submit OK and 4 conflicts, got ok=%d conflict=%d", subOK.Load(), subConflict.Load())
	}

	// Verify submitted application cannot be edited
	if rec := doJSONReq(t, router, http.MethodPatch, "/api/v1/student/applications/"+appOut.ID, map[string]any{
		"track_ids": []string{trackIDs[0]},
	}, candCookies, candHdr); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 editing submitted application, got %d", rec.Code)
	}

	// 9. Verify candidate & admin authoritative read APIs
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/student/registration", nil, candCookies, candHdr); rec.Code != http.StatusOK {
		t.Fatalf("student registration read failed: %d", rec.Code)
	}
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students?page=1&page_size=10", nil, adminCookies, adminHdr); rec.Code != http.StatusOK {
		t.Fatalf("admin list students failed: %d", rec.Code)
	}
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students/"+appOut.ID, nil, adminCookies, adminHdr); rec.Code != http.StatusOK {
		t.Fatalf("admin student detail failed: %d %s", rec.Code, rec.Body.String())
	}

	// 10. Verify zero cohort seat consumption (BIZ-03) and provider failure rollback
	var reserved, confirmed int
	if err := adminConn.QueryRow(ctx, "SELECT reserved_seats, confirmed_seats FROM pmrg.cohorts WHERE id = $1", cohortOut.ID).Scan(&reserved, &confirmed); err != nil {
		t.Fatalf("query cohort seats: %v", err)
	}
	if reserved != 0 || confirmed != 0 {
		t.Fatalf("expected 0 reserved and 0 confirmed seats after submission, got reserved=%d confirmed=%d", reserved, confirmed)
	}

	// Provider outage rollback test on registration
	provider.SetSimulatedFailure(auth.ErrProviderUnavailable)
	if rec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/register", map[string]any{
		"full_name": "Outage User", "email": "outage@pmrg.test", "phone": "+919000000093", "password": "Password!123",
		"date_of_birth": "2000-01-01", "accepted_terms": true, "accepted_privacy": true,
	}, nil, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on provider outage, got %d", rec.Code)
	}
	provider.SetSimulatedFailure(nil)
	var cnt int
	_ = adminConn.QueryRow(ctx, "SELECT count(*) FROM pmrg.app_users WHERE primary_email = 'outage@pmrg.test'").Scan(&cnt)
	if cnt != 0 {
		t.Fatalf("expected 0 DB rows after provider outage, got %d", cnt)
	}
	_ = fmt.Sprintf("verified")
}
