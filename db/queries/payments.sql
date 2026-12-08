-- name: PaymentEnrollment :one
SELECT e.id, e.cohort_id, e.application_status, e.onboarding_stage, sp.user_id, u.full_name, u.phone,
       c.programme_id, c.name AS cohort_name, c.reservation_duration_hours, p.name AS programme_name,
       r.id AS reservation_id, coalesce(r.status, '')::text AS reservation_status,
       coalesce(d.decision, '')::text AS decision
FROM pmrg.enrollments e
JOIN pmrg.student_profiles sp ON sp.id = e.student_id
JOIN pmrg.app_users u ON u.id = sp.user_id
JOIN pmrg.cohorts c ON c.id = e.cohort_id
JOIN pmrg.programmes p ON p.id = c.programme_id
LEFT JOIN pmrg.cohort_seat_reservations r ON r.enrollment_id = e.id
LEFT JOIN pmrg.selection_decisions d ON d.enrollment_id = e.id
WHERE e.id = sqlc.arg(enrollment_id) AND (sqlc.narg(owner)::uuid IS NULL OR sp.user_id = sqlc.narg(owner));

-- name: CandidatePaymentEnrollments :many
SELECT e.id FROM pmrg.enrollments e
JOIN pmrg.student_profiles sp ON sp.id = e.student_id
WHERE sp.user_id = $1 ORDER BY e.created_at DESC, e.id DESC;

-- name: LatestProgrammeFee :one
SELECT * FROM pmrg.programme_payment_fees WHERE programme_id = $1 ORDER BY version DESC LIMIT 1;

-- name: ProgrammeFeeHistory :many
SELECT * FROM pmrg.programme_payment_fees WHERE programme_id = $1 ORDER BY version DESC LIMIT 100;

-- name: LockPaymentProgramme :one
SELECT id FROM pmrg.programmes WHERE id = $1 FOR UPDATE;

-- name: InsertProgrammeFee :one
INSERT INTO pmrg.programme_payment_fees (programme_id, version, base_amount_paise, gst_rate_bps, gst_amount_paise, amount_paise, active, configured_by)
VALUES (sqlc.arg(programme_id),
        (SELECT coalesce(max(version), 0) + 1 FROM pmrg.programme_payment_fees f WHERE f.programme_id = sqlc.arg(programme_id)),
        sqlc.arg(base_amount_paise), sqlc.arg(gst_rate_bps), sqlc.arg(gst_amount_paise), sqlc.arg(amount_paise),
        sqlc.arg(active), sqlc.arg(configured_by))
RETURNING *;

-- name: LockPaymentReservation :one
SELECT * FROM pmrg.cohort_seat_reservations WHERE enrollment_id = $1 FOR UPDATE;

-- name: PaymentObligation :one
SELECT * FROM pmrg.payment_obligations WHERE enrollment_id = $1;

-- name: LockPaymentObligation :one
SELECT * FROM pmrg.payment_obligations WHERE enrollment_id = $1 FOR UPDATE;

-- name: ActivatePaymentObligation :one
INSERT INTO pmrg.payment_obligations (enrollment_id, reservation_id, fee_id, candidate_name, programme_name,
    base_amount_paise, gst_rate_bps, gst_amount_paise, amount_paise, currency, available_at, deadline_at, duration_hours)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'INR', statement_timestamp(),
        statement_timestamp() + sqlc.arg(duration_hours)::int * interval '1 hour', sqlc.arg(duration_hours))
RETURNING *;

-- name: ActivatePaymentReservation :exec
UPDATE pmrg.cohort_seat_reservations SET payment_deadline_at = $2, reservation_duration_hours_snapshot = $3
WHERE id = $1 AND payment_deadline_at IS NULL AND status = 'reserved';

-- name: LatestPaymentOrder :one
SELECT * FROM pmrg.payment_orders WHERE obligation_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: LookupPaymentOrder :one
SELECT o.* FROM pmrg.payment_orders o JOIN pmrg.payment_obligations b ON b.id = o.obligation_id
WHERE o.id = $1 AND b.enrollment_id = $2;

-- name: PaymentOrderByID :one
SELECT * FROM pmrg.payment_orders WHERE id = $1;

-- name: PaymentObligationForOrder :one
SELECT b.* FROM pmrg.payment_obligations b JOIN pmrg.payment_orders o ON o.obligation_id = b.id WHERE o.id = $1;

-- name: InsertPaymentOrder :one
INSERT INTO pmrg.payment_orders (obligation_id, provider, expires_at, customer_phone, next_check_at)
VALUES ($1, $2, $3, $4, now() + interval '1 minute')
RETURNING *;

-- name: ClaimOrderCreation :one
UPDATE pmrg.payment_orders SET lease_until = now() + interval '30 seconds' WHERE id = $1 AND state = 'creating'
AND (lease_until IS NULL OR lease_until < now()) AND expires_at > now() RETURNING *;

-- name: UpdatePaymentOrder :exec
UPDATE pmrg.payment_orders o SET
    state = CASE WHEN o.state = 'closed' THEN o.state
                 WHEN o.state = 'paid' AND sqlc.arg(state)::text <> 'review' THEN o.state
                 ELSE sqlc.arg(state) END,
    provider_order_id = coalesce(o.provider_order_id, sqlc.narg(provider_order_id)),
    reconciled_at = now()
WHERE o.id = sqlc.arg(id);

-- name: RecordPaymentAttempt :one
INSERT INTO pmrg.payment_attempts (order_id, provider_payment_id, status, amount_paise, currency, completed_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (provider_payment_id) DO UPDATE SET status = EXCLUDED.status, amount_paise = EXCLUDED.amount_paise,
    currency = EXCLUDED.currency, completed_at = EXCLUDED.completed_at, verified_at = now()
WHERE payment_attempts.order_id = EXCLUDED.order_id AND (
    payment_attempts.status <> 'SUCCESS' AND (EXCLUDED.status = 'SUCCESS' OR payment_attempts.status IN ('PENDING', 'NOT_ATTEMPTED'))
    OR payment_attempts.status = 'SUCCESS' AND EXCLUDED.status = 'SUCCESS'
       AND payment_attempts.amount_paise = EXCLUDED.amount_paise AND payment_attempts.currency = EXCLUDED.currency
       AND payment_attempts.completed_at IS NULL AND EXCLUDED.completed_at IS NOT NULL)
RETURNING *;

-- name: PaymentAttemptByReference :one
SELECT * FROM pmrg.payment_attempts WHERE provider_payment_id = $1;

-- name: LockVerifiedPaymentAttempt :one
SELECT a.* FROM pmrg.payment_attempts a
JOIN pmrg.payment_orders o ON o.id = a.order_id
JOIN pmrg.payment_obligations b ON b.id = o.obligation_id
WHERE a.id = $1 AND b.enrollment_id = $2 AND a.status = 'SUCCESS' AND a.currency = 'INR' FOR UPDATE OF a;

-- name: PaymentAttemptsForEnrollment :many
SELECT a.*, o.id AS merchant_order_id, o.provider_order_id, r.id AS receipt_id
FROM pmrg.payment_attempts a JOIN pmrg.payment_orders o ON o.id = a.order_id
JOIN pmrg.payment_obligations b ON b.id = o.obligation_id
LEFT JOIN pmrg.payment_receipts r ON r.attempt_id = a.id
WHERE b.enrollment_id = $1 ORDER BY a.verified_at DESC, a.id DESC;

-- name: PaymentEvidenceFlags :one
SELECT coalesce(bool_or(a.status = 'SUCCESS'), false)::bool AS collected,
       coalesce(bool_or(a.status IN ('PENDING', 'NOT_ATTEMPTED')), false)::bool AS pending
FROM pmrg.payment_attempts a WHERE a.order_id = $1;

-- name: ObligationCollected :one
SELECT EXISTS (SELECT 1 FROM pmrg.payment_attempts a JOIN pmrg.payment_orders o ON o.id = a.order_id
 WHERE o.obligation_id = $1 AND a.status = 'SUCCESS') AS collected;

-- name: ConfirmPaymentReservation :execrows
UPDATE pmrg.cohort_seat_reservations SET status = 'confirmed', confirmed_at = now(), payment_eligible = false
WHERE id = $1 AND status = 'reserved';

-- name: MoveReservedSeatToConfirmed :execrows
UPDATE pmrg.cohorts SET reserved_seats = reserved_seats - 1, confirmed_seats = confirmed_seats + 1, updated_at = now()
WHERE id = $1 AND reserved_seats > 0;

-- name: MarkAdmissionPaymentComplete :execrows
UPDATE pmrg.enrollments SET onboarding_stage = 'paid_awaiting_email', updated_at = now()
WHERE id = $1 AND onboarding_stage = 'selected' AND application_status IN ('submitted','under_review');

-- name: ApplyPaymentAttempt :exec
UPDATE pmrg.payment_obligations SET applied_attempt_id = $2, admission_paid_at = now() WHERE id = $1;

-- name: InsertPaymentReceipt :execrows
INSERT INTO pmrg.payment_receipts (attempt_id, issuer) VALUES ($1, $2) ON CONFLICT (attempt_id) DO NOTHING;

-- name: PaymentReceipt :one
SELECT r.id, r.issuer, r.created_at, b.enrollment_id, b.candidate_name, b.programme_name, o.id AS merchant_order_id,
       a.provider_payment_id, a.amount_paise, a.currency, a.completed_at
FROM pmrg.payment_receipts r JOIN pmrg.payment_attempts a ON a.id = r.attempt_id
JOIN pmrg.payment_orders o ON o.id = a.order_id JOIN pmrg.payment_obligations b ON b.id = o.obligation_id
JOIN pmrg.enrollments e ON e.id = b.enrollment_id JOIN pmrg.student_profiles sp ON sp.id = e.student_id
WHERE r.id = sqlc.arg(id) AND (sqlc.narg(owner)::uuid IS NULL OR sp.user_id = sqlc.narg(owner));

-- name: RecordPaymentEvent :exec
INSERT INTO pmrg.payment_provider_events (provider, fingerprint, order_ref, event_type, refund_ref, signed_at)
VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING;

-- name: PaymentEvent :one
SELECT * FROM pmrg.payment_provider_events WHERE provider = $1 AND fingerprint = $2;

-- name: CompletePaymentEvent :exec
UPDATE pmrg.payment_provider_events SET processed_at = now() WHERE provider = $1 AND fingerprint = $2;

-- name: ClaimPaymentEvent :one
WITH next_event AS (
    SELECT v.provider, v.fingerprint FROM pmrg.payment_provider_events v
    WHERE v.provider = $1 AND v.processed_at IS NULL AND v.attempts < 8 AND v.next_attempt_at <= now()
    ORDER BY v.next_attempt_at, v.fingerprint LIMIT 1 FOR UPDATE SKIP LOCKED
)
UPDATE pmrg.payment_provider_events e
SET attempts = e.attempts + 1, next_attempt_at = now() + interval '30 seconds' * power(2, e.attempts)
FROM next_event n WHERE e.provider = n.provider AND e.fingerprint = n.fingerprint
RETURNING e.*;

-- name: ClaimPaymentOrderCheck :one
WITH next_order AS (
    SELECT o.id FROM pmrg.payment_orders o JOIN pmrg.payment_obligations b ON b.id = o.obligation_id
    WHERE o.provider = $1 AND o.state IN ('creating','active','review','paid') AND o.next_check_at <= now()
      AND (o.state <> 'paid' OR b.admission_paid_at IS NULL)
      AND o.expires_at > now() - interval '3 days'
    ORDER BY o.next_check_at, o.id LIMIT 1 FOR UPDATE OF o SKIP LOCKED
)
UPDATE pmrg.payment_orders o SET next_check_at = now() +
    CASE WHEN o.expires_at <= now() THEN interval '15 minutes' ELSE interval '2 minutes' END
FROM next_order n WHERE o.id = n.id RETURNING o.*;

-- name: RecordPaymentException :execrows
INSERT INTO pmrg.payment_exceptions (order_id, order_ref, evidence_ref, code) VALUES ($1, $2, $3, $4)
ON CONFLICT (order_ref, evidence_ref, code) DO UPDATE SET resolved_at = NULL
WHERE payment_exceptions.resolved_at IS NOT NULL;

-- name: ResolvePaymentExceptions :exec
UPDATE pmrg.payment_exceptions SET resolved_at = now() WHERE order_id = $1 AND code = $2 AND resolved_at IS NULL;

-- name: ResolveAttemptTimingException :exec
UPDATE pmrg.payment_exceptions SET resolved_at = now() WHERE order_id = $1 AND evidence_ref = $2
AND code = 'payment_completion_time_unverified' AND resolved_at IS NULL;

-- name: PaymentExceptionsForEnrollment :many
SELECT x.* FROM pmrg.payment_exceptions x
JOIN pmrg.payment_orders o ON o.id = x.order_id JOIN pmrg.payment_obligations b ON b.id = o.obligation_id
WHERE b.enrollment_id = $1 ORDER BY x.created_at DESC, x.id DESC;

-- name: ListPaymentExceptions :many
SELECT x.* FROM pmrg.payment_exceptions x WHERE resolved_at IS NULL ORDER BY created_at DESC, id DESC LIMIT 100;

-- name: ListPaymentEnrollments :many
WITH filtered AS (
SELECT e.id AS enrollment_id, e.cohort_id, c.programme_id, c.name AS cohort, p.name AS programme,
       u.full_name AS candidate, b.amount_paise, b.deadline_at, b.admission_paid_at, d.decided_at,
       CASE WHEN b.admission_paid_at IS NOT NULL THEN 'admitted'
            WHEN EXISTS (SELECT 1 FROM pmrg.payment_orders o JOIN pmrg.payment_attempts a ON a.order_id=o.id
                         WHERE o.obligation_id=b.id AND a.status='SUCCESS') THEN 'review'
            WHEN b.deadline_at <= now() THEN 'expired'
            WHEN EXISTS (SELECT 1 FROM pmrg.payment_orders o WHERE o.obligation_id=b.id AND
                (o.state IN ('creating','review') OR EXISTS (SELECT 1 FROM pmrg.payment_attempts a
                 WHERE a.order_id=o.id AND a.status='PENDING'))) THEN 'verification_pending'
            WHEN b.id IS NOT NULL THEN 'unpaid'
            WHEN coalesce(f.active, false) = false THEN 'fee_missing'
            ELSE 'awaiting_activation' END::text AS status
FROM pmrg.selection_decisions d JOIN pmrg.enrollments e ON e.id = d.enrollment_id
JOIN pmrg.student_profiles sp ON sp.id = e.student_id JOIN pmrg.app_users u ON u.id = sp.user_id
JOIN pmrg.cohorts c ON c.id = e.cohort_id JOIN pmrg.programmes p ON p.id = c.programme_id
LEFT JOIN pmrg.payment_obligations b ON b.enrollment_id = e.id
LEFT JOIN LATERAL (SELECT active FROM pmrg.programme_payment_fees WHERE programme_id = p.id ORDER BY version DESC LIMIT 1) f ON true
WHERE d.decision = 'selected'
AND (sqlc.narg(programme)::uuid IS NULL OR c.programme_id = sqlc.narg(programme))
AND (sqlc.narg(cohort)::uuid IS NULL OR c.id = sqlc.narg(cohort))
AND (sqlc.arg(search)::text = '' OR strpos(lower(u.full_name), lower(sqlc.arg(search))) > 0 OR e.id::text = sqlc.arg(search))
AND (sqlc.narg(date_from)::timestamptz IS NULL OR d.decided_at >= sqlc.narg(date_from))
AND (sqlc.narg(date_until)::timestamptz IS NULL OR d.decided_at < sqlc.narg(date_until))
)
SELECT * FROM filtered WHERE sqlc.arg(status_filter)::text = '' OR status = sqlc.arg(status_filter)
ORDER BY decided_at DESC, enrollment_id DESC LIMIT 50 OFFSET sqlc.arg(page_offset);

-- name: PaymentStats :one
SELECT
    (SELECT count(*) FROM pmrg.selection_decisions WHERE decision = 'selected') AS selected,
    (SELECT count(*) FROM pmrg.cohort_seat_reservations r
        JOIN pmrg.cohorts c ON c.id=r.cohort_id JOIN pmrg.enrollments e ON e.id=r.enrollment_id
        JOIN pmrg.selection_decisions d ON d.id=r.selection_decision_id AND d.enrollment_id=e.id
        JOIN pmrg.student_profiles sp ON sp.id=e.student_id JOIN pmrg.app_users u ON u.id=sp.user_id
        LEFT JOIN LATERAL (SELECT f.active,f.amount_paise FROM pmrg.programme_payment_fees f
            WHERE f.programme_id=c.programme_id ORDER BY f.version DESC LIMIT 1) f ON true
        WHERE sqlc.arg(collection_enabled)::boolean AND d.decision='selected' AND r.status='reserved'
          AND r.payment_eligible AND r.payment_deadline_at IS NULL AND c.reservation_duration_hours IS NOT NULL
          AND e.onboarding_stage='selected' AND e.application_status IN ('submitted','under_review')
          AND f.active AND f.amount_paise <= sqlc.arg(merchant_cap)::bigint
          AND (sqlc.arg(mock_provider)::boolean OR length(trim(coalesce(u.phone,''))) > 0)) AS ready_to_activate,
    (SELECT count(*) FROM pmrg.payment_obligations) AS obligations,
    (SELECT count(*) FROM pmrg.payment_obligations WHERE admission_paid_at IS NULL AND NOT EXISTS
        (SELECT 1 FROM pmrg.payment_orders o JOIN pmrg.payment_attempts a ON a.order_id=o.id
         WHERE o.obligation_id=payment_obligations.id AND a.status='SUCCESS')) AS unpaid,
    (SELECT count(*) FROM pmrg.cohort_seat_reservations r JOIN pmrg.cohorts c ON c.id=r.cohort_id
        WHERE r.status='reserved' AND r.payment_deadline_at IS NULL AND NOT coalesce((SELECT f.active FROM pmrg.programme_payment_fees f
        WHERE f.programme_id=c.programme_id ORDER BY f.version DESC LIMIT 1),false)) AS awaiting_fee,
    (SELECT count(*) FROM pmrg.payment_obligations WHERE admission_paid_at IS NOT NULL) AS admitted,
    (SELECT count(*) FROM pmrg.payment_obligations WHERE admission_paid_at IS NULL AND deadline_at <= now()) AS expired,
    (SELECT count(DISTINCT o.obligation_id) FROM pmrg.payment_attempts a JOIN pmrg.payment_orders o ON a.order_id = o.id
        WHERE a.status = 'SUCCESS' AND a.currency = 'INR') AS collected,
    (SELECT count(*) FROM pmrg.payment_attempts WHERE status IN ('FAILED','USER_DROPPED','CANCELLED','VOID')) AS failed_attempts,
    (SELECT count(*) FROM pmrg.payment_orders WHERE state IN ('creating','review') OR
        (state='active' AND EXISTS (SELECT 1 FROM pmrg.payment_attempts WHERE order_id = payment_orders.id AND status='PENDING'))) AS verification_required,
    (SELECT count(*) FROM pmrg.payment_exceptions WHERE resolved_at IS NULL) AS exceptions,
    (SELECT count(*) FROM pmrg.payment_refunds WHERE state IN ('requested','approved','processing')) AS pending_refunds,
    (SELECT count(*) FROM pmrg.payment_refunds WHERE state = 'verified') AS verified_refunds,
    (SELECT count(*) FROM pmrg.payment_refunds WHERE state = 'failed') AS failed_refunds,
    (SELECT coalesce(sum(amount_paise),0)::text FROM pmrg.payment_attempts WHERE status = 'SUCCESS' AND currency = 'INR') AS gross_paise,
    (SELECT coalesce(sum(amount_paise),0)::text FROM pmrg.payment_refunds WHERE state = 'verified') AS refunded_paise,
    (SELECT coalesce(sum(reserved_seats),0)::bigint FROM pmrg.cohorts) AS reserved,
    (SELECT coalesce(sum(confirmed_seats),0)::bigint FROM pmrg.cohorts) AS confirmed;

-- name: InsertRefundRequest :one
INSERT INTO pmrg.payment_refunds (attempt_id, amount_paise, reason, requested_by) VALUES ($1, $2, $3, $4) RETURNING *;

-- name: RefundAllocatedBalance :one
SELECT coalesce(sum(amount_paise),0)::bigint AS allocated_paise FROM pmrg.payment_refunds
WHERE attempt_id = $1;

-- name: RefundsForReconciliation :many
SELECT r.id FROM pmrg.payment_refunds r JOIN pmrg.payment_attempts a ON a.id = r.attempt_id
WHERE a.order_id = $1 AND r.state IN ('processing','failed') ORDER BY r.created_at LIMIT 100;

-- name: RefundByID :one
SELECT r.*, o.id AS merchant_order_id, a.order_id, a.provider_payment_id, a.amount_paise AS paid_paise,
       b.enrollment_id, sp.user_id, o.provider
FROM pmrg.payment_refunds r JOIN pmrg.payment_attempts a ON a.id = r.attempt_id
JOIN pmrg.payment_orders o ON o.id = a.order_id JOIN pmrg.payment_obligations b ON b.id = o.obligation_id
JOIN pmrg.enrollments e ON e.id = b.enrollment_id JOIN pmrg.student_profiles sp ON sp.id = e.student_id
WHERE r.id = $1;

-- name: RefundsForEnrollment :many
SELECT r.* FROM pmrg.payment_refunds r JOIN pmrg.payment_attempts a ON a.id = r.attempt_id
JOIN pmrg.payment_orders o ON o.id = a.order_id JOIN pmrg.payment_obligations b ON b.id = o.obligation_id
WHERE b.enrollment_id = $1 ORDER BY r.created_at DESC, r.id DESC;

-- name: ApprovePaymentRefund :one
UPDATE pmrg.payment_refunds SET state = 'approved', approved_by = $2, approved_at = now(), policy = $3, updated_at = now()
WHERE id = $1 AND state = 'requested' RETURNING *;

-- name: ClaimPaymentRefund :one
UPDATE pmrg.payment_refunds SET state = 'processing', lease_until = now() + interval '30 seconds', updated_at = now()
WHERE id = $1 AND state IN ('approved','processing') AND (lease_until IS NULL OR lease_until < now()) RETURNING *;

-- name: UpdatePaymentRefundStatus :execrows
UPDATE pmrg.payment_refunds SET provider_refund_id = coalesce(provider_refund_id, sqlc.arg(provider_refund_id)),
    state = sqlc.arg(state), updated_at = now()
WHERE id = sqlc.arg(id) AND (provider_refund_id IS NULL OR provider_refund_id = sqlc.arg(provider_refund_id))
    AND state IN ('processing','failed') AND state <> sqlc.arg(state);

-- name: MockPaymentEvidence :one
SELECT data FROM pmrg.payment_mock_evidence WHERE kind = $1 AND ref = $2;

-- name: MockPaymentAttempts :many
SELECT data FROM pmrg.payment_mock_evidence WHERE order_ref = $1 AND kind = 'attempt' ORDER BY ref;

-- name: InsertMockPaymentEvidence :exec
INSERT INTO pmrg.payment_mock_evidence (kind, ref, order_ref, data) VALUES ($1, $2, $3, $4)
ON CONFLICT DO NOTHING;

-- name: ChangeMockPaymentEvidence :execrows
UPDATE pmrg.payment_mock_evidence SET data = sqlc.arg(new_data)
WHERE kind = sqlc.arg(kind) AND ref = sqlc.arg(ref) AND data = sqlc.arg(old_data);
