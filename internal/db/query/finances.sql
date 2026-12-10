-- Mes finances: each member's own (see migration 000051).

-- name: GetFinanceProfile :one
SELECT * FROM finance_profiles WHERE user_id = $1;

-- name: UpsertFinanceProfile :one
INSERT INTO finance_profiles (user_id, currency, budget_commitment, tithe_commitment,
    offering_commitment, savings_percent, has_savings, savings_start, in_debt, debt_steps,
    offering_percent)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (user_id) DO UPDATE
SET currency = EXCLUDED.currency,
    budget_commitment = EXCLUDED.budget_commitment,
    tithe_commitment = EXCLUDED.tithe_commitment,
    offering_commitment = EXCLUDED.offering_commitment,
    savings_percent = EXCLUDED.savings_percent,
    has_savings = EXCLUDED.has_savings,
    savings_start = EXCLUDED.savings_start,
    in_debt = EXCLUDED.in_debt,
    debt_steps = EXCLUDED.debt_steps,
    offering_percent = EXCLUDED.offering_percent,
    updated_at = now()
RETURNING *;

-- name: CountFinanceRecords :one
-- What locks the currency: the entries and the debts noted.
SELECT ((SELECT COUNT(*) FROM finance_entries e WHERE e.user_id = @user_id::bigint)
      + (SELECT COUNT(*) FROM debts d WHERE d.user_id = @user_id::bigint))::bigint AS records;

-- name: ListFinanceEnvelopes :many
SELECT * FROM finance_envelopes
WHERE user_id = $1 AND archived_at IS NULL
ORDER BY position, id;

-- name: GetFinanceEnvelope :one
SELECT * FROM finance_envelopes WHERE id = $1 AND user_id = $2;

-- name: CreateFinanceEnvelope :one
-- A new envelope comes last.
INSERT INTO finance_envelopes (user_id, name, position, category, share_percent, share_amount, client_id)
VALUES (@user_id::bigint, @name::text,
        COALESCE((SELECT MAX(position) + 1 FROM finance_envelopes
                  WHERE user_id = @user_id::bigint AND archived_at IS NULL), 0),
        sqlc.narg(category), sqlc.narg(share_percent), sqlc.narg(share_amount), sqlc.narg(client_id))
RETURNING *;

-- name: FinanceEnvelopeByClientID :one
-- The envelope already made for this id of the phone (a creation sent again).
SELECT * FROM finance_envelopes WHERE user_id = @user_id::bigint AND client_id = @client_id::uuid;

-- name: UpdateFinanceEnvelope :one
-- Run it in UpdateFinanceEnvelopeTx: a share that changes leaves the past
-- months their amounts.
UPDATE finance_envelopes
SET name = $3, position = $4, category = $5, share_percent = $6, share_amount = $7
WHERE id = $1 AND user_id = $2 AND archived_at IS NULL
RETURNING *;

-- name: LockFinanceEnvelope :one
-- The envelope in use, held until the transaction ends (UpdateFinanceEnvelopeTx).
SELECT * FROM finance_envelopes
WHERE id = $1 AND user_id = $2 AND archived_at IS NULL
FOR UPDATE;

-- name: FirstFinanceBudgetMonth :one
-- The first month the member planned something by hand in ('9999-01-01'
-- when none).
SELECT COALESCE(MIN(b.month), DATE '9999-01-01')::date AS month
FROM finance_budgets b
JOIN finance_envelopes e ON e.id = b.envelope_id
WHERE e.user_id = $1 AND e.share_percent IS NULL AND e.share_amount IS NULL;

-- name: FreezeEnvelopeBudgets :exec
-- Before the share of an envelope changes: every month from the member's
-- first one to last_month that has no amount for it keeps, as an amount,
-- what the share it had (share_amount, else share_percent of the month's
-- incomes, else nothing) planned there. The past doesn't move afterwards.
INSERT INTO finance_budgets (envelope_id, month, planned)
SELECT @envelope_id::bigint, m.month::date,
       COALESCE(sqlc.narg(share_amount)::bigint,
                ((SELECT COALESCE(SUM(f.amount), 0)::bigint FROM finance_entries f
                  WHERE f.user_id = @user_id::bigint AND f.kind = 'income'
                    AND f.day >= m.month AND f.day < m.month + INTERVAL '1 month')
                 * sqlc.narg(share_percent)::bigint + 50) / 100,
                0)::bigint
FROM generate_series(
         LEAST((SELECT date_trunc('month', MIN(f0.day)::timestamp) FROM finance_entries f0
                WHERE f0.user_id = @user_id::bigint),
               (SELECT MIN(b0.month) FROM finance_budgets b0
                JOIN finance_envelopes e0 ON e0.id = b0.envelope_id
                WHERE e0.user_id = @user_id::bigint))::timestamp,
         @last_month::timestamp, INTERVAL '1 month') AS m(month)
ON CONFLICT DO NOTHING;

-- name: ClearEnvelopeBudgetsFrom :exec
-- A share given or changed decides from from_month on: what was typed or
-- copied there for the envelope goes.
DELETE FROM finance_budgets
WHERE envelope_id = @envelope_id::bigint AND month >= @from_month::date;

-- name: DeleteFinanceBudget :exec
-- « Revenir au montant automatique »: the amount typed for that month goes,
-- the share of the envelope decides again.
DELETE FROM finance_budgets WHERE envelope_id = $1 AND month = $2;

-- name: EnvelopeHasExpenses :one
SELECT EXISTS (SELECT 1 FROM finance_entries WHERE envelope_id = $1) AS used;

-- name: ArchiveFinanceEnvelope :execrows
UPDATE finance_envelopes
SET archived_at = now()
WHERE id = $1 AND user_id = $2 AND archived_at IS NULL;

-- name: DeleteFinanceEnvelope :execrows
DELETE FROM finance_envelopes WHERE id = $1 AND user_id = $2;

-- name: SetFinanceBudget :exec
INSERT INTO finance_budgets (envelope_id, month, planned)
VALUES ($1, $2, $3)
ON CONFLICT (envelope_id, month) DO UPDATE SET planned = EXCLUDED.planned;

-- name: CopyFinanceBudgets :exec
-- A month opened for the first time, with no budget yet, takes the planned
-- amounts of the last month before it that has some (archived envelopes left
-- out). Changing it afterwards changes that month only. Only the envelopes
-- planned by hand: one with a share is never copied, its share plans it.
INSERT INTO finance_budgets (envelope_id, month, planned)
SELECT b.envelope_id, @month::date, b.planned
FROM finance_budgets b
JOIN finance_envelopes e ON e.id = b.envelope_id
WHERE e.user_id = @user_id::bigint
  AND e.archived_at IS NULL
  AND e.share_percent IS NULL AND e.share_amount IS NULL
  AND NOT EXISTS (SELECT 1 FROM finance_budgets b3
                  JOIN finance_envelopes e3 ON e3.id = b3.envelope_id
                  WHERE e3.user_id = @user_id::bigint AND b3.month = @month::date
                    AND e3.share_percent IS NULL AND e3.share_amount IS NULL)
  AND b.month = (SELECT MAX(b2.month) FROM finance_budgets b2
                 JOIN finance_envelopes e2 ON e2.id = b2.envelope_id
                 WHERE e2.user_id = @user_id::bigint AND b2.month < @month::date
                   AND e2.share_percent IS NULL AND e2.share_amount IS NULL)
ON CONFLICT DO NOTHING;

-- name: MonthEnvelopesAsIs :many
-- MonthEnvelopes without opening the month, for the views of others (an
-- authority, the admins): a month with no budget by hand yet reads the one
-- it would copy (CopyFinanceBudgets), and nothing is written.
WITH has_budget AS (
    SELECT EXISTS (SELECT 1 FROM finance_budgets b0
                   JOIN finance_envelopes e0 ON e0.id = b0.envelope_id
                   WHERE e0.user_id = @user_id::bigint AND b0.month = @month_start::date
                     AND e0.share_percent IS NULL AND e0.share_amount IS NULL) AS yes
), source AS (
    SELECT MAX(b2.month) AS month FROM finance_budgets b2
    JOIN finance_envelopes e2 ON e2.id = b2.envelope_id
    WHERE e2.user_id = @user_id::bigint AND b2.month < @month_start::date
      AND e2.share_percent IS NULL AND e2.share_amount IS NULL
), income AS (
    SELECT COALESCE(SUM(f.amount), 0)::bigint AS total FROM finance_entries f
    WHERE f.user_id = @user_id::bigint AND f.kind = 'income'
      AND f.day >= @month_start::date AND f.day < @next_month::date
)
SELECT e.id, e.name, e.position, (e.archived_at IS NOT NULL)::boolean AS archived,
       e.category, e.share_percent, e.share_amount,
       (b.envelope_id IS NOT NULL
        AND (e.share_percent IS NOT NULL OR e.share_amount IS NOT NULL))::boolean AS adjusted,
       COALESCE(b.planned, e.share_amount,
                ((SELECT total FROM income) * e.share_percent + 50) / 100,
                copied.planned, 0)::bigint AS planned,
       COALESCE((SELECT SUM(f.amount) FROM finance_entries f
                 WHERE f.envelope_id = e.id
                   AND f.day >= @month_start::date AND f.day < @next_month::date), 0)::bigint AS spent
FROM finance_envelopes e
LEFT JOIN finance_budgets b ON b.envelope_id = e.id AND b.month = @month_start::date
LEFT JOIN finance_budgets copied ON copied.envelope_id = e.id
     AND copied.month = (SELECT month FROM source)
     AND NOT (SELECT yes FROM has_budget)
     AND e.archived_at IS NULL
     AND e.share_percent IS NULL AND e.share_amount IS NULL
WHERE e.user_id = @user_id::bigint
  AND (e.archived_at IS NULL
       OR EXISTS (SELECT 1 FROM finance_entries f
                  WHERE f.envelope_id = e.id
                    AND f.day >= @month_start::date AND f.day < @next_month::date))
ORDER BY e.position, e.id;

-- name: MonthEnvelopes :many
-- The envelopes of a month: those in use, and the archived ones that have
-- expenses in it; what was spent, and what is planned: the amount kept for
-- that month, else the fixed amount of the envelope, else its percent of the
-- month's incomes (rounded to the nearest), else nothing. [adjusted]: an
-- envelope with a share whose month has an amount of its own.
WITH income AS (
    SELECT COALESCE(SUM(f.amount), 0)::bigint AS total FROM finance_entries f
    WHERE f.user_id = @user_id::bigint AND f.kind = 'income'
      AND f.day >= @month_start::date AND f.day < @next_month::date
)
SELECT e.id, e.name, e.position, (e.archived_at IS NOT NULL)::boolean AS archived,
       e.category, e.share_percent, e.share_amount,
       (b.envelope_id IS NOT NULL
        AND (e.share_percent IS NOT NULL OR e.share_amount IS NOT NULL))::boolean AS adjusted,
       COALESCE(b.planned, e.share_amount,
                ((SELECT total FROM income) * e.share_percent + 50) / 100, 0)::bigint AS planned,
       COALESCE((SELECT SUM(f.amount) FROM finance_entries f
                 WHERE f.envelope_id = e.id
                   AND f.day >= @month_start::date AND f.day < @next_month::date), 0)::bigint AS spent
FROM finance_envelopes e
LEFT JOIN finance_budgets b ON b.envelope_id = e.id AND b.month = @month_start::date
WHERE e.user_id = @user_id::bigint
  AND (e.archived_at IS NULL
       OR EXISTS (SELECT 1 FROM finance_entries f
                  WHERE f.envelope_id = e.id
                    AND f.day >= @month_start::date AND f.day < @next_month::date))
ORDER BY e.position, e.id;

-- name: GetFinanceEntry :one
SELECT * FROM finance_entries WHERE id = $1 AND user_id = $2;

-- name: CreateFinanceEntry :one
INSERT INTO finance_entries (user_id, kind, amount, day, envelope_id, note, client_id)
VALUES ($1, $2, $3, $4, $5, $6, sqlc.narg(client_id))
RETURNING *;

-- name: FinanceEntryByClientID :one
-- The entry already made for this id of the phone (a creation sent again).
SELECT * FROM finance_entries WHERE user_id = @user_id::bigint AND client_id = @client_id::uuid;

-- name: UpdateFinanceEntry :one
UPDATE finance_entries
SET kind = $3, amount = $4, day = $5, envelope_id = $6, note = $7
WHERE id = $1 AND user_id = $2
RETURNING *;

-- name: DeleteFinanceEntry :execrows
DELETE FROM finance_entries WHERE id = $1 AND user_id = $2;

-- name: ListFinanceEntries :many
SELECT * FROM finance_entries
WHERE user_id = @user_id::bigint AND day >= @from_day::date AND day < @to_day::date
ORDER BY day DESC, id DESC;

-- name: FinanceTotals :one
-- The month's sums by kind, and what the tithe carried over and the savings
-- need: the incomes before the month, and up to its end.
SELECT
    COALESCE(SUM(amount) FILTER (WHERE kind = 'income' AND day >= @month_start::date), 0)::bigint AS income,
    COALESCE(SUM(amount) FILTER (WHERE kind = 'tithe' AND day >= @month_start::date), 0)::bigint AS tithe,
    COALESCE(SUM(amount) FILTER (WHERE kind = 'offering' AND day >= @month_start::date), 0)::bigint AS offering,
    COALESCE(SUM(amount) FILTER (WHERE kind = 'expense' AND day >= @month_start::date), 0)::bigint AS expense,
    COALESCE(SUM(amount) FILTER (WHERE kind = 'saving' AND day >= @month_start::date), 0)::bigint AS saving,
    COALESCE(SUM(amount) FILTER (WHERE kind = 'withdrawal' AND day >= @month_start::date), 0)::bigint AS withdrawal,
    COALESCE(SUM(amount) FILTER (WHERE kind = 'income' AND day < @month_start::date), 0)::bigint AS income_before,
    COALESCE(SUM(amount) FILTER (WHERE kind = 'income'), 0)::bigint AS income_to_end,
    COALESCE(SUM(amount) FILTER (WHERE kind = 'tithe'), 0)::bigint AS tithe_to_end,
    COALESCE(SUM(CASE kind WHEN 'saving' THEN amount WHEN 'withdrawal' THEN -amount END), 0)::bigint AS savings_to_end
FROM finance_entries
WHERE user_id = @user_id::bigint AND day < @next_month::date;

-- name: ListDebts :many
-- The open debts first, the smallest left first (« les unes après les
-- autres »), then the settled ones.
SELECT d.id, d.user_id, d.creditor, d.amount, d.started_on, d.due_on, d.note, d.created_at,
       COALESCE((SELECT SUM(p.amount) FROM debt_payments p WHERE p.debt_id = d.id), 0)::bigint AS paid
FROM debts d
WHERE d.user_id = $1
ORDER BY (COALESCE((SELECT SUM(p.amount) FROM debt_payments p WHERE p.debt_id = d.id), 0) >= d.amount),
         d.amount - COALESCE((SELECT SUM(p.amount) FROM debt_payments p WHERE p.debt_id = d.id), 0),
         d.id;

-- name: GetDebt :one
SELECT d.id, d.user_id, d.creditor, d.amount, d.started_on, d.due_on, d.note, d.created_at,
       COALESCE((SELECT SUM(p.amount) FROM debt_payments p WHERE p.debt_id = d.id), 0)::bigint AS paid
FROM debts d
WHERE d.id = $1 AND d.user_id = $2;

-- name: ListDebtPayments :many
SELECT p.*
FROM debt_payments p
JOIN debts d ON d.id = p.debt_id
WHERE d.user_id = $1
ORDER BY p.paid_on DESC, p.id DESC;

-- name: CreateDebt :one
INSERT INTO debts (user_id, creditor, amount, started_on, due_on, note, client_id)
VALUES ($1, $2, $3, $4, $5, $6, sqlc.narg(client_id))
RETURNING *;

-- name: DebtByClientID :one
-- The debt already made for this id of the phone (a creation sent again).
SELECT * FROM debts WHERE user_id = @user_id::bigint AND client_id = @client_id::uuid;

-- name: UpdateDebt :one
UPDATE debts
SET creditor = $3, amount = $4, started_on = $5, due_on = $6, note = $7
WHERE id = $1 AND user_id = $2
RETURNING *;

-- name: DeleteDebt :execrows
DELETE FROM debts WHERE id = $1 AND user_id = $2;

-- name: LockDebt :one
-- The debt held until the transaction ends (AddDebtPaymentTx).
SELECT id FROM debts
WHERE id = @debt_id::bigint AND user_id = @user_id::bigint
FOR UPDATE;

-- name: AddDebtPayment :one
-- A repayment, only when it doesn't exceed what is left (no row otherwise).
-- Run it after LockDebt, in the same transaction (AddDebtPaymentTx): alone,
-- its sum would miss a repayment committed while it waited.
INSERT INTO debt_payments (debt_id, amount, paid_on, client_id)
SELECT d.id, @amount::bigint, @paid_on::date, sqlc.narg(client_id)::uuid
FROM debts d
WHERE d.id = @debt_id::bigint AND d.user_id = @user_id::bigint
  AND d.amount - COALESCE((SELECT SUM(p.amount) FROM debt_payments p WHERE p.debt_id = d.id), 0) >= @amount::bigint
RETURNING *;

-- name: DebtPaymentByClientID :one
-- The repayment already made for this id of the phone (a creation sent again).
SELECT p.* FROM debt_payments p
JOIN debts d ON d.id = p.debt_id
WHERE p.debt_id = @debt_id::bigint AND d.user_id = @user_id::bigint AND p.client_id = @client_id::uuid;

-- name: DeleteDebtPayment :execrows
DELETE FROM debt_payments p
USING debts d
WHERE p.id = @payment_id::bigint AND p.debt_id = @debt_id::bigint
  AND d.id = p.debt_id AND d.user_id = @user_id::bigint;

-- name: DebtTotals :one
-- The debts at the end of a month: what is left, what was repaid in it, how
-- many are still open and how many settled.
SELECT
    COALESCE(SUM(GREATEST(d.amount - p.to_end, 0)), 0)::bigint AS debts_left,
    COALESCE(SUM(p.in_month), 0)::bigint AS repaid,
    COUNT(*) FILTER (WHERE p.to_end < d.amount) AS open,
    COUNT(*) FILTER (WHERE p.to_end >= d.amount) AS closed
FROM debts d
CROSS JOIN LATERAL (
    SELECT COALESCE(SUM(x.amount) FILTER (WHERE x.paid_on < @next_month::date), 0) AS to_end,
           COALESCE(SUM(x.amount) FILTER (WHERE x.paid_on >= @month_start::date
                                           AND x.paid_on < @next_month::date), 0) AS in_month
    FROM debt_payments x
    WHERE x.debt_id = d.id
) p
WHERE d.user_id = @user_id::bigint AND d.started_on < @next_month::date;

-- name: ListFinanceProfilesWithCountry :many
-- For the admins' counts: every member who signed, with the country of their
-- profile when it is an ISO code ('' otherwise). Never a name.
SELECT fp.*,
       (CASE WHEN p.country ~ '^[A-Za-z]{2}$' THEN upper(p.country) ELSE '' END)::text AS country
FROM finance_profiles fp
LEFT JOIN profiles p ON p.user_id = fp.user_id
ORDER BY fp.user_id;
