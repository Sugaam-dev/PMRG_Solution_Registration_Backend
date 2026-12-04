-- Rollback Phase 1 foundation schema grants.
-- Keeps the pmrg schema itself intact so golang-migrate's schema_migrations table
-- (when stored in pmrg) is not destroyed during down migrations.

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        REVOKE USAGE ON SCHEMA pmrg FROM pmrg_app;
    END IF;
END
$$;
