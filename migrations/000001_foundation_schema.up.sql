-- Phase 1: Foundation schema hardening and role isolation.
-- Note: pmrg_migrator, pmrg_app, and schema pmrg (owned by pmrg_migrator)
-- are created by the database bootstrap script (docker/postgres/init/01-init-roles.sh).

REVOKE ALL ON SCHEMA pmrg FROM PUBLIC;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') THEN
        REVOKE ALL ON SCHEMA pmrg FROM anon;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'authenticated') THEN
        REVOKE ALL ON SCHEMA pmrg FROM authenticated;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        GRANT USAGE ON SCHEMA pmrg TO pmrg_app;
    END IF;
END
$$;
