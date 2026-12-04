DROP TABLE IF EXISTS pmrg.notifications;
DROP TABLE IF EXISTS pmrg.outbox_events;
DROP TABLE IF EXISTS pmrg.cohort_seat_reservations;
DROP TABLE IF EXISTS pmrg.selection_decisions;
DROP TABLE IF EXISTS pmrg.interview_evaluations;
DROP TABLE IF EXISTS pmrg.interview_bookings;
DROP TABLE IF EXISTS pmrg.interview_slots;
DROP TABLE IF EXISTS pmrg.interview_days;

ALTER TABLE pmrg.cohorts
    DROP COLUMN IF EXISTS reservation_duration_hours;

ALTER TABLE pmrg.cohorts
    ALTER COLUMN slot_duration_minutes SET DEFAULT 60;
