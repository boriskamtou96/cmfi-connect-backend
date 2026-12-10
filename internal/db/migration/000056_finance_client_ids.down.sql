DROP INDEX IF EXISTS debt_payments_client;
DROP INDEX IF EXISTS debts_client;
DROP INDEX IF EXISTS finance_envelopes_client;
DROP INDEX IF EXISTS finance_entries_client;

ALTER TABLE debt_payments DROP COLUMN client_id;
ALTER TABLE debts DROP COLUMN client_id;
ALTER TABLE finance_envelopes DROP COLUMN client_id;
ALTER TABLE finance_entries DROP COLUMN client_id;
