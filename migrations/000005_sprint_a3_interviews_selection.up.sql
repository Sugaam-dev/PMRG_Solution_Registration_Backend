-- Sprint A3: Interview Scheduling, Evaluation, Selection Decisions, Seat Reservations, and Outbox/Notifications.
-- Preserves all existing 000001..000004 tables, data, and invariants.

ALTER TABLE pmrg.cohorts
    ALTER COLUMN slot_duration_minutes SET DEFAULT 30;

ALTER TABLE pmrg.cohorts
    ADD COLUMN IF NOT EXISTS reservation_duration_hours INT
    CHECK (reservation_duration_hours IS NULL OR reservation_duration_hours > 0);

CREATE TABLE pmrg.interview_days (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    cohort_id UUID NOT NULL REFERENCES pmrg.cohorts(id) ON DELETE CASCADE,
    interview_date DATE NOT NULL,
    day_label TEXT NOT NULL CHECK (char_length(trim(day_label)) BETWEEN 1 AND 120),
    is_active BOOLEAN NOT NULL DEFAULT true,
    created_by UUID REFERENCES pmrg.app_users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (cohort_id, interview_date)
);

CREATE TABLE pmrg.interview_slots (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    day_id UUID NOT NULL REFERENCES pmrg.interview_days(id) ON DELETE CASCADE,
    interviewer_user_id UUID REFERENCES pmrg.app_users(id) ON DELETE SET NULL,
    starts_at TIMESTAMPTZ NOT NULL,
    ends_at TIMESTAMPTZ NOT NULL,
    duration_minutes SMALLINT NOT NULL CHECK (duration_minutes > 0),
    capacity INT NOT NULL DEFAULT 1 CHECK (capacity = 1),
    booked_count INT NOT NULL DEFAULT 0 CHECK (booked_count >= 0 AND booked_count <= capacity),
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'blocked', 'cancelled')),
    meeting_provider TEXT,
    meeting_join_url TEXT,
    created_by UUID REFERENCES pmrg.app_users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (ends_at > starts_at),
    UNIQUE (day_id, starts_at)
);

CREATE INDEX idx_interview_slots_day_status ON pmrg.interview_slots (day_id, status, starts_at);
CREATE INDEX idx_interview_slots_interviewer ON pmrg.interview_slots (interviewer_user_id, starts_at, ends_at)
    WHERE interviewer_user_id IS NOT NULL AND status <> 'cancelled';

CREATE TABLE pmrg.interview_bookings (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    enrollment_id UUID NOT NULL REFERENCES pmrg.enrollments(id) ON DELETE RESTRICT,
    slot_id UUID NOT NULL REFERENCES pmrg.interview_slots(id) ON DELETE RESTRICT,
    interviewer_user_id UUID REFERENCES pmrg.app_users(id) ON DELETE SET NULL,
    status TEXT NOT NULL DEFAULT 'confirmed' CHECK (status IN ('confirmed', 'rescheduled', 'cancelled', 'completed', 'no_show')),
    assignment_source TEXT NOT NULL DEFAULT 'candidate_self_booked' CHECK (assignment_source IN ('candidate_self_booked', 'admin_assigned', 'admin_rescheduled')),
    meeting_provider TEXT,
    meeting_external_id TEXT,
    meeting_join_url TEXT,
    rescheduled_from_booking_id UUID REFERENCES pmrg.interview_bookings(id) ON DELETE SET NULL,
    reschedule_reason TEXT,
    booked_by_user_id UUID REFERENCES pmrg.app_users(id) ON DELETE SET NULL,
    booked_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    cancelled_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX uq_interview_bookings_active_enrollment
    ON pmrg.interview_bookings (enrollment_id)
    WHERE status IN ('confirmed', 'completed');

CREATE UNIQUE INDEX uq_interview_bookings_active_slot
    ON pmrg.interview_bookings (slot_id)
    WHERE status IN ('confirmed', 'completed');

CREATE INDEX idx_interview_bookings_slot_status ON pmrg.interview_bookings (slot_id, status);

CREATE TABLE pmrg.interview_evaluations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    booking_id UUID NOT NULL UNIQUE REFERENCES pmrg.interview_bookings(id) ON DELETE RESTRICT,
    enrollment_id UUID NOT NULL UNIQUE REFERENCES pmrg.enrollments(id) ON DELETE RESTRICT,
    evaluator_user_id UUID NOT NULL REFERENCES pmrg.app_users(id) ON DELETE RESTRICT,
    score SMALLINT NOT NULL CHECK (score BETWEEN 0 AND 100),
    remarks TEXT NOT NULL CHECK (char_length(trim(remarks)) BETWEEN 1 AND 2000),
    recommendation TEXT NOT NULL CHECK (recommendation IN ('recommend_select', 'recommend_reject', 'on_hold')),
    evaluated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE pmrg.selection_decisions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    enrollment_id UUID NOT NULL UNIQUE REFERENCES pmrg.enrollments(id) ON DELETE RESTRICT,
    booking_id UUID NOT NULL REFERENCES pmrg.interview_bookings(id) ON DELETE RESTRICT,
    evaluation_id UUID NOT NULL REFERENCES pmrg.interview_evaluations(id) ON DELETE RESTRICT,
    decision TEXT NOT NULL CHECK (decision IN ('selected', 'rejected')),
    decision_notes TEXT,
    decided_by_user_id UUID NOT NULL REFERENCES pmrg.app_users(id) ON DELETE RESTRICT,
    decided_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE pmrg.cohort_seat_reservations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    enrollment_id UUID NOT NULL UNIQUE REFERENCES pmrg.enrollments(id) ON DELETE RESTRICT,
    cohort_id UUID NOT NULL REFERENCES pmrg.cohorts(id) ON DELETE RESTRICT,
    selection_decision_id UUID NOT NULL UNIQUE REFERENCES pmrg.selection_decisions(id) ON DELETE RESTRICT,
    status TEXT NOT NULL DEFAULT 'reserved' CHECK (status IN ('reserved', 'confirmed', 'released')),
    reservation_duration_hours_snapshot INT CHECK (reservation_duration_hours_snapshot IS NULL OR reservation_duration_hours_snapshot > 0),
    payment_deadline_at TIMESTAMPTZ,
    payment_eligible BOOLEAN NOT NULL DEFAULT true,
    reserved_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    confirmed_at TIMESTAMPTZ,
    released_at TIMESTAMPTZ
);

CREATE INDEX idx_cohort_seat_reservations_cohort_status ON pmrg.cohort_seat_reservations (cohort_id, status);

CREATE TABLE pmrg.outbox_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    event_type TEXT NOT NULL,
    aggregate_type TEXT NOT NULL,
    aggregate_id UUID NOT NULL,
    dedupe_key TEXT NOT NULL UNIQUE,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'completed', 'dead_letter')),
    attempts INT NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts INT NOT NULL DEFAULT 5 CHECK (max_attempts > 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_error TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at TIMESTAMPTZ
);

CREATE INDEX idx_outbox_events_pending ON pmrg.outbox_events (status, next_attempt_at)
    WHERE status IN ('pending', 'processing');

CREATE TABLE pmrg.notifications (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES pmrg.app_users(id) ON DELETE CASCADE,
    event_type TEXT NOT NULL,
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    dedupe_key TEXT NOT NULL UNIQUE,
    is_read BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    read_at TIMESTAMPTZ
);

CREATE INDEX idx_notifications_user_unread ON pmrg.notifications (user_id, is_read, created_at DESC);

-- Revoke all default/public/Supabase browser role privileges.
REVOKE ALL ON TABLE
    pmrg.interview_days,
    pmrg.interview_slots,
    pmrg.interview_bookings,
    pmrg.interview_evaluations,
    pmrg.selection_decisions,
    pmrg.cohort_seat_reservations,
    pmrg.outbox_events,
    pmrg.notifications
FROM PUBLIC;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') THEN
        REVOKE ALL ON TABLE pmrg.interview_days, pmrg.interview_slots, pmrg.interview_bookings, pmrg.interview_evaluations, pmrg.selection_decisions, pmrg.cohort_seat_reservations, pmrg.outbox_events, pmrg.notifications FROM anon;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'authenticated') THEN
        REVOKE ALL ON TABLE pmrg.interview_days, pmrg.interview_slots, pmrg.interview_bookings, pmrg.interview_evaluations, pmrg.selection_decisions, pmrg.cohort_seat_reservations, pmrg.outbox_events, pmrg.notifications FROM authenticated;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE
            pmrg.interview_days,
            pmrg.interview_slots,
            pmrg.interview_bookings,
            pmrg.interview_evaluations,
            pmrg.selection_decisions,
            pmrg.cohort_seat_reservations,
            pmrg.outbox_events,
            pmrg.notifications
        TO pmrg_app;
    END IF;
END
$$;

-- ARCH-01: Enable RLS with explicit policies for pmrg_app. Zero policies for PUBLIC/anon/authenticated.
ALTER TABLE pmrg.interview_days ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.interview_slots ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.interview_bookings ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.interview_evaluations ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.selection_decisions ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.cohort_seat_reservations ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.outbox_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.notifications ENABLE ROW LEVEL SECURITY;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        CREATE POLICY interview_days_app_all ON pmrg.interview_days FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY interview_slots_app_all ON pmrg.interview_slots FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY interview_bookings_app_all ON pmrg.interview_bookings FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY interview_evaluations_app_all ON pmrg.interview_evaluations FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY selection_decisions_app_all ON pmrg.selection_decisions FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY cohort_seat_reservations_app_all ON pmrg.cohort_seat_reservations FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY outbox_events_app_all ON pmrg.outbox_events FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY notifications_app_all ON pmrg.notifications FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
    END IF;
END
$$;
