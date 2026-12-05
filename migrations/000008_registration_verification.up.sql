CREATE TABLE pmrg.registration_verifications (
    user_id UUID PRIMARY KEY REFERENCES pmrg.app_users(id) ON DELETE CASCADE,
    event_id UUID NOT NULL UNIQUE REFERENCES pmrg.outbox_events(id) ON DELETE CASCADE,
    issued_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL DEFAULT now() + interval '10 minutes',
    failed_attempts INT NOT NULL DEFAULT 0 CHECK (failed_attempts BETWEEN 0 AND 5),
    consumed_at TIMESTAMPTZ
);

ALTER TABLE pmrg.registration_verifications ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON pmrg.registration_verifications FROM PUBLIC;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') THEN
        REVOKE ALL ON pmrg.registration_verifications FROM anon;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'authenticated') THEN
        REVOKE ALL ON pmrg.registration_verifications FROM authenticated;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
        GRANT SELECT, INSERT, UPDATE ON pmrg.registration_verifications TO pmrg_app;
        CREATE POLICY registration_verifications_app ON pmrg.registration_verifications
            TO pmrg_app USING (true) WITH CHECK (true);
    END IF;
END
$$;
