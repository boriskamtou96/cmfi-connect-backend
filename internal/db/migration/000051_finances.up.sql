-- Mes finances: the commitments of the « Imitateurs de ZTF dans les Finances »
-- and the money a member notes, for that member only. Amounts are integers in
-- the minor unit of the member's currency. Nobody else reads an amount: the
-- authorities a member shares with get the month's balance in percents and
-- yes/no, the admins counts by country (small groups hidden).
CREATE TABLE finance_profiles (
    user_id BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    -- ISO 4217, from the list the API accepts; locked once something is noted
    currency TEXT NOT NULL DEFAULT 'XAF',
    budget_commitment BOOLEAN NOT NULL DEFAULT FALSE,
    tithe_commitment BOOLEAN NOT NULL DEFAULT FALSE,
    offering_commitment BOOLEAN NOT NULL DEFAULT FALSE,
    -- the share of the incomes to put aside, null when none was chosen
    savings_percent SMALLINT CHECK (savings_percent BETWEEN 0 AND 100),
    has_savings BOOLEAN NOT NULL DEFAULT FALSE,
    -- the savings declared when signing
    savings_start BIGINT NOT NULL DEFAULT 0 CHECK (savings_start >= 0),
    -- the member's answer, used while no debt is noted
    in_debt BOOLEAN NOT NULL DEFAULT FALSE,
    -- the 6 steps out of debt of the sheet, ticked or not
    debt_steps BOOLEAN[] NOT NULL DEFAULT '{f,f,f,f,f,f}' CHECK (cardinality(debt_steps) = 6),
    committed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- the budget's envelopes (Logement, Nourriture…); archived rather than
-- deleted once an expense is in them
CREATE TABLE finance_envelopes (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 40),
    position INT NOT NULL DEFAULT 0,
    archived_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX finance_envelopes_user ON finance_envelopes (user_id);

-- what is planned in an envelope for a month (its 1st day)
CREATE TABLE finance_budgets (
    envelope_id BIGINT NOT NULL REFERENCES finance_envelopes(id) ON DELETE CASCADE,
    month DATE NOT NULL CHECK (EXTRACT(DAY FROM month) = 1),
    planned BIGINT NOT NULL CHECK (planned >= 0),
    PRIMARY KEY (envelope_id, month)
);

-- the money noted: an income, the tithe or an offering given, an expense (in
-- an envelope), money put aside or taken back from the savings
CREATE TABLE finance_entries (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('income', 'tithe', 'offering', 'expense', 'saving', 'withdrawal')),
    amount BIGINT NOT NULL CHECK (amount > 0),
    day DATE NOT NULL,
    envelope_id BIGINT REFERENCES finance_envelopes(id),
    note TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((kind = 'expense') = (envelope_id IS NOT NULL))
);
CREATE INDEX finance_entries_user_day ON finance_entries (user_id, day);
CREATE INDEX finance_entries_envelope ON finance_entries (envelope_id) WHERE envelope_id IS NOT NULL;

-- the debts and their repayments; a debt is settled once its repayments
-- reach its amount (nothing stored for it)
CREATE TABLE debts (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    creditor TEXT NOT NULL CHECK (char_length(creditor) BETWEEN 1 AND 60),
    amount BIGINT NOT NULL CHECK (amount > 0),
    started_on DATE NOT NULL,
    due_on DATE,
    note TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX debts_user ON debts (user_id);

CREATE TABLE debt_payments (
    id BIGSERIAL PRIMARY KEY,
    debt_id BIGINT NOT NULL REFERENCES debts(id) ON DELETE CASCADE,
    amount BIGINT NOT NULL CHECK (amount > 0),
    paid_on DATE NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX debt_payments_debt ON debt_payments (debt_id);

-- whether the member shares their monthly finance balance with this
-- authority: off until they turn it on
ALTER TABLE authorities ADD COLUMN shares_finances BOOLEAN NOT NULL DEFAULT FALSE;
