-- Mes finances, the month's plan: an envelope says what it is for and what
-- part of the month it takes, so the plan fills itself from the incomes.
ALTER TABLE finance_envelopes
    -- what the envelope is for (the benchmarks of the advice); null until chosen
    ADD COLUMN category TEXT CHECK (category IN ('housing', 'food', 'transport', 'utilities',
        'health', 'education', 'family', 'clothing', 'leisure', 'other')),
    -- its part of the month's incomes, in percent…
    ADD COLUMN share_percent SMALLINT CHECK (share_percent BETWEEN 1 AND 100),
    -- …or a fixed amount a month, in the minor unit; neither: planned by hand,
    -- month after month (finance_budgets, copied from the month before)
    ADD COLUMN share_amount BIGINT CHECK (share_amount > 0),
    ADD CONSTRAINT finance_envelopes_one_share CHECK (share_percent IS NULL OR share_amount IS NULL);

-- For an envelope with a share, a row of finance_budgets is no longer a copy:
-- it is the amount the member typed for that month, or what a past month had
-- planned when its share changed (the past keeps its amounts).

-- the part of the incomes given as offerings, null until chosen (the tithe is
-- always a tenth)
ALTER TABLE finance_profiles
    ADD COLUMN offering_percent SMALLINT CHECK (offering_percent BETWEEN 0 AND 100);
