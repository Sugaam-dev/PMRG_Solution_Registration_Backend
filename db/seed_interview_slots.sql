-- Idempotent seed script for 7 days of Admin-configurable 1-hour interview slots (IST +05:30).
-- Admins can edit, add, cancel, or reschedule any of these in /admin/slots.

BEGIN;

DO $$
DECLARE
    v_cohort_id UUID;
    v_admin_id UUID;
    v_day_id UUID;
    v_date DATE;
    v_day_label TEXT;
    v_hour INT;
    v_start TIMESTAMPTZ;
    v_end TIMESTAMPTZ;
    v_hours INT[] := ARRAY[9, 10, 11, 12, 14, 15, 16, 17, 18, 19];
    i INT;
BEGIN
    SELECT id INTO v_cohort_id FROM pmrg.cohorts WHERE code = 'cohort-2026-01' LIMIT 1;
    SELECT u.id INTO v_admin_id
    FROM pmrg.app_users u
    JOIN pmrg.user_roles r ON r.user_id = u.id
    WHERE r.role = 'admin'
    ORDER BY u.created_at ASC
    LIMIT 1;

    IF v_cohort_id IS NULL OR v_admin_id IS NULL THEN
        RAISE EXCEPTION 'Missing cohort-2026-01 or admin user';
    END IF;

    FOR i IN 1..7 LOOP
        v_date := DATE '2026-12-05' + i;
        v_day_label := TRIM(TO_CHAR(v_date, 'FMDay'));

        INSERT INTO pmrg.interview_days (cohort_id, interview_date, day_label, is_active, created_by)
        VALUES (v_cohort_id, v_date, v_day_label, true, v_admin_id)
        ON CONFLICT (cohort_id, interview_date) DO UPDATE
        SET day_label = EXCLUDED.day_label,
            is_active = true
        RETURNING id INTO v_day_id;

        FOREACH v_hour IN ARRAY v_hours LOOP
            v_start := (v_date::TEXT || ' ' || LPAD(v_hour::TEXT, 2, '0') || ':00:00+05:30')::TIMESTAMPTZ;
            v_end := v_start + INTERVAL '60 minutes';

            IF NOT EXISTS (
                SELECT 1 FROM pmrg.interview_slots
                WHERE day_id = v_day_id AND starts_at = v_start
            ) THEN
                INSERT INTO pmrg.interview_slots (
                    day_id, starts_at, ends_at, duration_minutes, capacity, booked_count, status, created_by
                ) VALUES (
                    v_day_id, v_start, v_end, 60, 1, 0, 'open', v_admin_id
                );
            END IF;
        END LOOP;
    END LOOP;
END $$;

COMMIT;
