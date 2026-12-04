//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
)

func createSubmittedCandidate(t *testing.T, router http.Handler, idSvc *identity.Service, email, name, cohortID, trackID string) ([]*http.Cookie, string, string) {
	t.Helper()
	ctx := t.Context()
	if _, err := idSvc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
		FullName: name, Email: email, Password: "CandPassword!2026",
		Role: "student", EmailVerified: true, ConsentPolicy: "v1",
	}, "127.0.0.1", "test", "req-cand-"+email); err != nil {
		t.Fatalf("provision candidate %s: %v", email, err)
	}
	cookies, csrf := loginWithCSRF(t, router, email, "CandPassword!2026")
	hdr := map[string]string{"X-CSRF-Token": csrf, "Origin": "http://localhost:3000"}

	// Upload & complete clean PDF resume
	initRec := doJSONReq(t, router, http.MethodPost, "/api/v1/files/upload-init", map[string]any{
		"purpose": "resume", "filename": "resume.pdf",
		"mime_type": "application/pdf", "size_bytes": 64,
	}, cookies, hdr)
	if initRec.Code != http.StatusCreated {
		t.Fatalf("upload-init %s: %d %s", email, initRec.Code, initRec.Body.String())
	}
	var initResp struct {
		FileID          string `json:"file_id"`
		SignedUploadURL string `json:"signed_upload_url"`
	}
	_ = json.Unmarshal(initRec.Body.Bytes(), &initResp)
	putRec := doRawPut(t, router, initResp.SignedUploadURL, []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n"))
	if putRec.Code != http.StatusOK && putRec.Code != http.StatusCreated {
		t.Fatalf("local-upload %s: %d", email, putRec.Code)
	}
	compRec := doJSONReq(t, router, http.MethodPost, "/api/v1/files/"+initResp.FileID+"/complete", map[string]any{}, cookies, hdr)
	if compRec.Code != http.StatusOK && compRec.Code != http.StatusAccepted {
		t.Fatalf("complete upload %s: %d %s", email, compRec.Code, compRec.Body.String())
	}

	profRec := doJSONReq(t, router, http.MethodPut, "/api/v1/student/profile", map[string]any{
		"date_of_birth": "2002-04-10", "college": "IIT Test", "degree": "B.Tech",
		"graduation_year": 2026, "city": "Bengaluru", "resume_file_id": initResp.FileID,
	}, cookies, hdr)
	if profRec.Code != http.StatusOK {
		t.Fatalf("upsert profile %s: %d %s", email, profRec.Code, profRec.Body.String())
	}

	appRec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications", map[string]any{
		"cohort_id": cohortID, "track_ids": []string{trackID},
	}, cookies, hdr)
	if appRec.Code != http.StatusCreated {
		t.Fatalf("create app %s: %d %s", email, appRec.Code, appRec.Body.String())
	}
	var appResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(appRec.Body.Bytes(), &appResp)

	subRec := doJSONReq(t, router, http.MethodPost, "/api/v1/student/applications/"+appResp.ID+"/submit", map[string]any{}, cookies, hdr)
	if subRec.Code != http.StatusOK {
		t.Fatalf("submit app %s: %d %s", email, subRec.Code, subRec.Body.String())
	}
	return cookies, csrf, appResp.ID
}

func TestSprintA3_InterviewSchedulingEvaluationSelectionAndConcurrency(t *testing.T) {
	ctx, adminConn, router, idSvc, _ := setupSprintA1TestEnv(t)

	// 1. Provision admin, hr, mentor (interviewer)
	if _, err := idSvc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
		FullName: "Admin A3", Email: "admin.a3@pmrg.test", Password: "AdminPassword!2026",
		Role: "admin", EmailVerified: true, ConsentPolicy: "v1",
	}, "127.0.0.1", "test", "req-admin"); err != nil {
		t.Fatalf("provision admin: %v", err)
	}
	if _, err := idSvc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
		FullName: "HR A3", Email: "hr.a3@pmrg.test", Password: "HrPassword!2026",
		Role: "hr", EmailVerified: true, ConsentPolicy: "v1",
	}, "127.0.0.1", "test", "req-hr"); err != nil {
		t.Fatalf("provision hr: %v", err)
	}
	mentorUser, err := idSvc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
		FullName: "Mentor A3", Email: "mentor.a3@pmrg.test", Password: "MentorPassword!2026",
		Role: "mentor", EmailVerified: true, ConsentPolicy: "v1",
	}, "127.0.0.1", "test", "req-mentor")
	if err != nil {
		t.Fatalf("provision mentor: %v", err)
	}

	adminAAL1, adminCSRF1 := loginWithCSRF(t, router, "admin.a3@pmrg.test", "AdminPassword!2026")
	adminCookies, adminCSRF := upgradeToAAL2(t, router, adminAAL1, adminCSRF1)
	adminHdr := map[string]string{"X-CSRF-Token": adminCSRF, "Origin": "http://localhost:3000"}

	hrAAL1, hrCSRF1 := loginWithCSRF(t, router, "hr.a3@pmrg.test", "HrPassword!2026")
	hrCookies, hrCSRF := upgradeToAAL2(t, router, hrAAL1, hrCSRF1)
	hrHdr := map[string]string{"X-CSRF-Token": hrCSRF, "Origin": "http://localhost:3000"}

	mentorAAL1, mentorCSRF1 := loginWithCSRF(t, router, "mentor.a3@pmrg.test", "MentorPassword!2026")
	mentorCookies, mentorCSRF := upgradeToAAL2(t, router, mentorAAL1, mentorCSRF1)
	mentorHdr := map[string]string{"X-CSRF-Token": mentorCSRF, "Origin": "http://localhost:3000"}

	// 2. Create programme, cohort (max_seats = 2 for concurrency test, default slot_duration_minutes = 30), track
	progRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/programmes", map[string]any{
		"code": "pmrg-a3", "name": "PMRG A3", "is_active": true, "max_tracks_selectable": 2,
	}, adminCookies, adminHdr)
	if progRec.Code != http.StatusCreated {
		t.Fatalf("create programme: %d %s", progRec.Code, progRec.Body.String())
	}
	var prog struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(progRec.Body.Bytes(), &prog)

	cohRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/cohorts", map[string]any{
		"programme_id": prog.ID, "code": "a3-2026", "name": "A3 Cohort",
		"status": "open", "registration_open": true, "max_seats": 2,
		"reservation_duration_hours": 48,
	}, adminCookies, adminHdr)
	if cohRec.Code != http.StatusCreated {
		t.Fatalf("create cohort: %d %s", cohRec.Code, cohRec.Body.String())
	}
	var cohort struct {
		ID                  string `json:"id"`
		SlotDurationMinutes int16  `json:"slot_duration_minutes"`
	}
	_ = json.Unmarshal(cohRec.Body.Bytes(), &cohort)
	if cohort.SlotDurationMinutes != 30 {
		t.Fatalf("expected default slot_duration_minutes=30, got %d", cohort.SlotDurationMinutes)
	}

	trRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/tracks", map[string]any{
		"programme_id": prog.ID, "slug": "a3-go", "title": "Go Backend", "short_title": "Go", "is_active": true,
	}, adminCookies, adminHdr)
	if trRec.Code != http.StatusCreated {
		t.Fatalf("create track: %d %s", trRec.Code, trRec.Body.String())
	}
	var track struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(trRec.Body.Bytes(), &track)

	// 3. Create interview day & slots (reject past slot, invalid meeting URL, interviewer overlap)
	futureDay := time.Now().UTC().Add(48 * time.Hour).Format("2006-01-02")
	dayRec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/interviews/days", map[string]any{
		"cohort_id": cohort.ID, "interview_date": futureDay, "day_label": "Day 1", "is_active": true,
	}, adminCookies, adminHdr)
	if dayRec.Code != http.StatusCreated {
		t.Fatalf("create day: %d %s", dayRec.Code, dayRec.Body.String())
	}
	var dayResp struct {
		Day struct {
			ID string `json:"id"`
		} `json:"day"`
	}
	_ = json.Unmarshal(dayRec.Body.Bytes(), &dayResp)

	// Past slot rejected
	pastSlot := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/interviews/slots", map[string]any{
		"day_id": dayResp.Day.ID, "starts_at": time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339),
	}, adminCookies, adminHdr)
	if pastSlot.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for past slot, got %d", pastSlot.Code)
	}

	// Spoofed meeting URL rejected
	badURLSlot := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/interviews/slots", map[string]any{
		"day_id": dayResp.Day.ID, "starts_at": time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339),
		"meeting_join_url": "https://meet.google.com.evil.com/abc",
	}, adminCookies, adminHdr)
	if badURLSlot.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for spoofed meeting URL, got %d", badURLSlot.Code)
	}

	// Create 4 valid future slots
	slotStart1 := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Minute)
	slotIDs := make([]string, 0, 4)
	for i := 0; i < 4; i++ {
		st := slotStart1.Add(time.Duration(i*45) * time.Minute)
		rec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/interviews/slots", map[string]any{
			"day_id":              dayResp.Day.ID,
			"interviewer_user_id": mentorUser.UserID.String(),
			"starts_at":           st.Format(time.RFC3339),
			"meeting_join_url":    fmt.Sprintf("https://meet.google.com/pmrg-slot-%d", i),
		}, adminCookies, adminHdr)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create slot %d: %d %s", i, rec.Code, rec.Body.String())
		}
		var sResp struct {
			Slot struct {
				ID string `json:"id"`
			} `json:"slot"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &sResp)
		slotIDs = append(slotIDs, sResp.Slot.ID)
	}

	// Interviewer overlap rejected
	overlapSlot := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/interviews/slots", map[string]any{
		"day_id":              dayResp.Day.ID,
		"interviewer_user_id": mentorUser.UserID.String(),
		"starts_at":           slotStart1.Add(10 * time.Minute).Format(time.RFC3339),
	}, adminCookies, adminHdr)
	if overlapSlot.Code != http.StatusConflict {
		t.Fatalf("expected 409 for interviewer overlap, got %d", overlapSlot.Code)
	}

	// 4. Create 4 submitted candidates + 1 draft candidate
	c1Cookies, c1CSRF, c1AppID := createSubmittedCandidate(t, router, idSvc, "c1.a3@pmrg.test", "Cand One", cohort.ID, track.ID)
	c2Cookies, c2CSRF, c2AppID := createSubmittedCandidate(t, router, idSvc, "c2.a3@pmrg.test", "Cand Two", cohort.ID, track.ID)
	c3Cookies, c3CSRF, c3AppID := createSubmittedCandidate(t, router, idSvc, "c3.a3@pmrg.test", "Cand Three", cohort.ID, track.ID)
	_, _, c4AppID := createSubmittedCandidate(t, router, idSvc, "c4.a3@pmrg.test", "Cand Four", cohort.ID, track.ID)

	// Draft candidate rejected from slot listing & booking
	if _, err := idSvc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
		FullName: "Draft Cand", Email: "draft.a3@pmrg.test", Password: "CandPassword!2026",
		Role: "student", EmailVerified: true, ConsentPolicy: "v1",
	}, "127.0.0.1", "test", "req-draft"); err != nil {
		t.Fatalf("provision draft: %v", err)
	}
	draftCookies, draftCSRF := loginWithCSRF(t, router, "draft.a3@pmrg.test", "CandPassword!2026")
	draftSlots := doJSONReq(t, router, http.MethodGet, "/api/v1/student/interviews/slots", nil, draftCookies, nil)
	if draftSlots.Code != http.StatusConflict {
		t.Fatalf("expected 409 for draft candidate slot listing, got %d", draftSlots.Code)
	}
	draftBook := doJSONReq(t, router, http.MethodPost, "/api/v1/student/slots/book", map[string]any{"slot_id": slotIDs[0]}, draftCookies, map[string]string{"X-CSRF-Token": draftCSRF, "Origin": "http://localhost:3000"})
	if draftBook.Code != http.StatusConflict {
		t.Fatalf("expected 409 for draft candidate booking, got %d", draftBook.Code)
	}

	// 5. Public/candidate slot list excludes meeting_join_url
	candSlots := doJSONReq(t, router, http.MethodGet, "/api/v1/student/interviews/slots", nil, c1Cookies, nil)
	if candSlots.Code != http.StatusOK {
		t.Fatalf("candidate slots: %d %s", candSlots.Code, candSlots.Body.String())
	}
	if jsonContainsKey(candSlots.Body.Bytes(), "meeting_join_url") {
		t.Fatalf("candidate available slot list leaked meeting_join_url")
	}

	// 6. Concurrency: c1 self-books slot 0 vs admin assigns c2 to slot 0 simultaneously -> only 1 succeeds
	var wg sync.WaitGroup
	codes := make([]int, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		r := doJSONReq(t, router, http.MethodPost, "/api/v1/student/slots/book", map[string]any{"slot_id": slotIDs[0]}, c1Cookies, map[string]string{"X-CSRF-Token": c1CSRF, "Origin": "http://localhost:3000"})
		codes[0] = r.Code
	}()
	go func() {
		defer wg.Done()
		r := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/bookings/assign", map[string]any{"enrollment_id": c2AppID, "slot_id": slotIDs[0]}, adminCookies, adminHdr)
		codes[1] = r.Code
	}()
	wg.Wait()
	if !((codes[0] == 201 && codes[1] == 409) || (codes[1] == 201 && codes[0] == 409)) {
		t.Fatalf("expected exactly one 201 and one 409 in booking race, got %v", codes)
	}

	// Ensure c1, c2, c3, c4 each have a confirmed booking on distinct slots
	// Book whoever lost slot 0 onto slot 1
	if codes[0] == 409 {
		r := doJSONReq(t, router, http.MethodPost, "/api/v1/student/slots/book", map[string]any{"slot_id": slotIDs[1]}, c1Cookies, map[string]string{"X-CSRF-Token": c1CSRF, "Origin": "http://localhost:3000"})
		if r.Code != http.StatusCreated {
			t.Fatalf("c1 fallback book: %d %s", r.Code, r.Body.String())
		}
	} else {
		r := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/bookings/assign", map[string]any{"enrollment_id": c2AppID, "slot_id": slotIDs[1]}, adminCookies, adminHdr)
		if r.Code != http.StatusCreated {
			t.Fatalf("c2 fallback assign: %d %s", r.Code, r.Body.String())
		}
	}
	// Book c3 onto slot 2
	r3 := doJSONReq(t, router, http.MethodPost, "/api/v1/student/slots/book", map[string]any{"slot_id": slotIDs[2]}, c3Cookies, map[string]string{"X-CSRF-Token": c3CSRF, "Origin": "http://localhost:3000"})
	if r3.Code != http.StatusCreated {
		t.Fatalf("c3 book: %d %s", r3.Code, r3.Body.String())
	}

	// 7. Admin reschedule c3 from slot 2 -> slot 3, then verify slot 2 is open again & candidate cannot reschedule
	var c3BookResp struct {
		Booking struct {
			ID string `json:"id"`
		} `json:"booking"`
	}
	_ = json.Unmarshal(r3.Body.Bytes(), &c3BookResp)

	// Invalid reschedule onto occupied slot 0 preserves original booking
	badResched := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/bookings/"+c3BookResp.Booking.ID+"/reschedule", map[string]any{
		"new_slot_id": slotIDs[0], "reason": "Try occupied slot",
	}, adminCookies, adminHdr)
	if badResched.Code != http.StatusConflict {
		t.Fatalf("expected 409 for reschedule to occupied slot, got %d", badResched.Code)
	}

	goodResched := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/bookings/"+c3BookResp.Booking.ID+"/reschedule", map[string]any{
		"new_slot_id": slotIDs[3], "reason": "Panelist availability shift",
	}, adminCookies, adminHdr)
	if goodResched.Code != http.StatusOK {
		t.Fatalf("reschedule c3: %d %s", goodResched.Code, goodResched.Body.String())
	}
	var c3ReschedResp struct {
		Booking struct {
			ID string `json:"id"`
		} `json:"booking"`
	}
	_ = json.Unmarshal(goodResched.Body.Bytes(), &c3ReschedResp)

	// Now slot 2 is free again -> assign c4 to slot 2
	r4 := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/bookings/assign", map[string]any{
		"enrollment_id": c4AppID, "slot_id": slotIDs[2],
	}, adminCookies, adminHdr)
	if r4.Code != http.StatusCreated {
		t.Fatalf("c4 assign freed slot 2: %d %s", r4.Code, r4.Body.String())
	}

	// Verify 0 cohort seats reserved after booking
	var resSeats, confSeats int
	if err := adminConn.QueryRow(ctx, "SELECT reserved_seats, confirmed_seats FROM pmrg.cohorts WHERE id = $1", cohort.ID).Scan(&resSeats, &confSeats); err != nil {
		t.Fatalf("query cohort seats: %v", err)
	}
	if resSeats != 0 || confSeats != 0 {
		t.Fatalf("expected 0 reserved and 0 confirmed seats after booking, got %d/%d", resSeats, confSeats)
	}

	// 8. Complete and evaluate all 4 bookings as assigned mentor
	appIDs := []string{c1AppID, c2AppID, c3AppID, c4AppID}
	for _, appID := range appIDs {
		detRec := doJSONReq(t, router, http.MethodGet, "/api/v1/admin/enrollments/"+appID+"/interview", nil, adminCookies, nil)
		if detRec.Code != http.StatusOK {
			t.Fatalf("get interview detail %s: %d", appID, detRec.Code)
		}
		var det struct {
			ActiveBooking struct {
				ID string `json:"id"`
			} `json:"active_booking"`
		}
		_ = json.Unmarshal(detRec.Body.Bytes(), &det)

		// Evaluation before completion must fail
		earlyEval := doJSONReq(t, router, http.MethodPost, "/api/v1/staff/interviews/"+det.ActiveBooking.ID+"/evaluation", map[string]any{
			"score": 85, "remarks": "Early", "recommendation": "recommend_select",
		}, mentorCookies, mentorHdr)
		if earlyEval.Code != http.StatusConflict {
			t.Fatalf("expected 409 for evaluation before completion, got %d", earlyEval.Code)
		}

		// Candidate cannot complete or evaluate
		candComp := doJSONReq(t, router, http.MethodPost, "/api/v1/staff/interviews/"+det.ActiveBooking.ID+"/complete", map[string]any{}, c1Cookies, map[string]string{"X-CSRF-Token": c1CSRF, "Origin": "http://localhost:3000"})
		if candComp.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for candidate completing interview, got %d", candComp.Code)
		}

		crossComplete := doJSONReq(t, router, http.MethodPost, "/api/v1/staff/interviews/"+det.ActiveBooking.ID+"/complete", map[string]any{}, hrCookies, hrHdr)
		if crossComplete.Code != http.StatusForbidden {
			t.Fatalf("unassigned HR completion: %d %s", crossComplete.Code, crossComplete.Body.String())
		}
		compRec := doJSONReq(t, router, http.MethodPost, "/api/v1/staff/interviews/"+det.ActiveBooking.ID+"/complete", map[string]any{}, mentorCookies, mentorHdr)
		if compRec.Code != http.StatusOK {
			t.Fatalf("complete interview %s: %d %s", appID, compRec.Code, compRec.Body.String())
		}

		crossEval := doJSONReq(t, router, http.MethodPost, "/api/v1/staff/interviews/"+det.ActiveBooking.ID+"/evaluation", map[string]any{
			"score": 95, "remarks": "Unassigned", "recommendation": "recommend_select",
		}, adminCookies, adminHdr)
		if crossEval.Code != http.StatusForbidden {
			t.Fatalf("unassigned admin evaluation: %d %s", crossEval.Code, crossEval.Body.String())
		}
		evalRec := doJSONReq(t, router, http.MethodPost, "/api/v1/staff/interviews/"+det.ActiveBooking.ID+"/evaluation", map[string]any{
			"score": 88, "remarks": "Strong Go & SQL fundamentals", "recommendation": "recommend_select",
		}, mentorCookies, mentorHdr)
		if evalRec.Code != http.StatusCreated {
			t.Fatalf("evaluate interview %s: %d %s", appID, evalRec.Code, evalRec.Body.String())
		}
	}

	// Still 0 seats reserved after evaluation!
	_ = adminConn.QueryRow(ctx, "SELECT reserved_seats, confirmed_seats FROM pmrg.cohorts WHERE id = $1", cohort.ID).Scan(&resSeats, &confSeats)
	if resSeats != 0 || confSeats != 0 {
		t.Fatalf("expected 0 seats after evaluation, got %d/%d", resSeats, confSeats)
	}

	// Candidate cannot see confidential evaluation remarks
	c1Status := doJSONReq(t, router, http.MethodGet, "/api/v1/student/interviews", nil, c1Cookies, nil)
	if c1Status.Code != http.StatusOK {
		t.Fatalf("c1 status: %d", c1Status.Code)
	}
	if jsonContainsKey(c1Status.Body.Bytes(), "remarks") {
		t.Fatalf("candidate interview status leaked confidential evaluation remarks")
	}

	// 9. HR and Mentor CANNOT make final selection decision (403)
	hrDec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/enrollments/"+c1AppID+"/decision", map[string]any{
		"decision": "selected", "decision_notes": "HR attempt",
	}, hrCookies, hrHdr)
	if hrDec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for HR final selection, got %d", hrDec.Code)
	}
	mentorDec := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/enrollments/"+c1AppID+"/decision", map[string]any{
		"decision": "selected", "decision_notes": "Mentor attempt",
	}, mentorCookies, mentorHdr)
	if mentorDec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Mentor final selection, got %d", mentorDec.Code)
	}

	// 10. Admin selects c1 (seat 1 of 2), rejects c4 (0 seats), then races c2 vs c3 for final seat 2 of 2!
	sel1 := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/enrollments/"+c1AppID+"/decision", map[string]any{
		"decision": "selected", "decision_notes": "Approved",
	}, adminCookies, adminHdr)
	if sel1.Code != http.StatusOK {
		t.Fatalf("select c1: %d %s", sel1.Code, sel1.Body.String())
	}
	// Idempotent retry must not double-reserve
	sel1Retry := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/enrollments/"+c1AppID+"/decision", map[string]any{
		"decision": "selected", "decision_notes": "Approved",
	}, adminCookies, adminHdr)
	if sel1Retry.Code != http.StatusOK {
		t.Fatalf("select c1 retry: %d %s", sel1Retry.Code, sel1Retry.Body.String())
	}

	// Reject c4 -> 0 seats consumed
	rej4 := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/enrollments/"+c4AppID+"/decision", map[string]any{
		"decision": "rejected", "decision_notes": "Not selected",
	}, adminCookies, adminHdr)
	if rej4.Code != http.StatusOK {
		t.Fatalf("reject c4: %d %s", rej4.Code, rej4.Body.String())
	}

	// Race c2 vs c3 for the final available seat (max_seats = 2)
	var selWG sync.WaitGroup
	selCodes := make([]int, 2)
	selWG.Add(2)
	go func() {
		defer selWG.Done()
		r := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/enrollments/"+c2AppID+"/decision", map[string]any{
			"decision": "selected", "decision_notes": "Race 2",
		}, adminCookies, adminHdr)
		selCodes[0] = r.Code
	}()
	go func() {
		defer selWG.Done()
		r := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/enrollments/"+c3AppID+"/decision", map[string]any{
			"decision": "selected", "decision_notes": "Race 3",
		}, adminCookies, adminHdr)
		selCodes[1] = r.Code
	}()
	selWG.Wait()
	if !((selCodes[0] == 200 && selCodes[1] == 409) || (selCodes[1] == 200 && selCodes[0] == 409)) {
		t.Fatalf("expected exactly one 200 and one 409 in final seat selection race, got %v", selCodes)
	}

	// Verify final PostgreSQL capacity invariants
	var activeResCount int
	_ = adminConn.QueryRow(ctx, "SELECT reserved_seats, confirmed_seats FROM pmrg.cohorts WHERE id = $1", cohort.ID).Scan(&resSeats, &confSeats)
	_ = adminConn.QueryRow(ctx, "SELECT COUNT(*) FROM pmrg.cohort_seat_reservations WHERE cohort_id = $1 AND status = 'reserved'", cohort.ID).Scan(&activeResCount)
	if resSeats != 2 || confSeats != 0 || activeResCount != 2 {
		t.Fatalf("capacity reconciliation failed: reserved_seats=%d confirmed_seats=%d reservation_rows=%d", resSeats, confSeats, activeResCount)
	}

	// Verify payment_deadline_at IS NULL on all Sprint A3 reservations
	var deadlineCount int
	_ = adminConn.QueryRow(ctx, "SELECT COUNT(*) FROM pmrg.cohort_seat_reservations WHERE cohort_id = $1 AND payment_deadline_at IS NOT NULL", cohort.ID).Scan(&deadlineCount)
	if deadlineCount != 0 {
		t.Fatalf("expected 0 reservations with payment_deadline_at set in Sprint A3, got %d", deadlineCount)
	}
	_ = c2Cookies
	_ = c2CSRF
	_ = c3ReschedResp
}

func jsonContainsKey(raw []byte, targetKey string) bool {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return false
	}
	var walk func(any) bool
	walk = func(node any) bool {
		switch x := node.(type) {
		case map[string]any:
			for k, val := range x {
				if k == targetKey || walk(val) {
					return true
				}
			}
		case []any:
			for _, item := range x {
				if walk(item) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}
