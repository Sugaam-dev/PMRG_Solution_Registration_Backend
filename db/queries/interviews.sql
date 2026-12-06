-- name: UpsertInterviewDay :one
INSERT INTO pmrg.interview_days (cohort_id, interview_date, day_label, is_active, created_by)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (cohort_id, interview_date) DO UPDATE
SET day_label = EXCLUDED.day_label,
    is_active = EXCLUDED.is_active
RETURNING id, cohort_id, interview_date, day_label, is_active, created_by, created_at;

-- name: GetInterviewDayByID :one
SELECT id, cohort_id, interview_date, day_label, is_active, created_by, created_at
FROM pmrg.interview_days
WHERE id = $1;

-- name: ListInterviewDaysByCohort :many
SELECT id, cohort_id, interview_date, day_label, is_active, created_by, created_at
FROM pmrg.interview_days
WHERE cohort_id = $1
ORDER BY interview_date ASC;

-- name: CreateInterviewSlot :one
INSERT INTO pmrg.interview_slots (
    day_id, interviewer_user_id, starts_at, ends_at, duration_minutes, capacity, status, meeting_provider, meeting_join_url, created_by
) VALUES (
    $1, $2, $3, $4, $5, 1, $6, $7, $8, $9
)
RETURNING id, day_id, interviewer_user_id, starts_at, ends_at, duration_minutes, capacity, booked_count, status, meeting_provider, meeting_join_url, created_by, created_at, updated_at;

-- name: GetInterviewSlotByID :one
SELECT s.id, s.day_id, d.cohort_id, d.interview_date, d.day_label, d.is_active AS day_is_active,
       s.interviewer_user_id, s.starts_at, s.ends_at, s.duration_minutes, s.capacity, s.booked_count,
       s.status, s.meeting_provider, s.meeting_join_url, s.created_by, s.created_at, s.updated_at
FROM pmrg.interview_slots s
JOIN pmrg.interview_days d ON d.id = s.day_id
WHERE s.id = $1;

-- name: GetInterviewSlotForUpdate :one
SELECT s.id, s.day_id, d.cohort_id, d.interview_date, d.day_label, d.is_active AS day_is_active,
       s.interviewer_user_id, s.starts_at, s.ends_at, s.duration_minutes, s.capacity, s.booked_count,
       s.status, s.meeting_provider, s.meeting_join_url, s.created_by, s.created_at, s.updated_at
FROM pmrg.interview_slots s
JOIN pmrg.interview_days d ON d.id = s.day_id
WHERE s.id = $1
FOR UPDATE OF s;

-- name: CountOverlappingInterviewerSlots :one
SELECT COUNT(*)
FROM pmrg.interview_slots
WHERE interviewer_user_id = $1
  AND status <> 'cancelled'
  AND (sqlc.narg(exclude_slot_id)::uuid IS NULL OR id <> sqlc.narg(exclude_slot_id)::uuid)
  AND starts_at < sqlc.arg(new_ends_at)::timestamptz
  AND ends_at > sqlc.arg(new_starts_at)::timestamptz;

-- name: UpdateInterviewSlot :one
UPDATE pmrg.interview_slots
SET interviewer_user_id = $2,
    status = COALESCE($3, status),
    meeting_provider = $4,
    meeting_join_url = $5,
    updated_at = now()
WHERE id = $1
RETURNING id, day_id, interviewer_user_id, starts_at, ends_at, duration_minutes, capacity, booked_count, status, meeting_provider, meeting_join_url, created_by, created_at, updated_at;

-- name: ListAdminInterviewSlots :many
SELECT s.id, s.day_id, d.cohort_id, c.code AS cohort_code, c.name AS cohort_name, c.programme_id,
       d.interview_date, d.day_label, d.is_active AS day_is_active,
       s.interviewer_user_id, iu.full_name AS interviewer_name,
       s.starts_at, s.ends_at, s.duration_minutes, s.capacity, s.booked_count,
       s.status, s.meeting_provider, s.meeting_join_url, s.created_at, s.updated_at,
       b.id AS active_booking_id, b.enrollment_id AS active_enrollment_id, b.status AS active_booking_status,
       cu.full_name AS candidate_name, sp.intern_code AS candidate_intern_code
FROM pmrg.interview_slots s
JOIN pmrg.interview_days d ON d.id = s.day_id
JOIN pmrg.cohorts c ON c.id = d.cohort_id
LEFT JOIN pmrg.app_users iu ON iu.id = s.interviewer_user_id
LEFT JOIN pmrg.interview_bookings b ON b.slot_id = s.id AND b.status IN ('confirmed', 'completed')
LEFT JOIN pmrg.enrollments e ON e.id = b.enrollment_id
LEFT JOIN pmrg.student_profiles sp ON sp.id = e.student_id
LEFT JOIN pmrg.app_users cu ON cu.id = sp.user_id
WHERE ($1::uuid IS NULL OR d.cohort_id = $1)
ORDER BY s.starts_at ASC;

-- name: ListPublicAvailableSlotsByCohort :many
SELECT s.id, s.day_id, d.cohort_id, d.interview_date, d.day_label,
       s.starts_at, s.ends_at, s.duration_minutes, s.capacity, s.booked_count
FROM pmrg.interview_slots s
JOIN pmrg.interview_days d ON d.id = s.day_id
WHERE d.cohort_id = $1
  AND d.is_active = true
  AND s.status = 'open'
  AND s.booked_count < s.capacity
  AND s.starts_at > now()
ORDER BY s.starts_at ASC;

-- name: IncrementSlotBookedCount :one
UPDATE pmrg.interview_slots
SET booked_count = booked_count + 1,
    updated_at = now()
WHERE id = $1
  AND status = 'open'
  AND booked_count < capacity
RETURNING id, day_id, interviewer_user_id, starts_at, ends_at, duration_minutes, capacity, booked_count, status, meeting_provider, meeting_join_url;

-- name: DecrementSlotBookedCount :one
UPDATE pmrg.interview_slots
SET booked_count = booked_count - 1,
    updated_at = now()
WHERE id = $1
  AND booked_count > 0
RETURNING id, day_id, interviewer_user_id, starts_at, ends_at, duration_minutes, capacity, booked_count, status, meeting_provider, meeting_join_url;

-- name: CreateInterviewBooking :one
INSERT INTO pmrg.interview_bookings (
    enrollment_id, slot_id, interviewer_user_id, status, assignment_source,
    meeting_provider, meeting_join_url, rescheduled_from_booking_id, reschedule_reason, booked_by_user_id
) VALUES (
    $1, $2, $3, 'confirmed', $4, $5, $6, $7, $8, $9
)
RETURNING id, enrollment_id, slot_id, interviewer_user_id, status, assignment_source, meeting_provider, meeting_external_id, meeting_join_url, rescheduled_from_booking_id, reschedule_reason, booked_by_user_id, booked_at, cancelled_at, completed_at, updated_at;

-- name: GetInterviewBookingByID :one
SELECT b.id, b.enrollment_id, b.slot_id, b.interviewer_user_id, b.status, b.assignment_source,
       NULLIF(COALESCE(NULLIF(b.meeting_provider, ''), s.meeting_provider), '')::text AS meeting_provider,
       b.meeting_external_id,
       NULLIF(COALESCE(NULLIF(b.meeting_join_url, ''), s.meeting_join_url), '')::text AS meeting_join_url,
       b.rescheduled_from_booking_id, b.reschedule_reason, b.booked_by_user_id,
       b.booked_at, b.cancelled_at, b.completed_at, b.updated_at,
       s.starts_at, s.ends_at, s.duration_minutes, d.cohort_id, d.interview_date, d.day_label,
       e.application_status, e.onboarding_stage, e.interaction_status,
       sp.user_id AS candidate_user_id, sp.intern_code, cu.full_name AS candidate_name,
       iu.full_name AS interviewer_name
FROM pmrg.interview_bookings b
JOIN pmrg.interview_slots s ON s.id = b.slot_id
JOIN pmrg.interview_days d ON d.id = s.day_id
JOIN pmrg.enrollments e ON e.id = b.enrollment_id
JOIN pmrg.student_profiles sp ON sp.id = e.student_id
JOIN pmrg.app_users cu ON cu.id = sp.user_id
LEFT JOIN pmrg.app_users iu ON iu.id = b.interviewer_user_id
WHERE b.id = $1;

-- name: GetInterviewBookingByIDForUpdate :one
SELECT id, enrollment_id, slot_id, interviewer_user_id, status, assignment_source,
       meeting_provider, meeting_external_id, meeting_join_url,
       rescheduled_from_booking_id, reschedule_reason, booked_by_user_id,
       booked_at, cancelled_at, completed_at, updated_at
FROM pmrg.interview_bookings
WHERE id = $1
FOR UPDATE;

-- name: GetActiveInterviewBookingByEnrollmentID :one
SELECT b.id, b.enrollment_id, b.slot_id, b.interviewer_user_id, b.status, b.assignment_source,
       NULLIF(COALESCE(NULLIF(b.meeting_provider, ''), s.meeting_provider), '')::text AS meeting_provider,
       b.meeting_external_id,
       NULLIF(COALESCE(NULLIF(b.meeting_join_url, ''), s.meeting_join_url), '')::text AS meeting_join_url,
       b.rescheduled_from_booking_id, b.reschedule_reason, b.booked_by_user_id,
       b.booked_at, b.cancelled_at, b.completed_at, b.updated_at,
       s.starts_at, s.ends_at, s.duration_minutes, d.cohort_id, d.interview_date, d.day_label,
       iu.full_name AS interviewer_name
FROM pmrg.interview_bookings b
JOIN pmrg.interview_slots s ON s.id = b.slot_id
JOIN pmrg.interview_days d ON d.id = s.day_id
LEFT JOIN pmrg.app_users iu ON iu.id = b.interviewer_user_id
WHERE b.enrollment_id = $1
  AND b.status IN ('confirmed', 'completed')
ORDER BY b.booked_at DESC
LIMIT 1;

-- name: ListInterviewBookingsByEnrollmentID :many
SELECT b.id, b.enrollment_id, b.slot_id, b.interviewer_user_id, b.status, b.assignment_source,
       NULLIF(COALESCE(NULLIF(b.meeting_provider, ''), s.meeting_provider), '')::text AS meeting_provider,
       NULLIF(COALESCE(NULLIF(b.meeting_join_url, ''), s.meeting_join_url), '')::text AS meeting_join_url,
       b.rescheduled_from_booking_id, b.reschedule_reason,
       b.booked_at, b.completed_at, b.updated_at,
       s.starts_at, s.ends_at, s.duration_minutes, d.interview_date, d.day_label,
       iu.full_name AS interviewer_name
FROM pmrg.interview_bookings b
JOIN pmrg.interview_slots s ON s.id = b.slot_id
JOIN pmrg.interview_days d ON d.id = s.day_id
LEFT JOIN pmrg.app_users iu ON iu.id = b.interviewer_user_id
WHERE b.enrollment_id = $1
ORDER BY b.booked_at DESC;

-- name: ListAdminInterviewBookings :many
SELECT b.id, b.enrollment_id, b.slot_id, b.interviewer_user_id, b.status, b.assignment_source,
       b.meeting_provider, b.meeting_join_url, b.rescheduled_from_booking_id, b.reschedule_reason,
       b.booked_at, b.completed_at, b.updated_at,
       s.starts_at, s.ends_at, s.duration_minutes, d.cohort_id, c.code AS cohort_code, c.name AS cohort_name,
       d.interview_date, d.day_label,
       e.application_status, e.onboarding_stage, e.interaction_status,
       sp.user_id AS candidate_user_id, sp.intern_code, cu.full_name AS candidate_name,
       iu.full_name AS interviewer_name,
       ev.id AS evaluation_id, ev.score AS evaluation_score, ev.recommendation AS evaluation_recommendation, ev.evaluated_at,
       sd.id AS selection_decision_id, sd.decision AS selection_decision, sd.decided_at
FROM pmrg.interview_bookings b
JOIN pmrg.interview_slots s ON s.id = b.slot_id
JOIN pmrg.interview_days d ON d.id = s.day_id
JOIN pmrg.cohorts c ON c.id = d.cohort_id
JOIN pmrg.enrollments e ON e.id = b.enrollment_id
JOIN pmrg.student_profiles sp ON sp.id = e.student_id
JOIN pmrg.app_users cu ON cu.id = sp.user_id
LEFT JOIN pmrg.app_users iu ON iu.id = b.interviewer_user_id
LEFT JOIN pmrg.interview_evaluations ev ON ev.booking_id = b.id
LEFT JOIN pmrg.selection_decisions sd ON sd.enrollment_id = b.enrollment_id
WHERE ($1::uuid IS NULL OR d.cohort_id = $1)
  AND ($2::text = '' OR b.status = $2)
  AND ($3::uuid IS NULL OR b.interviewer_user_id = $3)
ORDER BY s.starts_at ASC, b.booked_at DESC;

-- name: MarkBookingRescheduled :one
UPDATE pmrg.interview_bookings
SET status = 'rescheduled',
    reschedule_reason = $2,
    updated_at = now()
WHERE id = $1
  AND status = 'confirmed'
RETURNING id, enrollment_id, slot_id, status, reschedule_reason, updated_at;

-- name: UpdateBookingMeetingLink :one
UPDATE pmrg.interview_bookings
SET meeting_provider = $2,
    meeting_join_url = $3,
    updated_at = now()
WHERE id = $1
  AND status = 'confirmed'
RETURNING id, enrollment_id, slot_id, status, meeting_provider, meeting_join_url, updated_at;

-- name: MarkBookingCompleted :one
UPDATE pmrg.interview_bookings
SET status = 'completed',
    completed_at = now(),
    updated_at = now()
WHERE id = $1
  AND status = 'confirmed'
RETURNING id, enrollment_id, slot_id, status, completed_at, updated_at;

-- name: UpdateEnrollmentInteractionBooked :one
UPDATE pmrg.enrollments
SET onboarding_stage = CASE
        WHEN onboarding_stage = 'registered_unverified' THEN 'slot_booked'
        ELSE onboarding_stage
    END,
    interaction_status = 'slot_selected',
    updated_at = now()
WHERE id = $1
RETURNING id, onboarding_stage, interaction_status, updated_at;

-- name: UpdateEnrollmentInteractionCompleted :one
UPDATE pmrg.enrollments
SET interaction_status = 'completed',
    updated_at = now()
WHERE id = $1
RETURNING id, onboarding_stage, interaction_status, updated_at;

-- name: CreateInterviewEvaluation :one
INSERT INTO pmrg.interview_evaluations (
    booking_id, enrollment_id, evaluator_user_id, score, remarks, recommendation
) VALUES (
    $1, $2, $3, $4, $5, $6
)
RETURNING id, booking_id, enrollment_id, evaluator_user_id, score, remarks, recommendation, evaluated_at, updated_at;

-- name: GetInterviewEvaluationByBookingID :one
SELECT ev.id, ev.booking_id, ev.enrollment_id, ev.evaluator_user_id, ev.score, ev.remarks, ev.recommendation, ev.evaluated_at, ev.updated_at,
       u.full_name AS evaluator_name
FROM pmrg.interview_evaluations ev
JOIN pmrg.app_users u ON u.id = ev.evaluator_user_id
WHERE ev.booking_id = $1;

-- name: GetInterviewEvaluationByEnrollmentID :one
SELECT ev.id, ev.booking_id, ev.enrollment_id, ev.evaluator_user_id, ev.score, ev.remarks, ev.recommendation, ev.evaluated_at, ev.updated_at,
       u.full_name AS evaluator_name
FROM pmrg.interview_evaluations ev
JOIN pmrg.app_users u ON u.id = ev.evaluator_user_id
WHERE ev.enrollment_id = $1;

-- name: GetCohortForUpdate :one
SELECT id, programme_id, code, name, status, registration_open, max_seats, reserved_seats, confirmed_seats, duration_months, slot_duration_minutes, reservation_duration_hours
FROM pmrg.cohorts
WHERE id = $1
FOR UPDATE;

-- name: GetEnrollmentForUpdate :one
SELECT id, student_id, cohort_id, application_status, onboarding_stage, interaction_status, selected_at
FROM pmrg.enrollments
WHERE id = $1
FOR UPDATE;

-- name: IncrementCohortReservedSeats :one
UPDATE pmrg.cohorts
SET reserved_seats = reserved_seats + 1,
    updated_at = now()
WHERE id = $1
  AND (reserved_seats + confirmed_seats) < max_seats
RETURNING id, max_seats, reserved_seats, confirmed_seats;

-- name: UpdateEnrollmentSelected :one
UPDATE pmrg.enrollments
SET onboarding_stage = 'selected',
    selected_at = now(),
    updated_at = now()
WHERE id = $1
RETURNING id, onboarding_stage, selected_at, updated_at;

-- name: UpdateEnrollmentRejected :one
UPDATE pmrg.enrollments
SET onboarding_stage = 'rejected',
    updated_at = now()
WHERE id = $1
RETURNING id, onboarding_stage, updated_at;

-- name: CreateSelectionDecision :one
INSERT INTO pmrg.selection_decisions (
    enrollment_id, booking_id, evaluation_id, decision, decision_notes, decided_by_user_id
) VALUES (
    $1, $2, $3, $4, $5, $6
)
RETURNING id, enrollment_id, booking_id, evaluation_id, decision, decision_notes, decided_by_user_id, decided_at;

-- name: GetSelectionDecisionByEnrollmentID :one
SELECT sd.id, sd.enrollment_id, sd.booking_id, sd.evaluation_id, sd.decision, sd.decision_notes, sd.decided_by_user_id, sd.decided_at,
       u.full_name AS decided_by_name
FROM pmrg.selection_decisions sd
JOIN pmrg.app_users u ON u.id = sd.decided_by_user_id
WHERE sd.enrollment_id = $1;

-- name: CreateCohortSeatReservation :one
INSERT INTO pmrg.cohort_seat_reservations (
    enrollment_id, cohort_id, selection_decision_id, status, reservation_duration_hours_snapshot, payment_deadline_at, payment_eligible
) VALUES (
    $1, $2, $3, 'reserved', $4, NULL, true
)
RETURNING id, enrollment_id, cohort_id, selection_decision_id, status, reservation_duration_hours_snapshot, payment_deadline_at, payment_eligible, reserved_at, confirmed_at, released_at;

-- name: GetCohortSeatReservationByEnrollmentID :one
SELECT id, enrollment_id, cohort_id, selection_decision_id, status, reservation_duration_hours_snapshot, payment_deadline_at, payment_eligible, reserved_at, confirmed_at, released_at
FROM pmrg.cohort_seat_reservations
WHERE enrollment_id = $1;

-- name: ListStaffUsersForAssignment :many
SELECT u.id, u.full_name, ue.email, array_agg(ur.role ORDER BY ur.role)::text[] AS roles
FROM pmrg.app_users u
JOIN pmrg.user_roles ur ON ur.user_id = u.id AND ur.revoked_at IS NULL
LEFT JOIN pmrg.user_emails ue ON ue.user_id = u.id AND ue.email_type = 'personal'
WHERE u.deleted_at IS NULL
  AND u.status = 'active'
  AND ur.role IN ('admin', 'hr', 'mentor')
GROUP BY u.id, u.full_name, ue.email
ORDER BY u.full_name ASC;

-- name: InsertOutboxEvent :exec
INSERT INTO pmrg.outbox_events (
    event_type, aggregate_type, aggregate_id, dedupe_key, payload
) VALUES (
    $1, $2, $3, $4, $5
)
ON CONFLICT (dedupe_key) DO NOTHING;

-- name: InsertNotification :exec
INSERT INTO pmrg.notifications (
    user_id, event_type, title, body, dedupe_key
) VALUES (
    $1, $2, $3, $4, $5
)
ON CONFLICT (dedupe_key) DO NOTHING;

-- name: ListUserNotifications :many
SELECT id, user_id, event_type, title, body, is_read, created_at, read_at
FROM pmrg.notifications
WHERE user_id = $1
ORDER BY created_at DESC
LIMIT 50;

-- name: GetSprintA3AdminStats :one
SELECT
    (SELECT COUNT(DISTINCT e.id) FROM pmrg.enrollments e WHERE e.application_status IN ('submitted', 'under_review')) AS submitted_eligible_for_scheduling,
    (SELECT COUNT(DISTINCT b.id) FROM pmrg.interview_bookings b WHERE b.status = 'confirmed') AS scheduled_interviews,
    (SELECT COUNT(DISTINCT b.id) FROM pmrg.interview_bookings b WHERE b.status = 'completed') AS completed_interviews,
    (SELECT COUNT(DISTINCT ev.id) FROM pmrg.interview_evaluations ev) AS evaluated_interviews,
    (SELECT COUNT(DISTINCT sd.id) FROM pmrg.selection_decisions sd WHERE sd.decision = 'selected') AS selected_candidates,
    (SELECT COUNT(DISTINCT sd.id) FROM pmrg.selection_decisions sd WHERE sd.decision = 'rejected') AS not_selected_candidates,
    (SELECT COALESCE(SUM(c.reserved_seats), 0)::bigint FROM pmrg.cohorts c) AS reserved_seats,
    (SELECT COALESCE(SUM(c.confirmed_seats), 0)::bigint FROM pmrg.cohorts c) AS confirmed_seats;
