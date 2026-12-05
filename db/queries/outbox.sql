-- name: ClaimEmailNotification :one
WITH next_event AS (
    SELECT o.id, u.primary_email, coalesce(n.title, '')::text AS title, coalesce(n.body, '')::text AS body
    FROM pmrg.outbox_events o
    LEFT JOIN pmrg.notifications n USING (dedupe_key)
    LEFT JOIN pmrg.registration_verifications v ON v.event_id = o.id
    JOIN pmrg.app_users u ON u.id = coalesce(n.user_id, v.user_id)
    WHERE o.status IN ('pending','processing') AND o.next_attempt_at <= now() AND o.attempts < o.max_attempts
      AND (n.id IS NOT NULL OR (v.expires_at > now() AND v.consumed_at IS NULL
           AND v.failed_attempts < 5 AND u.status = 'pending_verification'))
    ORDER BY o.next_attempt_at, o.id LIMIT 1 FOR UPDATE OF o SKIP LOCKED
)
UPDATE pmrg.outbox_events o SET status = 'processing', attempts = attempts + 1,
    next_attempt_at = now() + interval '30 seconds'
FROM next_event n WHERE o.id = n.id
RETURNING o.id, o.event_type, o.attempts, n.primary_email, n.title, n.body;

-- name: FinishEmailNotification :execrows
UPDATE pmrg.outbox_events SET status = CASE WHEN sqlc.arg(delivered)::boolean THEN 'completed'
    WHEN sqlc.arg(permanent)::boolean OR attempts >= max_attempts THEN 'dead_letter' ELSE 'pending' END,
    completed_at = CASE WHEN sqlc.arg(delivered) THEN now() ELSE NULL END,
    last_error = CASE WHEN sqlc.arg(delivered) THEN NULL ELSE sqlc.arg(error_code)::text END,
    next_attempt_at = now() + interval '5 seconds' * power(2, least(attempts, 8))
WHERE id = sqlc.arg(id) AND status = 'processing' AND attempts = sqlc.arg(claim_attempt);

-- name: ExpireEmailNotifications :exec
UPDATE pmrg.outbox_events o SET status = 'dead_letter', last_error = CASE
    WHEN o.event_type = 'registration_verification' THEN 'registration_verification_inactive'
    ELSE 'smtp_lease_expired' END
WHERE o.status IN ('pending', 'processing') AND o.next_attempt_at <= now()
  AND ((o.event_type = 'registration_verification' AND NOT EXISTS (
        SELECT 1 FROM pmrg.registration_verifications v JOIN pmrg.app_users u ON u.id = v.user_id
        WHERE v.event_id = o.id AND v.expires_at > now() AND v.consumed_at IS NULL
          AND v.failed_attempts < 5 AND u.status = 'pending_verification'))
    OR (o.status = 'processing' AND o.attempts >= o.max_attempts AND (
        o.event_type = 'registration_verification' OR EXISTS (
            SELECT 1 FROM pmrg.notifications n WHERE n.dedupe_key = o.dedupe_key))));
