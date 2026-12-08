ALTER TABLE pmrg.payment_obligations
    DROP CONSTRAINT IF EXISTS chk_payment_obligations_total_match,
    DROP CONSTRAINT IF EXISTS chk_payment_obligations_gst_nonneg,
    DROP CONSTRAINT IF EXISTS chk_payment_obligations_gst_bps,
    DROP CONSTRAINT IF EXISTS chk_payment_obligations_base_nonneg,
    DROP COLUMN IF EXISTS gst_amount_paise,
    DROP COLUMN IF EXISTS gst_rate_bps,
    DROP COLUMN IF EXISTS base_amount_paise;

ALTER TABLE pmrg.programme_payment_fees
    DROP CONSTRAINT IF EXISTS chk_programme_fees_total_match,
    DROP CONSTRAINT IF EXISTS chk_programme_fees_gst_nonneg,
    DROP CONSTRAINT IF EXISTS chk_programme_fees_gst_bps,
    DROP CONSTRAINT IF EXISTS chk_programme_fees_base_nonneg,
    DROP COLUMN IF EXISTS gst_amount_paise,
    DROP COLUMN IF EXISTS gst_rate_bps,
    DROP COLUMN IF EXISTS base_amount_paise;
