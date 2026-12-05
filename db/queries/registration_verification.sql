-- name: LockPendingRegistration :one
SELECT id, auth_subject FROM pmrg.app_users
WHERE primary_email = sqlc.arg(email) AND status = 'pending_verification'
FOR UPDATE;

-- name: GetRegistrationVerification :one
SELECT event_id, failed_attempts, consumed_at, expires_at <= clock_timestamp() AS expired,
    issued_at + interval '60 seconds' > clock_timestamp() AS cooldown
FROM pmrg.registration_verifications WHERE user_id = $1;

-- name: QueueRegistrationVerification :exec
WITH event AS (
    INSERT INTO pmrg.outbox_events (id, event_type, aggregate_type, aggregate_id, dedupe_key)
    VALUES (sqlc.arg(event_id), 'registration_verification', 'app_user', sqlc.arg(user_id),
        'registration_verification.' || sqlc.arg(event_id)::uuid::text)
    RETURNING id
)
INSERT INTO pmrg.registration_verifications (user_id, event_id)
SELECT sqlc.arg(user_id), id FROM event
ON CONFLICT (user_id) DO UPDATE SET event_id = excluded.event_id, issued_at = excluded.issued_at,
    expires_at = excluded.expires_at, failed_attempts = 0, consumed_at = NULL;

-- name: IncrementRegistrationVerificationAttempts :exec
UPDATE pmrg.registration_verifications SET failed_attempts = failed_attempts + 1 WHERE user_id = $1;

-- name: ConsumeRegistrationVerification :execrows
UPDATE pmrg.registration_verifications SET consumed_at = clock_timestamp()
WHERE user_id = $1 AND expires_at > clock_timestamp() AND consumed_at IS NULL;
