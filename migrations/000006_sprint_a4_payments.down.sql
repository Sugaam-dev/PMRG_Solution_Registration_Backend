-- Financial records and activated deadlines require a forward remediation once in use.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pmrg.programme_payment_fees)
       OR EXISTS (SELECT 1 FROM pmrg.payment_provider_events) THEN
        RAISE EXCEPTION 'Payment history exists. Use a forward migration.';
    END IF;
END
$$;
DROP TABLE pmrg.payment_mock_evidence, pmrg.payment_refunds, pmrg.payment_exceptions,
    pmrg.payment_provider_events, pmrg.payment_receipts, pmrg.payment_attempts,
    pmrg.payment_orders, pmrg.payment_obligations, pmrg.programme_payment_fees;
