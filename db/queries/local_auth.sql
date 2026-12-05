-- name: CreateLocalAuthCredential :one
INSERT INTO pmrg.local_auth_credentials (
    auth_subject, email, password_hash, email_verified
) VALUES (
    $1, lower($2), $3, $4
)
RETURNING auth_subject, email, password_hash, email_verified, mfa_secret, mfa_enrolled;

-- name: GetLocalAuthCredentialByEmail :one
SELECT auth_subject, email, password_hash, email_verified, mfa_secret, mfa_enrolled
FROM pmrg.local_auth_credentials
WHERE email = lower($1);

-- name: GetLocalAuthCredentialBySubject :one
SELECT auth_subject, email, password_hash, email_verified, mfa_secret, mfa_enrolled
FROM pmrg.local_auth_credentials
WHERE auth_subject = $1;

-- name: DeleteLocalAuthCredential :exec
DELETE FROM pmrg.local_auth_credentials
WHERE auth_subject = $1;

-- name: MarkLocalAuthEmailVerified :exec
UPDATE pmrg.local_auth_credentials
SET email_verified = true, updated_at = now()
WHERE auth_subject = $1;

-- name: UpdateLocalAuthPasswordHash :exec
UPDATE pmrg.local_auth_credentials
SET password_hash = $2, updated_at = now()
WHERE auth_subject = $1;

-- name: SetLocalAuthMFASecret :exec
UPDATE pmrg.local_auth_credentials
SET mfa_secret = $2, mfa_enrolled = false, updated_at = now()
WHERE auth_subject = $1;

-- name: EnableLocalAuthMFA :exec
UPDATE pmrg.local_auth_credentials
SET mfa_enrolled = true, updated_at = now()
WHERE auth_subject = $1;

-- name: InsertLocalAuthRefreshToken :exec
INSERT INTO pmrg.local_auth_refresh_tokens (
    token_hash, auth_subject, session_id, aal, expires_at
) VALUES (
    $1, $2, $3, $4, $5
);

-- name: ConsumeLocalAuthRefreshToken :one
UPDATE pmrg.local_auth_refresh_tokens
SET revoked_at = now()
WHERE token_hash = $1
  AND revoked_at IS NULL
  AND expires_at > now()
RETURNING auth_subject, session_id, aal;

-- name: RevokeLocalAuthRefreshTokensBySubject :exec
UPDATE pmrg.local_auth_refresh_tokens
SET revoked_at = now()
WHERE auth_subject = $1
  AND revoked_at IS NULL;

-- name: RevokeLocalAuthRefreshTokensBySession :exec
UPDATE pmrg.local_auth_refresh_tokens
SET revoked_at = now()
WHERE session_id = $1
  AND revoked_at IS NULL;
