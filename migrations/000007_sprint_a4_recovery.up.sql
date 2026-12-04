ALTER TABLE pmrg.payment_orders ADD COLUMN next_check_at TIMESTAMPTZ NOT NULL DEFAULT now();
CREATE INDEX payment_order_poll ON pmrg.payment_orders (provider, next_check_at)
    WHERE state IN ('creating','active','review','paid');

ALTER TABLE pmrg.payment_provider_events
    ADD COLUMN attempts INT NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 8),
    ADD COLUMN next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now();
DROP INDEX pmrg.payment_events_pending;
CREATE INDEX payment_events_pending ON pmrg.payment_provider_events (provider, next_attempt_at)
    WHERE processed_at IS NULL;
