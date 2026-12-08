ALTER TABLE pmrg.programme_payment_fees
    ADD COLUMN base_amount_paise BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN gst_rate_bps INT NOT NULL DEFAULT 1800,
    ADD COLUMN gst_amount_paise BIGINT NOT NULL DEFAULT 0;

UPDATE pmrg.programme_payment_fees
SET base_amount_paise = amount_paise,
    gst_rate_bps = 0,
    gst_amount_paise = 0;

ALTER TABLE pmrg.programme_payment_fees
    ADD CONSTRAINT chk_programme_fees_base_nonneg CHECK (base_amount_paise >= 0),
    ADD CONSTRAINT chk_programme_fees_gst_bps CHECK (gst_rate_bps BETWEEN 0 AND 10000),
    ADD CONSTRAINT chk_programme_fees_gst_nonneg CHECK (gst_amount_paise >= 0),
    ADD CONSTRAINT chk_programme_fees_total_match CHECK (base_amount_paise + gst_amount_paise = amount_paise);

ALTER TABLE pmrg.payment_obligations
    ADD COLUMN base_amount_paise BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN gst_rate_bps INT NOT NULL DEFAULT 1800,
    ADD COLUMN gst_amount_paise BIGINT NOT NULL DEFAULT 0;

UPDATE pmrg.payment_obligations
SET base_amount_paise = amount_paise,
    gst_rate_bps = 0,
    gst_amount_paise = 0;

ALTER TABLE pmrg.payment_obligations
    ADD CONSTRAINT chk_payment_obligations_base_nonneg CHECK (base_amount_paise >= 0),
    ADD CONSTRAINT chk_payment_obligations_gst_bps CHECK (gst_rate_bps BETWEEN 0 AND 10000),
    ADD CONSTRAINT chk_payment_obligations_gst_nonneg CHECK (gst_amount_paise >= 0),
    ADD CONSTRAINT chk_payment_obligations_total_match CHECK (base_amount_paise + gst_amount_paise = amount_paise);
