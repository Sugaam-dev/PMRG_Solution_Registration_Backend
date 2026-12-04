-- Phase 2: Identity, RBAC, Dual-Email, Session Revocation, Consent (ARCH-06), and Privacy Requests.

CREATE TABLE pmrg.app_users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    auth_subject UUID NOT NULL UNIQUE,
    full_name TEXT NOT NULL CHECK (char_length(trim(full_name)) BETWEEN 2 AND 150),
    primary_email TEXT NOT NULL UNIQUE CHECK (primary_email = lower(trim(primary_email))),
    phone TEXT,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('pending_verification', 'active', 'suspended', 'deleted')),
    tokens_valid_after TIMESTAMPTZ NOT NULL DEFAULT date_trunc('second', now()),
    last_login_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_app_users_status_active ON pmrg.app_users (status) WHERE deleted_at IS NULL;

CREATE TABLE pmrg.user_roles (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES pmrg.app_users(id) ON DELETE CASCADE,
    role TEXT NOT NULL CHECK (role IN ('student', 'mentor', 'hr', 'admin')),
    granted_by UUID REFERENCES pmrg.app_users(id) ON DELETE SET NULL,
    granted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX uq_user_roles_active ON pmrg.user_roles (user_id, role) WHERE revoked_at IS NULL;
CREATE INDEX idx_user_roles_user_active ON pmrg.user_roles (user_id) WHERE revoked_at IS NULL;

CREATE TABLE pmrg.user_emails (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES pmrg.app_users(id) ON DELETE CASCADE,
    email TEXT NOT NULL UNIQUE CHECK (email = lower(trim(email))),
    email_type TEXT NOT NULL CHECK (email_type IN ('personal', 'company')),
    is_primary_login BOOLEAN NOT NULL DEFAULT false,
    is_login_enabled BOOLEAN NOT NULL DEFAULT false,
    verified_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT chk_user_emails_company_domain CHECK (email_type <> 'company' OR email LIKE '%@pmrgsolution.com')
);

CREATE UNIQUE INDEX uq_user_emails_user_type ON pmrg.user_emails (user_id, email_type);

CREATE TABLE pmrg.user_sessions (
    session_id TEXT PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES pmrg.app_users(id) ON DELETE CASCADE,
    issued_at TIMESTAMPTZ NOT NULL DEFAULT date_trunc('second', now()),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ
);

CREATE INDEX idx_user_sessions_user_active ON pmrg.user_sessions (user_id) WHERE revoked_at IS NULL;

CREATE TABLE pmrg.consent_records (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID REFERENCES pmrg.app_users(id) ON DELETE SET NULL,
    subject_email TEXT NOT NULL CHECK (subject_email = lower(trim(subject_email))),
    consent_type TEXT NOT NULL CHECK (consent_type IN ('programme_terms', 'privacy_policy', 'marketing_newsletter', 'cookie_analytics', 'parental_consent')),
    policy_version TEXT NOT NULL CHECK (char_length(trim(policy_version)) >= 1),
    granted BOOLEAN NOT NULL,
    ip_address INET,
    user_agent TEXT,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_consent_records_user_type ON pmrg.consent_records (user_id, consent_type, recorded_at DESC);
CREATE INDEX idx_consent_records_email ON pmrg.consent_records (subject_email, recorded_at DESC);

CREATE TABLE pmrg.privacy_requests (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID REFERENCES pmrg.app_users(id) ON DELETE SET NULL,
    requester_email TEXT NOT NULL CHECK (requester_email = lower(trim(requester_email))),
    request_type TEXT NOT NULL CHECK (request_type IN ('access', 'correction', 'erasure', 'withdraw_consent', 'grievance')),
    status TEXT NOT NULL DEFAULT 'submitted' CHECK (status IN ('submitted', 'verifying', 'in_progress', 'completed', 'rejected')),
    details TEXT NOT NULL CHECK (char_length(trim(details)) >= 5),
    handled_by UUID REFERENCES pmrg.app_users(id) ON DELETE SET NULL,
    resolution_notes TEXT,
    submitted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at TIMESTAMPTZ
);

CREATE INDEX idx_privacy_requests_user ON pmrg.privacy_requests (user_id, submitted_at DESC);

-- Revoke all default/public/Supabase browser role privileges.
REVOKE ALL ON TABLE pmrg.app_users, pmrg.user_roles, pmrg.user_emails, pmrg.user_sessions, pmrg.consent_records, pmrg.privacy_requests FROM PUBLIC;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') THEN
        REVOKE ALL ON TABLE pmrg.app_users, pmrg.user_roles, pmrg.user_emails, pmrg.user_sessions, pmrg.consent_records, pmrg.privacy_requests FROM anon;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'authenticated') THEN
        REVOKE ALL ON TABLE pmrg.app_users, pmrg.user_roles, pmrg.user_emails, pmrg.user_sessions, pmrg.consent_records, pmrg.privacy_requests FROM authenticated;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE pmrg.app_users, pmrg.user_roles, pmrg.user_emails, pmrg.user_sessions, pmrg.privacy_requests TO pmrg_app;
        -- ARCH-06: consent_records is append-only (SELECT + INSERT only).
        GRANT SELECT, INSERT ON TABLE pmrg.consent_records TO pmrg_app;
    END IF;
END
$$;

-- ARCH-01: Enable RLS with explicit policies for pmrg_app. Zero policies for PUBLIC/anon/authenticated.
ALTER TABLE pmrg.app_users ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.user_roles ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.user_emails ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.user_sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.consent_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.privacy_requests ENABLE ROW LEVEL SECURITY;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        CREATE POLICY app_users_app_all ON pmrg.app_users FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY user_roles_app_all ON pmrg.user_roles FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY user_emails_app_all ON pmrg.user_emails FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY user_sessions_app_all ON pmrg.user_sessions FOR ALL TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY privacy_requests_app_all ON pmrg.privacy_requests FOR ALL TO pmrg_app USING (true) WITH CHECK (true);

        -- Append-only RLS policies for consent_records.
        CREATE POLICY consent_records_app_select ON pmrg.consent_records FOR SELECT TO pmrg_app USING (true);
        CREATE POLICY consent_records_app_insert ON pmrg.consent_records FOR INSERT TO pmrg_app WITH CHECK (true);
    END IF;
END
$$;
