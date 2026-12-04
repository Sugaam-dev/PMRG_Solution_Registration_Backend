-- name: CheckFoundationReady :one
SELECT
    EXISTS (
        SELECT 1
        FROM information_schema.tables
        WHERE table_schema = 'pmrg'
          AND table_name = 'audit_logs'
    ) AS ready,
    current_user::text AS db_user;

-- name: InsertAuditLog :one
INSERT INTO pmrg.audit_logs (
    actor_user_id,
    actor_role,
    request_id,
    ip_address,
    user_agent,
    action,
    resource_type,
    resource_id,
    before_state,
    after_state,
    metadata
) VALUES (
    $1, $2, $3, NULLIF($4::text, '')::inet, $5, $6, $7, $8, $9, $10, $11
)
RETURNING id, occurred_at;

-- name: CountAuditLogsByResource :one
SELECT COUNT(*)::bigint AS total
FROM pmrg.audit_logs
WHERE resource_type = $1
  AND resource_id = $2;
