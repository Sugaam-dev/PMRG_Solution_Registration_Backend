//go:build integration

package integration_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
)

func TestSprintA2_AdminRegistrationManagementAndSecurity(t *testing.T) {
	ctx, adminConn, router, idSvc, _ := setupSprintA1TestEnv(t)

	// 1. Provision admin, hr, and 4 synthetic candidates representing all Sprint A2 states.
	adminUser, err := idSvc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
		FullName: "Admin User", Email: "admin.a2@pmrg.test", Password: "AdminPassword!2026",
		Role: "admin", EmailVerified: true, ConsentPolicy: "v1",
	}, "127.0.0.1", "test", "req-admin")
	if err != nil {
		t.Fatalf("provision admin: %v", err)
	}
	hrUser, err := idSvc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
		FullName: "HR Staff", Email: "hr.a2@pmrg.test", Password: "HrPassword!2026",
		Role: "hr", EmailVerified: true, ConsentPolicy: "v1",
	}, "127.0.0.1", "test", "req-hr")
	if err != nil {
		t.Fatalf("provision hr: %v", err)
	}

	// Authenticate admin (aal1 -> aal2) and HR (aal1 -> aal2)
	adminAAL1Cookies, adminAAL1CSRF := loginWithCSRF(t, router, "admin.a2@pmrg.test", "AdminPassword!2026")
	adminCookies, adminCSRF := upgradeToAAL2(t, router, adminAAL1Cookies, adminAAL1CSRF)
	adminHdr := map[string]string{"X-CSRF-Token": adminCSRF, "Origin": "http://localhost:3000"}

	hrAAL1Cookies, hrAAL1CSRF := loginWithCSRF(t, router, "hr.a2@pmrg.test", "HrPassword!2026")
	hrCookies, hrCSRF := upgradeToAAL2(t, router, hrAAL1Cookies, hrAAL1CSRF)
	_ = hrCSRF

	// Empty dataset stats check before creating candidates
	emptyStatsRec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students/stats", nil, adminCookies, nil)
	if emptyStatsRec.Code != http.StatusOK {
		t.Fatalf("empty stats failed: %d %s", emptyStatsRec.Code, emptyStatsRec.Body.String())
	}

	// 2. Create 2 programmes, 2 cohorts, 3 tracks
	prog1Rec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/programmes", map[string]any{
		"code": "pmrg-eng", "name": "PMRG Engineering", "is_active": true, "max_tracks_selectable": 2,
	}, adminCookies, adminHdr)
	if prog1Rec.Code != http.StatusCreated {
		t.Fatalf("create prog1: %d %s", prog1Rec.Code, prog1Rec.Body.String())
	}
	var prog1 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(prog1Rec.Body.Bytes(), &prog1)

	prog2Rec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/programmes", map[string]any{
		"code": "pmrg-data", "name": "PMRG Data", "is_active": true, "max_tracks_selectable": 2,
	}, adminCookies, adminHdr)
	if prog2Rec.Code != http.StatusCreated {
		t.Fatalf("create prog2: %d %s", prog2Rec.Code, prog2Rec.Body.String())
	}
	var prog2 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(prog2Rec.Body.Bytes(), &prog2)

	// HR cannot modify programme configuration (admin only)
	hrProgRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/programmes", map[string]any{
		"code": "hr-unauth", "name": "Unauth", "is_active": true, "max_tracks_selectable": 1,
	}, hrCookies, map[string]string{"X-CSRF-Token": hrCSRF, "Origin": "http://localhost:3000"})
	if hrProgRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for HR creating programme, got %d", hrProgRec.Code)
	}
	// HR cannot modify user status (admin only)
	hrStatusRec := doJSONReq(t, router, http.MethodPatch, "/api/v1/admin/users/"+adminUser.UserID.String()+"/status", map[string]any{
		"status": "suspended",
	}, hrCookies, map[string]string{"X-CSRF-Token": hrCSRF, "Origin": "http://localhost:3000"})
	if hrStatusRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for HR updating user status, got %d", hrStatusRec.Code)
	}

	cohort1Rec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/cohorts", map[string]any{
		"programme_id": prog1.ID, "code": "eng-2026", "name": "Eng 2026",
		"status": "open", "registration_open": true, "max_seats": 30,
	}, adminCookies, adminHdr)
	if cohort1Rec.Code != http.StatusCreated {
		t.Fatalf("create cohort1: %d", cohort1Rec.Code)
	}
	var cohort1 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(cohort1Rec.Body.Bytes(), &cohort1)

	cohort2Rec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/cohorts", map[string]any{
		"programme_id": prog2.ID, "code": "data-2026", "name": "Data 2026",
		"status": "open", "registration_open": true, "max_seats": 20,
	}, adminCookies, adminHdr)
	if cohort2Rec.Code != http.StatusCreated {
		t.Fatalf("create cohort2: %d", cohort2Rec.Code)
	}
	var cohort2 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(cohort2Rec.Body.Bytes(), &cohort2)

	createTrack := func(progID, slug, title, shortTitle string) string {
		rec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/tracks", map[string]any{
			"programme_id": progID, "slug": slug, "title": title, "short_title": shortTitle, "is_active": true,
		}, adminCookies, adminHdr)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create track %s: %d %s", slug, rec.Code, rec.Body.String())
		}
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.ID
	}
	trackBackend := createTrack(prog1.ID, "backend-go", "Backend Go", "Go")
	trackAgentic := createTrack(prog1.ID, "agentic-ai", "Agentic AI", "Agentic")
	trackAnalytics := createTrack(prog2.ID, "ml-analytics", "ML Analytics", "ML")

	// Helper to register & verify candidate
	registerCandidate := func(name, email string) (string, []*http.Cookie, string) {
		regRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/register", map[string]any{
			"full_name": name, "email": email, "phone": "+919000000094", "password": "CandPassword!2026",
			"date_of_birth": "2002-05-10", "accepted_terms": true, "accepted_privacy": true,
		}, nil, nil)
		if regRec.Code != http.StatusCreated {
			t.Fatalf("register %s: %d %s", email, regRec.Code, regRec.Body.String())
		}
		var regOut struct {
			UserID string `json:"user_id"`
		}
		_ = json.Unmarshal(regRec.Body.Bytes(), &regOut)
		verRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/verify-email", map[string]any{
			"email": email, "token": "valid-otp", "type": "signup",
		}, nil, nil)
		if verRec.Code != http.StatusOK {
			t.Fatalf("verify %s: %d %s", email, verRec.Code, verRec.Body.String())
		}
		cCookies, cCSRF := loginWithCSRF(t, router, email, "CandPassword!2026")
		return regOut.UserID, cCookies, cCSRF
	}

	// Candidate 1: Submitted application, 2 tracks, clean PDF resume
	cand1ID, cand1Cookies, cand1CSRF := registerCandidate("Aarav Sharma", "aarav.a2@pmrg.test")
	_ = cand1ID
	cand1Hdr := map[string]string{"X-CSRF-Token": cand1CSRF, "Origin": "http://localhost:3000"}
	cleanFileID := uploadResumeHelper(t, router, cand1Cookies, cand1Hdr, "aarav_resume.pdf", []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n"))
	_ = doJSONReq(t, router, http.MethodPut, "/api/v1/student/profile", map[string]any{
		"date_of_birth": "2002-05-10", "college": "IIT Delhi", "degree": "B.Tech", "graduation_year": 2026, "city": "Delhi",
		"resume_file_id": cleanFileID,
	}, cand1Cookies, cand1Hdr)
	app1Rec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications", map[string]any{
		"cohort_id": cohort1.ID, "track_ids": []string{trackBackend, trackAgentic},
	}, cand1Cookies, cand1Hdr)
	if app1Rec.Code != http.StatusCreated {
		t.Fatalf("create app1: %d %s", app1Rec.Code, app1Rec.Body.String())
	}
	var app1 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(app1Rec.Body.Bytes(), &app1)
	if subRec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications/"+app1.ID+"/submit", map[string]any{}, cand1Cookies, cand1Hdr); subRec.Code != http.StatusOK {
		t.Fatalf("submit app1: %d %s", subRec.Code, subRec.Body.String())
	}

	// Candidate 2: Draft application, 1 track (prog2), quarantined/infected resume
	cand2ID, cand2Cookies, cand2CSRF := registerCandidate("Bhavna Patel", "bhavna.a2@pmrg.test")
	_ = cand2ID
	cand2Hdr := map[string]string{"X-CSRF-Token": cand2CSRF, "Origin": "http://localhost:3000"}
	infectedFileID := uploadResumeHelper(t, router, cand2Cookies, cand2Hdr, "bhavna_eicar.pdf", []byte("%PDF-1.4\nX5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*\n%%EOF"))
	_ = doJSONReq(t, router, http.MethodPut, "/api/v1/student/profile", map[string]any{
		"date_of_birth": "2001-08-15", "college": "NIT Surat", "degree": "B.E", "graduation_year": 2025, "city": "Surat",
		"resume_file_id": infectedFileID,
	}, cand2Cookies, cand2Hdr)
	app2Rec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications", map[string]any{
		"cohort_id": cohort2.ID, "track_ids": []string{trackAnalytics},
	}, cand2Cookies, cand2Hdr)
	if app2Rec.Code != http.StatusCreated {
		t.Fatalf("create app2: %d %s", app2Rec.Code, app2Rec.Body.String())
	}
	var app2 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(app2Rec.Body.Bytes(), &app2)

	// Candidate 3: Registered & verified, NO profile, NO application
	cand3ID, _, _ := registerCandidate("Charan Nair", "charan.a2@pmrg.test")

	// Candidate 4: Draft application, pending scan resume (upload-init + raw PUT, NOT completed)
	cand4ID, cand4Cookies, cand4CSRF := registerCandidate("Divya Menon", "divya.a2@pmrg.test")
	cand4Hdr := map[string]string{"X-CSRF-Token": cand4CSRF, "Origin": "http://localhost:3000"}
	initRec := doJSONReq(t, router, http.MethodPost, "/api/v1/files/upload-init", map[string]any{
		"purpose": "resume", "filename": "divya.pdf", "mime_type": "application/pdf", "size_bytes": 128,
	}, cand4Cookies, cand4Hdr)
	var initOut struct {
		FileID string `json:"file_id"`
	}
	_ = json.Unmarshal(initRec.Body.Bytes(), &initOut)
	// Force file row into uploaded + pending scan state in DB to test pending scan filter & access denial
	if _, err := adminConn.Exec(ctx, `UPDATE pmrg.stored_files SET upload_status='uploaded', scan_status='pending', uploaded_at=now() WHERE id=$1`, initOut.FileID); err != nil {
		t.Fatalf("set pending scan: %v", err)
	}
	_ = doJSONReq(t, router, http.MethodPut, "/api/v1/student/profile", map[string]any{
		"date_of_birth": "2003-01-20", "college": "CUSAT", "degree": "B.Tech", "graduation_year": 2026, "city": "Kochi",
		"resume_file_id": initOut.FileID,
	}, cand4Cookies, cand4Hdr)
	_ = doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications", map[string]any{
		"cohort_id": cohort1.ID, "track_ids": []string{trackBackend},
	}, cand4Cookies, cand4Hdr)
	_ = cand4ID

	// 3. Authorization checks
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students", nil, nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", rec.Code)
	}
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students", nil, cand1Cookies, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for student, got %d", rec.Code)
	}
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students", nil, adminAAL1Cookies, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 MFA_REQUIRED for aal1 admin, got %d", rec.Code)
	}
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students/stats", nil, adminAAL1Cookies, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 MFA_REQUIRED for aal1 stats, got %d", rec.Code)
	}
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students", nil, hrCookies, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for aal2 HR, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. Listing, multi-track dedup, search, filters, sorting, pagination, SQLi safety
	allRec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students?page=1&page_size=10&sort_by=full_name&sort_order=asc", nil, adminCookies, nil)
	if allRec.Code != http.StatusOK {
		t.Fatalf("list all: %d %s", allRec.Code, allRec.Body.String())
	}
	var listResp struct {
		Students []map[string]any `json:"students"`
		Total    int64            `json:"total"`
	}
	_ = json.Unmarshal(allRec.Body.Bytes(), &listResp)
	if listResp.Total != 4 || len(listResp.Students) != 4 {
		t.Fatalf("expected 4 unique candidates (no multi-track duplicate!), got total=%d len=%d", listResp.Total, len(listResp.Students))
	}
	if listResp.Students[0]["full_name"] != "Aarav Sharma" || listResp.Students[2]["full_name"] != "Charan Nair" {
		t.Fatalf("unexpected sort order: %v", listResp.Students)
	}
	// Verify Charan (no application) is represented cleanly without fake enrollment
	if listResp.Students[2]["enrollment_id"] != nil || listResp.Students[2]["has_application"] != false {
		t.Fatalf("expected nil enrollment_id for pre-application candidate, got %v", listResp.Students[2])
	}

	// Pagination boundaries
	p2Rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students?page=2&page_size=2&sort_by=full_name&sort_order=asc", nil, adminCookies, nil)
	var p2Resp struct {
		Students []map[string]any `json:"students"`
		Total    int64            `json:"total"`
	}
	_ = json.Unmarshal(p2Rec.Body.Bytes(), &p2Resp)
	if p2Resp.Total != 4 || len(p2Resp.Students) != 2 || p2Resp.Students[0]["full_name"] != "Charan Nair" {
		t.Fatalf("pagination page 2 mismatch: %+v", p2Resp)
	}

	// Search & Filters
	filterCases := []struct {
		query string
		want  int64
	}{
		{"search=aarav", 1},
		{"search=" + url.QueryEscape(cand3ID), 1},
		{"programme=pmrg-eng", 2},
		{"cohort=data-2026", 1},
		{"track=agentic-ai", 1},
		{"track=backend-go", 2},
		{"application_status=submitted", 1},
		{"application_status=draft", 2},
		{"application_status=none", 1},
		{"document_status=clean", 1},
		{"document_status=infected", 1},
		{"document_status=pending", 1},
		{"document_status=missing", 1},
		{"programme=pmrg-eng&application_status=submitted&document_status=clean", 1},
		{"registered_from=" + time.Now().UTC().Add(-24*time.Hour).Format("2006-01-02") + "&registered_to=" + time.Now().UTC().Format("2006-01-02"), 4},
		// SQL injection attempt in search
		{"search=" + url.QueryEscape("' OR '1'='1'; --"), 0},
	}
	for _, fc := range filterCases {
		rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students?"+fc.query, nil, adminCookies, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("filter %q failed: %d %s", fc.query, rec.Code, rec.Body.String())
		}
		var out struct {
			Total int64 `json:"total"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out.Total != fc.want {
			t.Fatalf("filter %q: got total=%d, want %d", fc.query, out.Total, fc.want)
		}
	}

	// Invalid filters rejected
	for _, bad := range []string{
		"application_status=approved",
		"document_status=hacked",
		"sort_by=password;DROP+TABLE+pmrg.app_users",
		"sort_order=sideways",
		"page=0",
		"page_size=101",
		"registered_from=not-a-date",
		"registered_from=2026-12-10&registered_to=2026-12-01",
	} {
		rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students?"+bad, nil, adminCookies, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid filter %q, got %d", bad, rec.Code)
		}
	}

	// 5. Candidate detail (by enrollmentId and by userId without enrollment) + sensitive field exclusion
	detRec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students/"+app1.ID, nil, hrCookies, nil)
	if detRec.Code != http.StatusOK {
		t.Fatalf("detail by enrollmentId: %d %s", detRec.Code, detRec.Body.String())
	}
	bodyStr := detRec.Body.String()
	for _, forbidden := range []string{"object_key", "pmrg-resumes-private", "auth_subject", "password", "download_url"} {
		if strings.Contains(bodyStr, forbidden) {
			t.Fatalf("sensitive field %q leaked in detail response", forbidden)
		}
	}

	// Candidate without enrollment via /admin/candidates/{userId} AND fallback /admin/students/{userId}
	cand3Det := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/candidates/"+cand3ID, nil, adminCookies, nil)
	if cand3Det.Code != http.StatusOK {
		t.Fatalf("candidate detail without enrollment: %d %s", cand3Det.Code, cand3Det.Body.String())
	}
	cand3Fallback := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students/"+cand3ID, nil, adminCookies, nil)
	if cand3Fallback.Code != http.StatusOK {
		t.Fatalf("candidate detail fallback: %d", cand3Fallback.Code)
	}
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students/not-a-uuid", nil, adminCookies, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 invalid uuid, got %d", rec.Code)
	}
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students/"+uuid.NewString(), nil, adminCookies, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 missing id, got %d", rec.Code)
	}

	// 6. Dashboard stats reconciliation
	statsRec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/students/stats", nil, adminCookies, nil)
	if statsRec.Code != http.StatusOK {
		t.Fatalf("stats failed: %d %s", statsRec.Code, statsRec.Body.String())
	}
	var statsOut struct {
		Summary struct {
			TotalRegisteredCandidates          int64 `json:"total_registered_candidates"`
			VerifiedIdentityCandidates         int64 `json:"verified_identity_candidates"`
			CandidatesWithoutProfile           int64 `json:"candidates_without_profile"`
			CandidatesWithoutApplication       int64 `json:"candidates_without_application"`
			CandidatesWithDraftApplication     int64 `json:"candidates_with_draft_application"`
			CandidatesWithSubmittedApplication int64 `json:"candidates_with_submitted_application"`
			ApplicationsTotal                  int64 `json:"applications_total"`
			ApplicationsDraft                  int64 `json:"applications_draft"`
			ApplicationsSubmitted              int64 `json:"applications_submitted"`
			ApplicationsWithPendingDocScans    int64 `json:"applications_with_pending_document_scans"`
			ApplicationsWithQuarantinedDocs    int64 `json:"applications_with_quarantined_documents"`
			ApplicationsWithCleanDocs          int64 `json:"applications_with_clean_documents"`
		} `json:"summary"`
	}
	_ = json.Unmarshal(statsRec.Body.Bytes(), &statsOut)
	s := statsOut.Summary
	if s.TotalRegisteredCandidates != 4 || s.VerifiedIdentityCandidates != 4 ||
		s.CandidatesWithoutProfile != 1 || s.CandidatesWithoutApplication != 1 ||
		s.CandidatesWithDraftApplication != 2 || s.CandidatesWithSubmittedApplication != 1 ||
		s.ApplicationsTotal != 3 || s.ApplicationsDraft != 2 || s.ApplicationsSubmitted != 1 ||
		s.ApplicationsWithPendingDocScans != 1 || s.ApplicationsWithQuarantinedDocs != 1 || s.ApplicationsWithCleanDocs != 1 {
		t.Fatalf("stats mismatch: %+v", s)
	}

	// 7. Document metadata & download access controls
	metaRec := doJSONReq(t, router, http.MethodGet, "/api/v1/files/"+cleanFileID+"/metadata", nil, hrCookies, nil)
	if metaRec.Code != http.StatusOK {
		t.Fatalf("hr file metadata: %d %s", metaRec.Code, metaRec.Body.String())
	}
	if rec := doJSONReq(t, router, http.MethodGet, "/api/v1/files/"+cleanFileID+"/metadata", nil, cand2Cookies, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for other student accessing file metadata, got %d", rec.Code)
	}
	dlClean := doJSONReq(t, router, http.MethodGet, "/api/v1/files/"+cleanFileID+"/download-url", nil, hrCookies, nil)
	if dlClean.Code != http.StatusOK {
		t.Fatalf("hr clean download url: %d", dlClean.Code)
	}
	dlPending := doJSONReq(t, router, http.MethodGet, "/api/v1/files/"+initOut.FileID+"/download-url", nil, adminCookies, nil)
	if dlPending.Code != http.StatusConflict {
		t.Fatalf("expected 409 for pending scan download, got %d", dlPending.Code)
	}
	dlInfected := doJSONReq(t, router, http.MethodGet, "/api/v1/files/"+infectedFileID+"/download-url", nil, adminCookies, nil)
	if dlInfected.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for infected file download, got %d", dlInfected.Code)
	}

	// 8. Regression invariants: zero seats consumed, audit events recorded
	var totalReserved, totalConfirmed int
	if err := adminConn.QueryRow(ctx, `SELECT COALESCE(SUM(reserved_seats),0), COALESCE(SUM(confirmed_seats),0) FROM pmrg.cohorts`).Scan(&totalReserved, &totalConfirmed); err != nil {
		t.Fatalf("query seats: %v", err)
	}
	if totalReserved != 0 || totalConfirmed != 0 {
		t.Fatalf("expected 0 reserved/confirmed seats, got reserved=%d confirmed=%d", totalReserved, totalConfirmed)
	}
	var auditCount int
	if err := adminConn.QueryRow(ctx, `SELECT count(*) FROM pmrg.audit_logs WHERE action IN ('ADMIN_REGISTRATION_VIEWED', 'FILE_METADATA_VIEWED', 'FILE_DOWNLOAD_SIGNED')`).Scan(&auditCount); err != nil {
		t.Fatalf("query audit_logs: %v", err)
	}
	if auditCount < 3 {
		t.Fatalf("expected >= 3 admin/file audit logs, got %d", auditCount)
	}
	_ = hrUser
}

func uploadResumeHelper(t *testing.T, router http.Handler, cookies []*http.Cookie, hdr map[string]string, filename string, content []byte) string {
	t.Helper()
	initRec := doJSONReq(t, router, http.MethodPost, "/api/v1/files/upload-init", map[string]any{
		"purpose": "resume", "filename": filename, "mime_type": "application/pdf", "size_bytes": len(content),
	}, cookies, hdr)
	if initRec.Code != http.StatusCreated {
		t.Fatalf("upload-init %s: %d %s", filename, initRec.Code, initRec.Body.String())
	}
	var initOut struct {
		FileID          string `json:"file_id"`
		SignedUploadURL string `json:"signed_upload_url"`
	}
	_ = json.Unmarshal(initRec.Body.Bytes(), &initOut)
	if putRec := doRawPut(t, router, initOut.SignedUploadURL, content); putRec.Code != http.StatusOK && putRec.Code != http.StatusNoContent {
		t.Fatalf("raw put %s: %d", filename, putRec.Code)
	}
	if compRec := doJSONReq(t, router, http.MethodPost, "/api/v1/files/"+initOut.FileID+"/complete", map[string]any{}, cookies, hdr); compRec.Code != http.StatusAccepted {
		t.Fatalf("complete %s: %d %s", filename, compRec.Code, compRec.Body.String())
	}
	return initOut.FileID
}

func upgradeToAAL2(t *testing.T, router http.Handler, cookies []*http.Cookie, csrf string) ([]*http.Cookie, string) {
	t.Helper()
	hdr := map[string]string{"X-CSRF-Token": csrf, "Origin": "http://localhost:3000"}
	enrollRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/mfa/enroll", map[string]string{"friendly_name": "totp"}, cookies, hdr)
	if enrollRec.Code != http.StatusOK {
		t.Fatalf("mfa enroll failed: %d %s", enrollRec.Code, enrollRec.Body.String())
	}
	var enrollOut struct {
		FactorID string `json:"factor_id"`
	}
	_ = json.Unmarshal(enrollRec.Body.Bytes(), &enrollOut)
	verifyRec := doJSONReq(t, router, http.MethodPost, "/api/v1/auth/mfa/verify", map[string]string{"factor_id": enrollOut.FactorID, "code": "123456"}, cookies, hdr)
	if verifyRec.Code != http.StatusOK {
		t.Fatalf("mfa verify failed: %d %s", verifyRec.Code, verifyRec.Body.String())
	}
	newCookies := verifyRec.Result().Cookies()
	newCSRF := csrf
	for _, c := range newCookies {
		if c.Name == "pmrg_csrf" {
			newCSRF = c.Value
		}
	}
	return newCookies, newCSRF
}
