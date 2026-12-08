ALTER TABLE finance_profiles DROP COLUMN offering_percent;
ALTER TABLE finance_envelopes
    DROP CONSTRAINT finance_envelopes_one_share,
    DROP COLUMN share_amount,
    DROP COLUMN share_percent,
    DROP COLUMN category;
