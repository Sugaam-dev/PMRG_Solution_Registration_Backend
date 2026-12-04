-- Phase 1: Append-only audit_logs table (ARCH-01 RLS + ARCH-06 append-only enforcement).

CREATE TABLE pmrg.audit_logs (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    actor_user_id UUID,
    actor_role TEXT,
    request_id TEXT,
    ip_address INET,
    user_agent TEXT,
    action TEXT NOT NULL,
    resource_type TEXT NOT NULL,
    resource_id TEXT NOT NULL,
    before_state JSONB,
    after_state JSONB,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX idx_audit_logs_resource ON pmrg.audit_logs (resource_type, resource_id, occurred_at DESC);
CREATE INDEX idx_audit_logs_actor ON pmrg.audit_logs (actor_user_id, occurred_at DESC);
CREATE INDEX idx_audit_logs_occurred_at ON pmrg.audit_logs (occurred_at DESC);

-- Revoke all default/public/Supabase browser role privileges.
REVOKE ALL ON TABLE pmrg.audit_logs FROM PUBLIC;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') THEN
        REVOKE ALL ON TABLE pmrg.audit_logs FROM anon;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'authenticated') THEN
        REVOKE ALL ON TABLE pmrg.audit_logs FROM authenticated;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        -- Append-only: SELECT and INSERT only. No UPDATE, DELETE, TRUNCATE, or DDL.
        GRANT SELECT, INSERT ON TABLE pmrg.audit_logs TO pmrg_app;
    END IF;
END
$$;

-- ARCH-01: Enable RLS with explicit policies for pmrg_app (non-owner, NOBYPASSRLS).
-- Zero policies exist for PUBLIC, anon, or authenticated.
ALTER TABLE pmrg.audit_logs ENABLE ROW LEVEL SECURITY;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        CREATE POLICY audit_logs_app_select ON pmrg.audit_logs
            FOR SELECT TO pmrg_app
            USING (true);

        CREATE POLICY audit_logs_app_insert ON pmrg.audit_logs
            FOR INSERT TO pmrg_app
            WITH CHECK (true);
    END IF;
END
$$;
