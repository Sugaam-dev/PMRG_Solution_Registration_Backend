-- name: ClaimLocalNotification :one
WITH next_event AS (
    SELECT o.id, u.primary_email, n.title, n.body
    FROM pmrg.outbox_events o JOIN pmrg.notifications n USING (dedupe_key)
    JOIN pmrg.app_users u ON u.id = n.user_id
    WHERE o.status IN ('pending','processing') AND o.next_attempt_at <= now() AND o.attempts < o.max_attempts
    ORDER BY o.next_attempt_at, o.id LIMIT 1 FOR UPDATE OF o SKIP LOCKED
)
UPDATE pmrg.outbox_events o SET status = 'processing', attempts = attempts + 1,
    next_attempt_at = now() + interval '30 seconds'
FROM next_event n WHERE o.id = n.id RETURNING o.id, o.dedupe_key, o.attempts, n.primary_email, n.title, n.body;

-- name: FinishLocalNotification :exec
UPDATE pmrg.outbox_events SET status = CASE WHEN sqlc.arg(delivered)::boolean THEN 'completed'
    WHEN attempts >= max_attempts THEN 'dead_letter' ELSE 'pending' END,
    completed_at = CASE WHEN sqlc.arg(delivered) THEN now() ELSE NULL END,
    last_error = CASE WHEN sqlc.arg(delivered) THEN NULL ELSE 'local_smtp_delivery_failed' END,
    next_attempt_at = now() + interval '5 seconds' * power(2, least(attempts, 8))
WHERE id = sqlc.arg(id) AND status = 'processing' AND attempts = sqlc.arg(claim_attempt);

-- name: ExpireLocalNotificationLeases :exec
UPDATE pmrg.outbox_events SET status = 'dead_letter', last_error = 'local_smtp_lease_expired'
WHERE status = 'processing' AND attempts >= max_attempts AND next_attempt_at <= now();
