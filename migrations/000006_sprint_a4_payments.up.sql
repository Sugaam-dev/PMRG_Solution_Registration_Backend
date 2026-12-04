CREATE TABLE pmrg.programme_payment_fees (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    programme_id UUID NOT NULL REFERENCES pmrg.programmes(id),
    version INT NOT NULL CHECK (version > 0),
    amount_paise BIGINT NOT NULL CHECK (amount_paise BETWEEN 100 AND 9007199254740991),
    currency TEXT NOT NULL DEFAULT 'INR' CHECK (currency = 'INR'),
    active BOOLEAN NOT NULL,
    configured_by UUID NOT NULL REFERENCES pmrg.app_users(id),
    configured_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (programme_id, version)
);

CREATE TABLE pmrg.payment_obligations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    enrollment_id UUID NOT NULL UNIQUE REFERENCES pmrg.enrollments(id),
    reservation_id UUID NOT NULL UNIQUE REFERENCES pmrg.cohort_seat_reservations(id),
    fee_id UUID NOT NULL REFERENCES pmrg.programme_payment_fees(id),
    candidate_name TEXT NOT NULL,
    programme_name TEXT NOT NULL,
    amount_paise BIGINT NOT NULL CHECK (amount_paise BETWEEN 100 AND 9007199254740991),
    currency TEXT NOT NULL CHECK (currency = 'INR'),
    available_at TIMESTAMPTZ NOT NULL,
    deadline_at TIMESTAMPTZ NOT NULL,
    duration_hours INT NOT NULL CHECK (duration_hours > 0),
    admission_paid_at TIMESTAMPTZ,
    applied_attempt_id UUID UNIQUE,
    CHECK (deadline_at > available_at),
    CHECK ((admission_paid_at IS NULL) = (applied_attempt_id IS NULL))
);

CREATE TABLE pmrg.payment_orders (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    obligation_id UUID NOT NULL REFERENCES pmrg.payment_obligations(id),
    provider TEXT NOT NULL CHECK (provider IN ('local_mock', 'cashfree_sandbox', 'cashfree_production')),
    provider_order_id TEXT UNIQUE,
    state TEXT NOT NULL DEFAULT 'creating' CHECK (state IN ('creating', 'active', 'paid', 'closed', 'review')),
    lease_until TIMESTAMPTZ,
    expires_at TIMESTAMPTZ NOT NULL,
    customer_phone TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    reconciled_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX payment_one_open_order ON pmrg.payment_orders (obligation_id) WHERE state <> 'closed';
CREATE INDEX payment_order_history ON pmrg.payment_orders (obligation_id, created_at DESC);

CREATE TABLE pmrg.payment_attempts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id UUID NOT NULL REFERENCES pmrg.payment_orders(id),
    provider_payment_id TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL CHECK (status IN ('SUCCESS', 'PENDING', 'FAILED', 'USER_DROPPED', 'VOID', 'CANCELLED', 'NOT_ATTEMPTED')),
    amount_paise BIGINT NOT NULL CHECK (amount_paise >= 0),
    currency TEXT NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    completed_at TIMESTAMPTZ,
    verified_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX payment_attempt_order ON pmrg.payment_attempts (order_id, verified_at DESC);
ALTER TABLE pmrg.payment_obligations ADD FOREIGN KEY (applied_attempt_id) REFERENCES pmrg.payment_attempts(id);

CREATE TABLE pmrg.payment_receipts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    attempt_id UUID NOT NULL UNIQUE REFERENCES pmrg.payment_attempts(id),
    issuer TEXT NOT NULL CHECK (char_length(trim(issuer)) BETWEEN 1 AND 150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE pmrg.payment_provider_events (
    provider TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    order_ref TEXT NOT NULL,
    event_type TEXT NOT NULL,
    refund_ref TEXT,
    signed_at TIMESTAMPTZ NOT NULL,
    received_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    processed_at TIMESTAMPTZ,
    PRIMARY KEY (provider, fingerprint)
);
CREATE INDEX payment_events_pending ON pmrg.payment_provider_events (received_at) WHERE processed_at IS NULL;

CREATE TABLE pmrg.payment_exceptions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id UUID REFERENCES pmrg.payment_orders(id),
    order_ref TEXT NOT NULL,
    evidence_ref TEXT NOT NULL,
    code TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at TIMESTAMPTZ,
    UNIQUE (order_ref, evidence_ref, code)
);
CREATE INDEX payment_exceptions_order ON pmrg.payment_exceptions (order_id, created_at DESC);

CREATE TABLE pmrg.payment_refunds (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    attempt_id UUID NOT NULL REFERENCES pmrg.payment_attempts(id),
    amount_paise BIGINT NOT NULL CHECK (amount_paise > 0),
    reason TEXT NOT NULL CHECK (char_length(trim(reason)) BETWEEN 1 AND 1000),
    requested_by UUID NOT NULL REFERENCES pmrg.app_users(id),
    approved_by UUID REFERENCES pmrg.app_users(id),
    approved_at TIMESTAMPTZ,
    policy TEXT,
    state TEXT NOT NULL DEFAULT 'requested' CHECK (state IN ('requested', 'approved', 'processing', 'verified', 'failed')),
    provider_refund_id TEXT UNIQUE,
    lease_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((approved_by IS NULL) = (approved_at IS NULL)),
    CHECK (state = 'requested' OR (approved_by IS NOT NULL AND policy IS NOT NULL))
);
CREATE INDEX payment_refunds_attempt ON pmrg.payment_refunds (attempt_id, created_at DESC);

CREATE TABLE pmrg.payment_mock_evidence (
    kind TEXT NOT NULL CHECK (kind IN ('order', 'attempt', 'refund')),
    ref TEXT NOT NULL,
    order_ref TEXT NOT NULL,
    data JSONB NOT NULL,
    PRIMARY KEY (kind, ref)
);
CREATE INDEX payment_mock_order ON pmrg.payment_mock_evidence (order_ref, kind);

DO $$
DECLARE table_name text;
BEGIN
    FOREACH table_name IN ARRAY ARRAY['programme_payment_fees','payment_obligations','payment_orders',
        'payment_attempts','payment_receipts','payment_provider_events','payment_exceptions','payment_refunds','payment_mock_evidence']
    LOOP
        EXECUTE format('ALTER TABLE pmrg.%I ENABLE ROW LEVEL SECURITY', table_name);
        EXECUTE format('REVOKE ALL ON pmrg.%I FROM PUBLIC', table_name);
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') THEN
            EXECUTE format('REVOKE ALL ON pmrg.%I FROM anon', table_name);
        END IF;
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'authenticated') THEN
            EXECUTE format('REVOKE ALL ON pmrg.%I FROM authenticated', table_name);
        END IF;
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
            EXECUTE format('REVOKE ALL ON pmrg.%I FROM pmrg_app', table_name);
            EXECUTE format('GRANT SELECT, INSERT ON pmrg.%I TO pmrg_app', table_name);
            IF table_name NOT IN ('programme_payment_fees','payment_receipts') THEN
                EXECUTE format('GRANT UPDATE ON pmrg.%I TO pmrg_app', table_name);
            END IF;
            EXECUTE format('CREATE POLICY runtime_payment ON pmrg.%I TO pmrg_app USING (true) WITH CHECK (true)', table_name);
        END IF;
    END LOOP;
END
$$;
