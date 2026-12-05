CREATE TABLE pmrg.local_auth_credentials (
    auth_subject UUID PRIMARY KEY,
    email TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    email_verified BOOLEAN NOT NULL DEFAULT false,
    mfa_secret TEXT NOT NULL DEFAULT '',
    mfa_enrolled BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE pmrg.local_auth_refresh_tokens (
    token_hash TEXT PRIMARY KEY,
    auth_subject UUID NOT NULL REFERENCES pmrg.local_auth_credentials(auth_subject) ON DELETE CASCADE,
    session_id UUID NOT NULL,
    aal TEXT NOT NULL DEFAULT 'aal1',
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_local_auth_refresh_subject ON pmrg.local_auth_refresh_tokens (auth_subject) WHERE revoked_at IS NULL;

ALTER TABLE pmrg.local_auth_credentials ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmrg.local_auth_refresh_tokens ENABLE ROW LEVEL SECURITY;

REVOKE ALL ON pmrg.local_auth_credentials FROM PUBLIC;
REVOKE ALL ON pmrg.local_auth_refresh_tokens FROM PUBLIC;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') THEN
        REVOKE ALL ON pmrg.local_auth_credentials FROM anon;
        REVOKE ALL ON pmrg.local_auth_refresh_tokens FROM anon;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'authenticated') THEN
        REVOKE ALL ON pmrg.local_auth_credentials FROM authenticated;
        REVOKE ALL ON pmrg.local_auth_refresh_tokens FROM authenticated;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON pmrg.local_auth_credentials TO pmrg_app;
        GRANT SELECT, INSERT, UPDATE, DELETE ON pmrg.local_auth_refresh_tokens TO pmrg_app;
        CREATE POLICY local_auth_credentials_app ON pmrg.local_auth_credentials
            TO pmrg_app USING (true) WITH CHECK (true);
        CREATE POLICY local_auth_refresh_tokens_app ON pmrg.local_auth_refresh_tokens
            TO pmrg_app USING (true) WITH CHECK (true);
    END IF;
END
$$;
