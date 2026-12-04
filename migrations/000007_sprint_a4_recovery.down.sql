DROP INDEX pmrg.payment_order_poll;
ALTER TABLE pmrg.payment_orders DROP COLUMN next_check_at;
DROP INDEX pmrg.payment_events_pending;
ALTER TABLE pmrg.payment_provider_events DROP COLUMN attempts, DROP COLUMN next_attempt_at;
CREATE INDEX payment_events_pending ON pmrg.payment_provider_events (received_at) WHERE processed_at IS NULL;
