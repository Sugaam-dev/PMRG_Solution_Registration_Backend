-- Sprint A1: Programme, Track, Cohort, Private Files, Candidate Profiles, and Applications.
-- Preserves all existing 000001..000003 identity, consent, and audit tables.

CREATE TABLE pmrg.programmes (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    code TEXT NOT NULL UNIQUE CHECK (code ~ '^[a-z0-9-]+$'),
    name TEXT NOT NULL CHECK (char_length(trim(name)) BETWEEN 2 AND 150),
    description TEXT NOT NULL DEFAULT '',
    is_active BOOLEAN NOT NULL DEFAULT true,
    -- BIZ-02: Admin-configurable track limit; NULL means unconfigured (blocks track selection/submission).
    max_tracks_selectable INT CHECK (max_tracks_selectable IS NULL OR max_tracks_selectable > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE pmrg.cohorts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    programme_id UUID NOT NULL REFERENCES pmrg.programmes(id) ON DELETE RESTRICT,
    code TEXT NOT NULL UNIQUE CHECK (code ~ '^[a-z0-9-]+$'),
    name TEXT NOT NULL CHECK (char_length(trim(name)) BETWEEN 2 AND 150),
    status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'open', 'closed', 'active', 'completed')),
    registration_open BOOLEAN NOT NULL DEFAULT false,
    max_seats INT NOT NULL CHECK (max_seats > 0),
    -- BIZ-03: Reserved/confirmed seats are NOT incremented during registration or application submission.
    reserved_seats INT NOT NULL DEFAULT 0 CHECK (reserved_seats >= 0),
    confirmed_seats INT NOT NULL DEFAULT 0 CHECK (confirmed_seats >= 0),
    duration_months SMALLINT NOT NULL DEFAULT 6 CHECK (duration_months BETWEEN 1 AND 24),
    -- BIZ-05: Fee structure/amount undecided; 0 default avoids inventing production fees.
    monthly_fee_paise BIGINT NOT NULL DEFAULT 0 CHECK (monthly_fee_paise >= 0),
    ppo_stipend_paise BIGINT NOT NULL DEFAULT 0 CHECK (ppo_stipend_paise >= 0),
    currency CHAR(3) NOT NULL DEFAULT 'INR' CHECK (currency = 'INR'),
    tax_rate_bps INT NOT NULL DEFAULT 0 CHECK (tax_rate_bps BETWEEN 0 AND 10000),
    tax_inclusive BOOLEAN NOT NULL DEFAULT true,
    indicative_ctc_label TEXT NOT NULL DEFAULT '',
    installment2_due_month SMALLINT NOT NULL DEFAULT 2 CHECK (installment2_due_month BETWEEN 1 AND 6),
    slot_duration_minutes SMALLINT NOT NULL DEFAULT 60 CHECK (slot_duration_minutes IN (15, 30, 45, 60, 90)),
    cutoff_score SMALLINT NOT NULL DEFAULT 70 CHECK (cutoff_score BETWEEN 0 AND 100),
    min_attendance_bps INT NOT NULL DEFAULT 8500 CHECK (min_attendance_bps BETWEEN 0 AND 10000),
    weekly_target_hours_min SMALLINT NOT NULL DEFAULT 35 CHECK (weekly_target_hours_min > 0),
    weekly_target_hours_max SMALLINT NOT NULL DEFAULT 40 CHECK (weekly_target_hours_max >= weekly_target_hours_min),
    starts_on DATE,
    ends_on DATE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT chk_cohorts_seat_bounds CHECK (reserved_seats + confirmed_seats <= max_seats)
);

CREATE INDEX idx_cohorts_programme ON pmrg.cohorts (programme_id);
CREATE INDEX idx_cohorts_public_open ON pmrg.cohorts (status, registration_open) WHERE registration_open = true;

CREATE TABLE pmrg.tracks (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    programme_id UUID NOT NULL REFERENCES pmrg.programmes(id) ON DELETE RESTRICT,
    slug TEXT NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9-]+$'),
    badge TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL CHECK (char_length(trim(title)) BETWEEN 2 AND 150),
    short_title TEXT NOT NULL CHECK (char_length(trim(short_title)) BETWEEN 1 AND 80),
    tagline TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    tools JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(tools) = 'array'),
    capstone_example TEXT NOT NULL DEFAULT '',
    accent_gradient TEXT,
    glow_color TEXT,
    display_order INT NOT NULL DEFAULT 0,
    is_active BOOLEAN NOT NULL DEFAULT true,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_tracks_programme_active ON pmrg.tracks (programme_id, is_active, display_order);

CREATE TABLE pmrg.programme_faqs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    cohort_id UUID NOT NULL REFERENCES pmrg.cohorts(id) ON DELETE CASCADE,
    question TEXT NOT NULL,
    answer TEXT NOT NULL,
    display_order INT NOT NULL DEFAULT 0,
    is_published BOOLEAN NOT NULL DEFAULT true,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_programme_faqs_cohort ON pmrg.programme_faqs (cohort_id, display_order) WHERE is_published = true;

CREATE TABLE pmrg.stored_files (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_user_id UUID NOT NULL REFERENCES pmrg.app_users(id) ON DELETE RESTRICT,
    bucket TEXT NOT NULL CHECK (bucket IN ('pmrg-resumes-private', 'pmrg-credentials-private', 'pmrg-appeals-private', 'pmrg-invoices-private')),
    object_key TEXT NOT NULL,
    purpose TEXT NOT NULL CHECK (purpose IN ('resume', 'appeal_evidence', 'completion_certificate', 'ppo_offer_letter', 'invoice_pdf')),
    original_filename TEXT NOT NULL,
    declared_mime_type TEXT NOT NULL,
    detected_mime_type TEXT,
    size_bytes BIGINT NOT NULL CHECK (size_bytes > 0 AND size_bytes <= 10485760),
    sha256_hex TEXT,
    upload_status TEXT NOT NULL DEFAULT 'initiated' CHECK (upload_status IN ('initiated', 'uploaded', 'expired', 'deleted')),
    scan_status TEXT NOT NULL DEFAULT 'pending' CHECK (scan_status IN ('pending', 'scanning', 'clean', 'infected', 'scan_failed')),
    scan_detail TEXT,
    upload_expires_at TIMESTAMPTZ NOT NULL,
    uploaded_at TIMESTAMPTZ,
    scanned_at TIMESTAMPTZ,
    retention_until TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (bucket, object_key)
);

CREATE INDEX idx_stored_files_owner_purpose ON pmrg.stored_files (owner_user_id, purpose) WHERE deleted_at IS NULL;
CREATE INDEX idx_stored_files_expiry ON pmrg.stored_files (upload_status, upload_expires_at);

CREATE TABLE pmrg.student_profiles (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL UNIQUE REFERENCES pmrg.app_users(id) ON DELETE RESTRICT,
    intern_code TEXT NOT NULL UNIQUE,
    date_of_birth DATE NOT NULL CHECK (date_of_birth <= CURRENT_DATE),
    college TEXT NOT NULL CHECK (char_length(trim(college)) BETWEEN 2 AND 200),
    degree TEXT NOT NULL CHECK (char_length(trim(degree)) BETWEEN 1 AND 120),
    graduation_year SMALLINT NOT NULL CHECK (graduation_year BETWEEN 2000 AND 2100),
    city TEXT NOT NULL CHECK (char_length(trim(city)) BETWEEN 2 AND 120),
    github_url TEXT,
    linkedin_url TEXT,
    resume_file_id UUID REFERENCES pmrg.stored_files(id) ON DELETE SET NULL,
    capstone_title TEXT,
    capstone_repo_url TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE pmrg.enrollments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    student_id UUID NOT NULL REFERENCES pmrg.student_profiles(id) ON DELETE RESTRICT,
    cohort_id UUID NOT NULL REFERENCES pmrg.cohorts(id) ON DELETE RESTRICT,
    mentor_user_id UUID REFERENCES pmrg.app_users(id) ON DELETE SET NULL,
    application_status TEXT NOT NULL DEFAULT 'draft' CHECK (application_status IN ('draft', 'submitted', 'under_review', 'withdrawn')),
    onboarding_stage TEXT NOT NULL DEFAULT 'registered_unverified' CHECK (onboarding_stage IN ('registered_unverified', 'slot_booked', 'selected', 'rejected', 'paid_awaiting_email', 'onboarded', 'completed', 'withdrawn', 'suspended')),
    interaction_status TEXT NOT NULL DEFAULT 'pending' CHECK (interaction_status IN ('pending', 'slot_selected', 'completed', 'no_show', 'cancelled')),
    pathway TEXT NOT NULL DEFAULT 'pending_review' CHECK (pathway IN ('pending_review', 'ppo', 'improvement')),
    ppo_status TEXT NOT NULL DEFAULT 'evaluating' CHECK (ppo_status IN ('evaluating', 'shortlisted', 'offered', 'declined', 'not_selected')),
    current_month SMALLINT NOT NULL DEFAULT 1 CHECK (current_month BETWEEN 1 AND 6),
    attendance_bps INT NOT NULL DEFAULT 10000 CHECK (attendance_bps BETWEEN 0 AND 10000),
    submitted_at TIMESTAMPTZ,
    selected_at TIMESTAMPTZ,
    onboarded_at TIMESTAMPTZ,
    withdrawn_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (student_id, cohort_id)
);

CREATE INDEX idx_enrollments_cohort_stage ON pmrg.enrollments (cohort_id, application_status, onboarding_stage);
CREATE INDEX idx_enrollments_student ON pmrg.enrollments (student_id, created_at DESC);

CREATE TABLE pmrg.enrollment_tracks (
    enrollment_id UUID NOT NULL REFERENCES pmrg.enrollments(id) ON DELETE CASCADE,
    track_id UUID NOT NULL REFERENCES pmrg.tracks(id) ON DELETE RESTRICT,
    is_primary BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (enrollment_id, track_id)
);

CREATE UNIQUE INDEX uq_enrollment_tracks_primary ON pmrg.enrollment_tracks (enrollment_id) WHERE is_primary = true;

-- Revoke all default/public/Supabase browser role privileges.
REVOKE ALL ON TABLE
    pmrg.programmes,
    pmrg.cohorts,
    pmrg.tracks,
    pmrg.programme_faqs,
    pmrg.stored_files,
    pmrg.student_profiles,
    pmrg.enrollments,
    pmrg.enrollment_tracks
FROM PUBLIC;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') THEN
        REVOKE ALL ON TABLE pmrg.programmes, pmrg.cohorts, pmrg.tracks, pmrg.programme_faqs, pmrg.stored_files, pmrg.student_profiles, pmrg.enrollments, pmrg.enrollment_tracks FROM anon;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'authenticated') THEN
        REVOKE ALL ON TABLE pmrg.programmes, pmrg.cohorts, pmrg.tracks, pmrg.programme_faqs, pmrg.stored_files, pmrg.student_profiles, pmrg.enrollments, pmrg.enrollment_tracks FROM authenticated;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE
            pmrg.programmes,
            pmrg.cohorts,
            pmrg.tracks,
            pmrg.programme_faqs,
            pmrg.stored_files,
            pmrg.student_profiles,
            pmrg.enrollments,
            pmrg.enrollment_tracks
        TO pmrg_app;
    END IF;
END
$$;

-- ARCH-01: Enable RLS with explicit policies for pmrg_app. Zero policies for PUBLIC/anon/authenticated.
ALTER TABLE pmrg.programmes ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.cohorts ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.tracks ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.programme_faqs ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.stored_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.student_profiles ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.enrollments ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.enrollment_tracks ENABLE ROW LEVEL SECURITY;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        CREATE POLICY programmes_app_all ON pmrg.programmes FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY cohorts_app_all ON pmrg.cohorts FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY tracks_app_all ON pmrg.tracks FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY programme_faqs_app_all ON pmrg.programme_faqs FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY stored_files_app_all ON pmrg.stored_files FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY student_profiles_app_all ON pmrg.student_profiles FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY enrollments_app_all ON pmrg.enrollments FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY enrollment_tracks_app_all ON pmrg.enrollment_tracks FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
    END IF;
END
$$;
