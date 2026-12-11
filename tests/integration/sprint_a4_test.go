//go:build integration

package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
)

func TestSprintA4_PaymentsAdmissionAndSyntheticRefund(t *testing.T) {
	control := strings.Repeat("fixture-", 5)
	ctx, conn, router, idSvc, _ := setupSprintA1TestEnv(t, config.PaymentConfig{
		Provider: "local_mock", MockControl: control, ReceiptIssuer: "PMRG Solution",
		SyntheticRefunds: true, MaximumPaise: 999999,
	})
	provision := func(email, role string) string {
		t.Helper()
		u, err := idSvc.ProvisionIdentity(ctx, identity.ProvisionIdentityRequest{
			FullName: "A4 Synthetic " + role, Email: email, Password: "SyntheticA4Password!2026",
			Role: role, EmailVerified: true, ConsentPolicy: "v1",
		}, "127.0.0.1", "test", "a4-provision")
		if err != nil {
			t.Fatal(err)
		}
		return u.UserID.String()
	}
	adminID := provision("a4-admin@pmrg.test", "admin")
	provision("a4-hr@pmrg.test", "hr")
	login := func(email string, mfa bool) ([]*http.Cookie, map[string]string) {
		t.Helper()
		cookies, csrf := loginWithCSRF(t, router, email, "SyntheticA4Password!2026")
		if mfa {
			cookies, csrf = upgradeToAAL2(t, router, cookies, csrf)
		}
		return cookies, map[string]string{"Origin": "http://localhost:3000", "X-CSRF-Token": csrf}
	}
	admin, adminHeaders := login("a4-admin@pmrg.test", true)
	aal1, aal1Headers := login("a4-admin@pmrg.test", false)
	hr, hrHeaders := login("a4-hr@pmrg.test", true)
	require := func(t *testing.T, r *httptest.ResponseRecorder, status int) {
		t.Helper()
		if r.Code != status {
			t.Fatalf("status=%d, want %d, response=%s", r.Code, status, r.Body.String())
		}
	}
	read := func(t *testing.T, rec *httptest.ResponseRecorder, dest any) {
		t.Helper()
		if err := json.Unmarshal(rec.Body.Bytes(), dest); err != nil {
			t.Fatal(err)
		}
	}
	var programme, cohort, track string
	if err := conn.QueryRow(ctx, `INSERT INTO pmrg.programmes (code,name,max_tracks_selectable) VALUES ('a4-test','A4 Payment Test',1) RETURNING id`).Scan(&programme); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `INSERT INTO pmrg.cohorts (programme_id,code,name,status,registration_open,max_seats,reservation_duration_hours)
		VALUES ($1,'a4-test-cohort','A4 Cohort','open',true,3,24) RETURNING id`, programme).Scan(&cohort); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `INSERT INTO pmrg.tracks (programme_id,slug,title,short_title)
		VALUES ($1,'a4-track','A4 Track','A4') RETURNING id`, programme).Scan(&track); err != nil {
		t.Fatal(err)
	}

	candidate := func(email string) ([]*http.Cookie, map[string]string, string) {
		t.Helper()
		cookies, csrf, id := createSubmittedCandidate(t, router, idSvc, email, "A4 Test Candidate", cohort, track)
		return cookies, map[string]string{"Origin": "http://localhost:3000", "X-CSRF-Token": csrf, "X-PMRG-Mock-Control": control}, id
	}
	student, studentHeaders, enrollment := candidate("a4-student@pmrg.test")
	lateStudent, lateHeaders, lateEnrollment := candidate("a4-late@pmrg.test")
	rejectedStudent, rejectedHeaders, rejectedEnrollment := candidate("a4-rejected@pmrg.test")
	selection := func(id, decision string, slot int) {
		t.Helper()
		_, err := conn.Exec(ctx, `
			WITH d AS (
				INSERT INTO pmrg.interview_days (cohort_id,interview_date,day_label)
				VALUES ($1,current_date,'Payment test interview')
				ON CONFLICT (cohort_id,interview_date) DO UPDATE SET day_label = excluded.day_label RETURNING id
			), s AS (
				INSERT INTO pmrg.interview_slots (day_id,starts_at,ends_at,duration_minutes,booked_count)
				SELECT id,date_trunc('day',now())+$4::int*interval '1 hour',date_trunc('day',now())+$4::int*interval '1 hour'+interval '30 minutes',30,1 FROM d
				RETURNING id
			), b AS (
				INSERT INTO pmrg.interview_bookings (enrollment_id,slot_id,interviewer_user_id,status,completed_at)
				SELECT $2,id,$3,'completed',now() FROM s RETURNING id
			)
			INSERT INTO pmrg.interview_evaluations (booking_id,enrollment_id,evaluator_user_id,score,remarks,recommendation)
			SELECT id,$2,$3,90,'Synthetic A4 fixture','recommend_select' FROM b`, cohort, id, adminID, slot)
		if err != nil {
			t.Fatal(err)
		}
		r := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/enrollments/"+id+"/decision",
			map[string]string{"decision": decision}, admin, adminHeaders)
		require(t, r, http.StatusOK)
	}
	selection(enrollment, "selected", 1)
	selection(lateEnrollment, "selected", 2)
	selection(rejectedEnrollment, "rejected", 3)

	stuURL, adminURL := "/api/v1/student/payments/"+enrollment, "/api/v1/admin/payments/"+enrollment
	feeURL := "/api/v1/admin/programmes/" + programme + "/payment-fees"
	var deadline string
	t.Run("eligibility_activation_and_snapshot", func(t *testing.T) {
		status := doJSONReq(t, router, http.MethodGet, stuURL, nil, student, nil)
		require(t, status, http.StatusOK)
		if strings.Contains(status.Body.String(), "amount_paise") || !strings.Contains(status.Body.String(), "fee_missing") {
			t.Fatalf("missing-fee response = %s", status.Body.String())
		}
		require(t, doJSONReq(t, router, http.MethodPost, adminURL+"/activate", nil, admin, adminHeaders), http.StatusConflict)
		require(t, doJSONReq(t, router, http.MethodPost, "/api/v1/student/payments/"+rejectedEnrollment+"/checkout", nil, rejectedStudent, rejectedHeaders), http.StatusConflict)
		require(t, doJSONReq(t, router, http.MethodGet, stuURL, nil, lateStudent, nil), http.StatusNotFound)

		fee := map[string]any{"amount_paise": 12345, "currency": "INR", "active": true}
		require(t, doJSONReq(t, router, http.MethodPut, feeURL, fee, hr, hrHeaders), http.StatusForbidden)
		require(t, doJSONReq(t, router, http.MethodPut, feeURL, fee, aal1, aal1Headers), http.StatusForbidden)
		require(t, doJSONReq(t, router, http.MethodPut, feeURL, fee, admin, nil), http.StatusForbidden)
		require(t, doJSONReq(t, router, http.MethodPut, feeURL, map[string]any{"amount_paise": 99, "currency": "INR", "active": true}, admin, adminHeaders), http.StatusBadRequest)
		require(t, doJSONReq(t, router, http.MethodPut, feeURL, fee, admin, adminHeaders), http.StatusOK)
		var first, second struct {
			Deadline   string `json:"deadline_at"`
			BaseAmount int64  `json:"base_amount_paise"`
			GstRateBps int32  `json:"gst_rate_bps"`
			GstAmount  int64  `json:"gst_amount_paise"`
			Amount     int64  `json:"amount_paise"`
		}
		res := doJSONReq(t, router, http.MethodPost, adminURL+"/activate", nil, admin, adminHeaders)
		require(t, res, http.StatusOK)
		read(t, res, &first)
		fee["amount_paise"] = 67890
		require(t, doJSONReq(t, router, http.MethodPut, feeURL, fee, admin, adminHeaders), http.StatusOK)
		res = doJSONReq(t, router, http.MethodPost, adminURL+"/activate", nil, admin, adminHeaders)
		require(t, res, http.StatusOK)
		read(t, res, &second)
		if first.Deadline == "" || first != second || second.BaseAmount != 12345 || second.GstRateBps != 1800 || second.GstAmount != 2222 || second.Amount != 14567 {
			t.Fatalf("unstable fee or deadline: %#v %#v", first, second)
		}
		deadline = first.Deadline
		require(t, doJSONReq(t, router, http.MethodGet, "/api/v1/admin/payments?status=unpaid", nil, hr, nil), http.StatusForbidden)
	})
	if deadline == "" {
		t.FailNow()
	}

	var order, payment, receipt string
	t.Run("concurrent_checkout_reconciliation_and_receipt", func(t *testing.T) {
		require(t, doJSONReq(t, router, http.MethodPost, stuURL+"/checkout", map[string]any{"amount_paise": 1}, student, studentHeaders), http.StatusBadRequest)
		var wg sync.WaitGroup
		responses := make([]*httptest.ResponseRecorder, 4)
		for i := range responses {
			wg.Go(func() {
				responses[i] = doJSONReq(t, router, http.MethodPost, stuURL+"/checkout", nil, student, studentHeaders)
			})
		}
		wg.Wait()
		for _, result := range responses {
			if result.Code == http.StatusConflict {
				continue
			}
			require(t, result, http.StatusOK)
			var c struct {
				Order string `json:"order_id"`
			}
			read(t, result, &c)
			if order != "" && order != c.Order {
				t.Fatal("duplicate merchant order")
			}
			order = c.Order
		}
		if order == "" {
			t.Fatal("no checkout succeeded")
		}
		var orderCount, providerCount int
		if err := conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM pmrg.payment_orders),
			(SELECT count(*) FROM pmrg.payment_mock_evidence WHERE kind='order')`).Scan(&orderCount, &providerCount); err != nil || orderCount != 1 || providerCount != 1 {
			t.Fatalf("orders=%d provider_orders=%d err=%v", orderCount, providerCount, err)
		}
		// The provider committed the original order, but the API did not save its response.
		if _, err := conn.Exec(ctx, `UPDATE pmrg.payment_orders SET state='creating', provider_order_id=NULL
			WHERE id=$1`, order); err != nil {
			t.Fatal(err)
		}
		recovered := doJSONReq(t, router, http.MethodPost, stuURL+"/checkout", nil, student, studentHeaders)
		require(t, recovered, http.StatusOK)
		if !strings.Contains(recovered.Body.String(), order) {
			t.Fatal("ambiguous create allocated a replacement order")
		}
		mock := map[string]string{"order_id": order, "attempt_id": uuid.NewString(), "scenario": "failed"}
		require(t, doJSONReq(t, router, http.MethodPost, stuURL+"/mock-checkout", mock, student, nil), http.StatusForbidden)
		require(t, doJSONReq(t, router, http.MethodPost, stuURL+"/mock-checkout", mock, student, studentHeaders), http.StatusOK)
		var reserved, confirmed int
		if err := conn.QueryRow(ctx, "SELECT reserved_seats,confirmed_seats FROM pmrg.cohorts WHERE id=$1", cohort).Scan(&reserved, &confirmed); err != nil || reserved != 2 || confirmed != 0 {
			t.Fatalf("failed attempt changed capacity: %d %d %v", reserved, confirmed, err)
		}
		retry := doJSONReq(t, router, http.MethodPost, stuURL+"/checkout", nil, student, studentHeaders)
		require(t, retry, http.StatusOK)
		if !strings.Contains(retry.Body.String(), order) {
			t.Fatal("retry did not reuse the payable order")
		}
		mock["attempt_id"], mock["scenario"] = uuid.NewString(), "success"
		responses = make([]*httptest.ResponseRecorder, 3)
		wg.Go(func() {
			responses[0] = doJSONReq(t, router, http.MethodPost, stuURL+"/mock-checkout", mock, student, studentHeaders)
		})
		wg.Go(func() {
			responses[1] = doJSONReq(t, router, http.MethodPost, stuURL+"/mock-checkout", mock, student, studentHeaders)
		})
		wg.Go(func() {
			responses[2] = doJSONReq(t, router, http.MethodPost, adminURL+"/reconcile",
				map[string]string{"order_id": order, "reason": "Concurrency check"}, admin, adminHeaders)
		})
		wg.Wait()
		for _, result := range responses {
			require(t, result, http.StatusOK)
		}
		if err := conn.QueryRow(ctx, `SELECT a.id,r.id FROM pmrg.payment_attempts a
			JOIN pmrg.payment_receipts r ON r.attempt_id=a.id WHERE a.status='SUCCESS'`).Scan(&payment, &receipt); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRow(ctx, "SELECT reserved_seats,confirmed_seats FROM pmrg.cohorts WHERE id=$1", cohort).Scan(&reserved, &confirmed); err != nil || reserved != 1 || confirmed != 1 {
			t.Fatalf("verified capacity=%d,%d %v", reserved, confirmed, err)
		}
		require(t, doJSONReq(t, router, http.MethodPost, stuURL+"/checkout", nil, student, studentHeaders), http.StatusConflict)
		receiptURL := "/api/v1/student/payments/receipts/" + receipt
		require(t, doJSONReq(t, router, http.MethodGet, receiptURL, nil, lateStudent, nil), http.StatusNotFound)
		pdf := doJSONReq(t, router, http.MethodGet, receiptURL, nil, student, nil)
		require(t, pdf, http.StatusOK)
		if pdf.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(pdf.Body.String(), "%PDF-") {
			t.Fatal("unprotected or invalid receipt")
		}
	})
	if payment == "" {
		t.FailNow()
	}

	t.Run("concurrent_refund_balance_and_verified_outcome", func(t *testing.T) {
		body := map[string]any{"attempt_id": payment, "amount_paise": 14567, "reason": "Synthetic full refund"}
		require(t, doJSONReq(t, router, http.MethodPost, adminURL+"/refunds", body, hr, hrHeaders), http.StatusForbidden)
		var wg sync.WaitGroup
		refunds := make([]*httptest.ResponseRecorder, 2)
		for i := range refunds {
			wg.Go(func() {
				refunds[i] = doJSONReq(t, router, http.MethodPost, adminURL+"/refunds", body, admin, adminHeaders)
			})
		}
		wg.Wait()
		var refund string
		for _, result := range refunds {
			if result.Code == http.StatusConflict {
				continue
			}
			require(t, result, http.StatusOK)
			var response struct {
				ID string `json:"id"`
			}
			read(t, result, &response)
			if refund != "" {
				t.Fatal("allocated more than total paid")
			}
			refund = response.ID
		}
		if refund == "" {
			t.Fatal("no refund was recorded")
		}
		path := "/api/v1/admin/payments/refunds/" + refund
		require(t, doJSONReq(t, router, http.MethodPost, path+"/execute", nil, admin, adminHeaders), http.StatusConflict)
		require(t, doJSONReq(t, router, http.MethodPost, path+"/approve", nil, admin, adminHeaders), http.StatusOK)
		require(t, doJSONReq(t, router, http.MethodPost, path+"/approve", nil, admin, adminHeaders), http.StatusConflict)
		require(t, doJSONReq(t, router, http.MethodPost, path+"/execute", nil, admin, adminHeaders), http.StatusOK)
		require(t, doJSONReq(t, router, http.MethodPost, path+"/execute", nil, admin, adminHeaders), http.StatusOK)
		headers := map[string]string{"Origin": "http://localhost:3000", "X-CSRF-Token": adminHeaders["X-CSRF-Token"], "X-PMRG-Mock-Control": control}
		for range 2 {
			require(t, doJSONReq(t, router, http.MethodPost, path+"/mock-outcome", map[string]string{"state": "SUCCESS"}, admin, headers), http.StatusOK)
		}
		var actual, reserved string
		if err := conn.QueryRow(ctx, `SELECT f.state,r.status FROM pmrg.payment_refunds f CROSS JOIN pmrg.cohort_seat_reservations r
			WHERE f.id=$1 AND r.enrollment_id=$2`, refund, enrollment).Scan(&actual, &reserved); err != nil || actual != "verified" || reserved != "confirmed" {
			t.Fatalf("refund=%s seat=%s err=%v", actual, reserved, err)
		}
	})

	t.Run("late_payment_preserves_reserved_seat", func(t *testing.T) {
		lstu, ladm := "/api/v1/student/payments/"+lateEnrollment, "/api/v1/admin/payments/"+lateEnrollment
		require(t, doJSONReq(t, router, http.MethodPost, ladm+"/activate", nil, admin, adminHeaders), http.StatusOK)
		created := doJSONReq(t, router, http.MethodPost, lstu+"/checkout", nil, lateStudent, lateHeaders)
		require(t, created, http.StatusOK)
		var o struct {
			ID string `json:"order_id"`
		}
		read(t, created, &o)
		_, err := conn.Exec(ctx, `WITH b AS (
			UPDATE pmrg.payment_obligations SET available_at=now()-interval '2 hours', deadline_at=now()-interval '1 hour'
			WHERE enrollment_id=$1 RETURNING reservation_id,deadline_at)
			UPDATE pmrg.cohort_seat_reservations r SET payment_deadline_at=b.deadline_at FROM b WHERE r.id=b.reservation_id`, lateEnrollment)
		if err != nil {
			t.Fatal(err)
		}
		require(t, doJSONReq(t, router, http.MethodPost, lstu+"/checkout", nil, lateStudent, lateHeaders), http.StatusConflict)
		require(t, doJSONReq(t, router, http.MethodPost, lstu+"/mock-checkout", map[string]string{
			"order_id": o.ID, "attempt_id": uuid.NewString(), "scenario": "success",
		}, lateStudent, lateHeaders), http.StatusOK)
		view := doJSONReq(t, router, http.MethodGet, ladm, nil, admin, nil)
		require(t, view, http.StatusOK)
		if !strings.Contains(view.Body.String(), "late_payment") || !strings.Contains(view.Body.String(), `"reservation":"reserved"`) {
			t.Fatalf("late payment view = %s", view.Body.String())
		}
		var attempt string
		if err := conn.QueryRow(ctx, `SELECT id FROM pmrg.payment_attempts WHERE order_id=$1 AND status='SUCCESS'`, o.ID).Scan(&attempt); err != nil {
			t.Fatal(err)
		}
		request := doJSONReq(t, router, http.MethodPost, ladm+"/refunds", map[string]any{
			"attempt_id": attempt, "amount_paise": 100, "reason": "No approved partial refund policy",
		}, admin, adminHeaders)
		require(t, request, http.StatusOK)
		var partial struct {
			ID string `json:"id"`
		}
		read(t, request, &partial)
		for _, step := range []string{"approve", "execute"} {
			res := doJSONReq(t, router, http.MethodPost, "/api/v1/admin/payments/refunds/"+partial.ID+"/"+step, nil, admin, adminHeaders)
			require(t, res, http.StatusConflict)
			if !strings.Contains(res.Body.String(), "REFUND_POLICY_REQUIRED") {
				t.Fatal(res.Body.String())
			}
		}
	})

	t.Run("admission_rolls_back_when_outbox_fails", func(t *testing.T) {
		cookies, headers, id := candidate("a4-rollback@pmrg.test")
		selection(id, "selected", 4)
		studentPath, adminPath := "/api/v1/student/payments/"+id, "/api/v1/admin/payments/"+id
		require(t, doJSONReq(t, router, http.MethodPost, adminPath+"/activate", nil, admin, adminHeaders), http.StatusOK)
		result := doJSONReq(t, router, http.MethodPost, studentPath+"/checkout", nil, cookies, headers)
		require(t, result, http.StatusOK)
		var o struct {
			ID string `json:"order_id"`
		}
		read(t, result, &o)
		_, err := conn.Exec(ctx, `CREATE FUNCTION pmrg.a4_fail_outbox() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'injected admission outbox failure'; END $$;
			CREATE TRIGGER a4_fail_outbox BEFORE INSERT ON pmrg.outbox_events FOR EACH ROW
			WHEN (NEW.event_type='payment_verified') EXECUTE FUNCTION pmrg.a4_fail_outbox();`)
		if err != nil {
			t.Fatal(err)
		}
		result = doJSONReq(t, router, http.MethodPost, studentPath+"/mock-checkout", map[string]string{
			"order_id": o.ID, "attempt_id": uuid.NewString(), "scenario": "success",
		}, cookies, headers)
		require(t, result, http.StatusInternalServerError)
		var seat, stage string
		var attempts, receipts, reserved, confirmed int
		err = conn.QueryRow(ctx, `SELECT r.status,e.onboarding_stage,c.reserved_seats,c.confirmed_seats,
			(SELECT count(*) FROM pmrg.payment_attempts WHERE order_id=$2 AND status='SUCCESS'),
			(SELECT count(*) FROM pmrg.payment_receipts r JOIN pmrg.payment_attempts a ON r.attempt_id=a.id WHERE a.order_id=$2)
			FROM pmrg.cohort_seat_reservations r JOIN pmrg.enrollments e ON e.id=r.enrollment_id
			JOIN pmrg.cohorts c ON c.id=r.cohort_id WHERE e.id=$1`, id, o.ID).Scan(&seat, &stage, &reserved, &confirmed, &attempts, &receipts)
		if err != nil || seat != "reserved" || stage != "selected" || reserved != 2 || confirmed != 1 || attempts != 1 || receipts != 1 {
			t.Fatalf("rollback state seat=%s stage=%s counters=%d,%d evidence=%d receipts=%d err=%v", seat, stage, reserved, confirmed, attempts, receipts, err)
		}
		if _, err := conn.Exec(ctx, `DROP TRIGGER a4_fail_outbox ON pmrg.outbox_events`); err != nil {
			t.Fatal(err)
		}
		require(t, doJSONReq(t, router, http.MethodPost, adminPath+"/reconcile", map[string]string{
			"order_id": o.ID, "reason": "Retry persisted verified evidence",
		}, admin, adminHeaders), http.StatusOK)
		if err := conn.QueryRow(ctx, `SELECT reserved_seats,confirmed_seats FROM pmrg.cohorts WHERE id=$1`, cohort).Scan(&reserved, &confirmed); err != nil || reserved != 1 || confirmed != 2 {
			t.Fatalf("recovery capacity=%d,%d err=%v", reserved, confirmed, err)
		}
	})

	t.Run("reopen_expired_payment_window_allows_new_checkout", func(t *testing.T) {
		var reopenCohort string
		if err := conn.QueryRow(ctx, `INSERT INTO pmrg.cohorts (programme_id,code,name,status,registration_open,max_seats,reservation_duration_hours)
			VALUES ($1,'a4-reopen-cohort','A4 Reopen Cohort','open',true,2,24) RETURNING id`, programme).Scan(&reopenCohort); err != nil {
			t.Fatal(err)
		}
		cookies, headers, id := createSubmittedCandidate(t, router, idSvc, "a4-reopen@pmrg.test", "A4 Reopen Candidate", reopenCohort, track)
		stuHeaders := map[string]string{"Origin": "http://localhost:3000", "X-CSRF-Token": headers, "X-PMRG-Mock-Control": control}
		_, err := conn.Exec(ctx, `
			WITH d AS (
				INSERT INTO pmrg.interview_days (cohort_id,interview_date,day_label)
				VALUES ($1,current_date,'Reopen test interview')
				ON CONFLICT (cohort_id,interview_date) DO UPDATE SET day_label = excluded.day_label RETURNING id
			), s AS (
				INSERT INTO pmrg.interview_slots (day_id,starts_at,ends_at,duration_minutes,booked_count)
				SELECT id,date_trunc('day',now())+interval '5 hours',date_trunc('day',now())+interval '5 hours 30 minutes',30,1 FROM d
				RETURNING id
			), b AS (
				INSERT INTO pmrg.interview_bookings (enrollment_id,slot_id,interviewer_user_id,status,completed_at)
				SELECT $2,id,$3,'completed',now() FROM s RETURNING id
			)
			INSERT INTO pmrg.interview_evaluations (booking_id,enrollment_id,evaluator_user_id,score,remarks,recommendation)
			SELECT id,$2,$3,90,'Synthetic reopen fixture','recommend_select' FROM b`, reopenCohort, id, adminID)
		if err != nil {
			t.Fatal(err)
		}
		require(t, doJSONReq(t, router, http.MethodPost, "/api/v1/admin/enrollments/"+id+"/decision",
			map[string]string{"decision": "selected"}, admin, adminHeaders), http.StatusOK)

		stuPath, admPath := "/api/v1/student/payments/"+id, "/api/v1/admin/payments/"+id
		require(t, doJSONReq(t, router, http.MethodPost, admPath+"/activate", nil, admin, adminHeaders), http.StatusOK)

		// Active (unexpired) window cannot be reopened yet.
		require(t, doJSONReq(t, router, http.MethodPost, admPath+"/reopen",
			map[string]any{"reason": "Too early"}, admin, adminHeaders), http.StatusConflict)

		firstCheckout := doJSONReq(t, router, http.MethodPost, stuPath+"/checkout", nil, cookies, stuHeaders)
		require(t, firstCheckout, http.StatusOK)
		var firstOrder struct {
			OrderID string `json:"order_id"`
		}
		read(t, firstCheckout, &firstOrder)

		// Expire both the obligation/reservation window and the mock provider order.
		_, err = conn.Exec(ctx, `WITH b AS (
			UPDATE pmrg.payment_obligations SET available_at=now()-interval '26 hours', deadline_at=now()-interval '2 hours'
			WHERE enrollment_id=$1 RETURNING reservation_id,deadline_at)
			UPDATE pmrg.cohort_seat_reservations r SET payment_deadline_at=b.deadline_at FROM b WHERE r.id=b.reservation_id`, id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, `
			UPDATE pmrg.payment_orders SET expires_at = now() - interval '2 hours' WHERE id = $1;
			UPDATE pmrg.payment_mock_evidence
			SET data = jsonb_set(data, '{order_expiry_time}', to_jsonb((now() - interval '2 hours')::timestamptz))
			WHERE kind = 'order' AND ref = $2;`, firstOrder.OrderID, firstOrder.OrderID)
		if err != nil {
			t.Fatal(err)
		}

		// Expired view shows can_reopen=true for admin and blocks checkout for student.
		admView := doJSONReq(t, router, http.MethodGet, admPath, nil, admin, nil)
		require(t, admView, http.StatusOK)
		if !strings.Contains(admView.Body.String(), `"status":"expired"`) || !strings.Contains(admView.Body.String(), `"can_reopen":true`) {
			t.Fatalf("expected expired view with can_reopen=true, got %s", admView.Body.String())
		}
		require(t, doJSONReq(t, router, http.MethodPost, stuPath+"/checkout", nil, cookies, stuHeaders), http.StatusConflict)

		// Auth/validation guards on reopen.
		require(t, doJSONReq(t, router, http.MethodPost, admPath+"/reopen", map[string]any{"reason": "No MFA"}, aal1, aal1Headers), http.StatusForbidden)
		require(t, doJSONReq(t, router, http.MethodPost, admPath+"/reopen", map[string]any{"reason": "   "}, admin, adminHeaders), http.StatusBadRequest)
		require(t, doJSONReq(t, router, http.MethodPost, admPath+"/reopen", map[string]any{"duration_hours": 0, "reason": "Bad duration"}, admin, adminHeaders), http.StatusBadRequest)

		// Admin re-opens expired payment window for 48 hours.
		reopened := doJSONReq(t, router, http.MethodPost, admPath+"/reopen",
			map[string]any{"duration_hours": 48, "reason": "Candidate requested extension"}, admin, adminHeaders)
		require(t, reopened, http.StatusOK)
		if !strings.Contains(reopened.Body.String(), `"status":"payable"`) || !strings.Contains(reopened.Body.String(), `"can_reopen":false`) {
			t.Fatalf("expected payable view after reopen, got %s", reopened.Body.String())
		}

		// Student can now create a fresh order and complete admission payment.
		secondCheckout := doJSONReq(t, router, http.MethodPost, stuPath+"/checkout", nil, cookies, stuHeaders)
		require(t, secondCheckout, http.StatusOK)
		var secondOrder struct {
			OrderID string `json:"order_id"`
		}
		read(t, secondCheckout, &secondOrder)
		if secondOrder.OrderID == "" || secondOrder.OrderID == firstOrder.OrderID {
			t.Fatalf("expected new order after reopen, old=%s new=%s", firstOrder.OrderID, secondOrder.OrderID)
		}
		require(t, doJSONReq(t, router, http.MethodPost, stuPath+"/mock-checkout", map[string]string{
			"order_id": secondOrder.OrderID, "attempt_id": uuid.NewString(), "scenario": "success",
		}, cookies, stuHeaders), http.StatusOK)
		finalView := doJSONReq(t, router, http.MethodGet, admPath, nil, admin, nil)
		require(t, finalView, http.StatusOK)
		if !strings.Contains(finalView.Body.String(), `"status":"admitted"`) {
			t.Fatalf("expected admitted after reopened checkout payment, got %s", finalView.Body.String())
		}
	})
}
