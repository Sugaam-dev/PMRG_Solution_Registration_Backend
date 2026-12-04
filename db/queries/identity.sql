-- name: CreateAppUser :one
INSERT INTO pmrg.app_users (
    auth_subject,
    full_name,
    primary_email,
    phone,
    status
) VALUES (
    $1, $2, $3, $4, $5
)
RETURNING id, auth_subject, full_name, primary_email, phone, status, tokens_valid_after, last_login_at, created_at, updated_at;

-- name: GetAppUserByAuthSubject :one
SELECT id, auth_subject, full_name, primary_email, phone, status, tokens_valid_after, last_login_at, deleted_at, created_at, updated_at
FROM pmrg.app_users
WHERE auth_subject = $1
  AND deleted_at IS NULL;

-- name: GetAppUserByID :one
SELECT id, auth_subject, full_name, primary_email, phone, status, tokens_valid_after, last_login_at, deleted_at, created_at, updated_at
FROM pmrg.app_users
WHERE id = $1
  AND deleted_at IS NULL;

-- name: UpdateAppUserStatus :one
UPDATE pmrg.app_users
SET status = $2,
    tokens_valid_after = CASE WHEN $2 IN ('suspended', 'deleted') THEN date_trunc('second', now()) + interval '1 second' ELSE tokens_valid_after END,
    updated_at = now()
WHERE id = $1
  AND deleted_at IS NULL
RETURNING id, auth_subject, full_name, primary_email, phone, status, tokens_valid_after, updated_at;

-- name: TouchUserLogin :exec
UPDATE pmrg.app_users
SET last_login_at = now(),
    updated_at = now()
WHERE id = $1;

-- name: BumpTokensValidAfter :exec
UPDATE pmrg.app_users
SET tokens_valid_after = date_trunc('second', now()) + interval '1 second',
    updated_at = now()
WHERE id = $1;

-- name: ListActiveUserRoles :many
SELECT role
FROM pmrg.user_roles
WHERE user_id = $1
  AND revoked_at IS NULL
ORDER BY role ASC;

-- name: GrantUserRole :one
INSERT INTO pmrg.user_roles (user_id, role, granted_by)
VALUES ($1, $2, $3)
ON CONFLICT (user_id, role) WHERE revoked_at IS NULL
DO UPDATE SET granted_by = EXCLUDED.granted_by
RETURNING id, user_id, role, granted_by, granted_at;

-- name: RevokeUserRole :execrows
UPDATE pmrg.user_roles
SET revoked_at = now()
WHERE user_id = $1
  AND role = $2
  AND revoked_at IS NULL;

-- name: CreateUserEmail :one
INSERT INTO pmrg.user_emails (
    user_id,
    email,
    email_type,
    is_primary_login,
    is_login_enabled,
    verified_at
) VALUES (
    $1, $2, $3, $4, $5, $6
)
RETURNING id, user_id, email, email_type, is_primary_login, is_login_enabled, verified_at, created_at;

-- name: ResolveLoginEmail :one
SELECT
    ue.user_id,
    ue.email AS matched_email,
    ue.email_type,
    ue.is_login_enabled,
    ue.verified_at,
    au.auth_subject,
    au.primary_email AS canonical_email,
    au.status AS user_status
FROM pmrg.user_emails ue
JOIN pmrg.app_users au ON au.id = ue.user_id
WHERE ue.email = lower(trim($1))
  AND au.deleted_at IS NULL;

-- name: MarkUserEmailVerified :execrows
UPDATE pmrg.user_emails
SET verified_at = COALESCE(verified_at, now()),
    is_login_enabled = true
WHERE user_id = $1
  AND email = $2;

-- name: ListUserEmails :many
SELECT id, user_id, email, email_type, is_primary_login, is_login_enabled, verified_at, created_at
FROM pmrg.user_emails
WHERE user_id = $1
ORDER BY email_type ASC;

-- name: UpsertUserSession :exec
INSERT INTO pmrg.user_sessions (session_id, user_id, issued_at, expires_at, revoked_at)
VALUES ($1, $2, $3, $4, NULL)
ON CONFLICT (session_id) DO UPDATE
SET expires_at = EXCLUDED.expires_at,
    revoked_at = NULL;

-- name: GetUserSession :one
SELECT session_id, user_id, issued_at, expires_at, revoked_at
FROM pmrg.user_sessions
WHERE session_id = $1;

-- name: RevokeUserSession :exec
UPDATE pmrg.user_sessions
SET revoked_at = now()
WHERE session_id = $1
  AND revoked_at IS NULL;

-- name: RevokeAllUserSessions :exec
UPDATE pmrg.user_sessions
SET revoked_at = now()
WHERE user_id = $1
  AND revoked_at IS NULL;

-- name: InsertConsentRecord :one
INSERT INTO pmrg.consent_records (
    user_id,
    subject_email,
    consent_type,
    policy_version,
    granted,
    ip_address,
    user_agent
) VALUES (
    $1, $2, $3, $4, $5, NULLIF($6::text, '')::inet, $7
)
RETURNING id, user_id, subject_email, consent_type, policy_version, granted, recorded_at;

-- name: ListUserConsentRecords :many
SELECT id, user_id, subject_email, consent_type, policy_version, granted, recorded_at
FROM pmrg.consent_records
WHERE user_id = $1
ORDER BY recorded_at DESC
LIMIT $2 OFFSET $3;

-- name: InsertPrivacyRequest :one
INSERT INTO pmrg.privacy_requests (
    user_id,
    requester_email,
    request_type,
    details
) VALUES (
    $1, $2, $3, $4
)
RETURNING id, user_id, requester_email, request_type, status, details, submitted_at;

-- name: ListUserPrivacyRequests :many
SELECT id, user_id, requester_email, request_type, status, details, submitted_at, resolved_at
FROM pmrg.privacy_requests
WHERE user_id = $1
ORDER BY submitted_at DESC
LIMIT $2 OFFSET $3;
