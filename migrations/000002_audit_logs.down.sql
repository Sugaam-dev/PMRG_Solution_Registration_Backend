-- Rollback Phase 1 audit_logs table.

DROP POLICY IF EXISTS audit_logs_app_insert ON pmrg.audit_logs;
DROP POLICY IF EXISTS audit_logs_app_select ON pmrg.audit_logs;
DROP TABLE IF EXISTS pmrg.audit_logs;
