-- Rollback Phase 2 identity, RBAC, session, consent, and privacy request tables.

DROP TABLE IF EXISTS pmrg.privacy_requests;
DROP TABLE IF EXISTS pmrg.consent_records;
DROP TABLE IF EXISTS pmrg.user_sessions;
DROP TABLE IF EXISTS pmrg.user_emails;
DROP TABLE IF EXISTS pmrg.user_roles;
DROP TABLE IF EXISTS pmrg.app_users;
