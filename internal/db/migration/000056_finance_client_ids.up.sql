-- Mes finances works offline: the app keeps what is noted in a queue and
-- sends it when the network is back. A creation the server made but whose
-- answer was lost is sent again; the id the phone chose for it (client_id)
-- lets the server give back the row already made instead of a second one.
-- Optional: older apps send none.
ALTER TABLE finance_entries ADD COLUMN client_id UUID;
ALTER TABLE finance_envelopes ADD COLUMN client_id UUID;
ALTER TABLE debts ADD COLUMN client_id UUID;
ALTER TABLE debt_payments ADD COLUMN client_id UUID;

CREATE UNIQUE INDEX finance_entries_client ON finance_entries (user_id, client_id) WHERE client_id IS NOT NULL;
CREATE UNIQUE INDEX finance_envelopes_client ON finance_envelopes (user_id, client_id) WHERE client_id IS NOT NULL;
CREATE UNIQUE INDEX debts_client ON debts (user_id, client_id) WHERE client_id IS NOT NULL;
CREATE UNIQUE INDEX debt_payments_client ON debt_payments (debt_id, client_id) WHERE client_id IS NOT NULL;
