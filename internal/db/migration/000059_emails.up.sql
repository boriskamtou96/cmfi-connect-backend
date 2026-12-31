-- The emails sent through Brevo: the automatic ones (welcome, Premium,
-- receipts…), kept in a queue the server empties every minute, and the
-- campaigns of the admins, sent only to the members who said yes.

-- Whether a member wants the news by email. No row: never asked, so no.
CREATE TABLE email_preferences (
    user_id    BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    news       BOOLEAN NOT NULL,
    -- where the answer was given: signup, settings, link (the button of an
    -- email), unsubscribed, complaint
    source     TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- The addresses that refused an email for good (it doesn't exist, marked as
-- spam): nothing goes there again. By address, so a member who corrects
-- theirs receives emails again.
CREATE TABLE email_blocks (
    address    TEXT PRIMARY KEY CHECK (address = lower(address)),
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    -- hard_bounce, invalid_email, spam
    reason     TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX email_blocks_user_id_idx ON email_blocks (user_id);

-- What is left to tell Brevo about an address: forget it (the account is
-- deleted), or let the campaigns reach it again or not. Gone once told.
CREATE TABLE email_contact_changes (
    address    TEXT PRIMARY KEY CHECK (address = lower(address)),
    change     TEXT NOT NULL CHECK (change IN ('delete', 'allow', 'block')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- An automatic email, to send or sent. The address and the text are not
-- kept: they are read and written when it leaves.
CREATE TABLE emails (
    id           BIGSERIAL PRIMARY KEY,
    user_id      BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    -- welcome, premium, receipt, premium_ending, password
    kind         TEXT NOT NULL,
    -- what the text needs (a plan, an amount, a date…)
    data         JSONB NOT NULL DEFAULT '{}',
    -- never the same email twice: "welcome:12", "premium:<payment>"
    dedupe_key   TEXT NOT NULL UNIQUE,
    -- given to Brevo with each try, which sends it once
    send_key     UUID NOT NULL DEFAULT gen_random_uuid(),
    -- the most urgent first (1: security, 5: welcome)
    priority     SMALLINT NOT NULL DEFAULT 5,
    -- pending, sent, delivered, bounced; skipped (no address, blocked);
    -- failed (refused, or no answer until the end)
    status       TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'sent', 'delivered', 'bounced', 'skipped', 'failed')),
    attempts     SMALLINT NOT NULL DEFAULT 0,
    first_try_at TIMESTAMPTZ,
    send_after   TIMESTAMPTZ NOT NULL DEFAULT now(),
    sent_at      TIMESTAMPTZ,
    -- the id Brevo gave, that its webhook names
    message_id   TEXT NOT NULL DEFAULT '',
    error        TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX emails_pending_idx ON emails (priority, id) WHERE status = 'pending';
CREATE INDEX emails_sent_at_idx ON emails (sent_at) WHERE sent_at IS NOT NULL;
CREATE INDEX emails_message_id_idx ON emails (message_id) WHERE message_id <> '';
CREATE INDEX emails_user_id_idx ON emails (user_id);

-- A campaign written by an admin. [audience] keeps the filters chosen ({} =
-- every member who said yes); the recipients are fixed when it is sent.
CREATE TABLE email_campaigns (
    id               BIGSERIAL PRIMARY KEY,
    subject          TEXT NOT NULL,
    -- the line shown after the subject in the inbox
    preview          TEXT NOT NULL DEFAULT '',
    title            TEXT NOT NULL,
    body             TEXT NOT NULL,
    button_label     TEXT NOT NULL DEFAULT '',
    button_url       TEXT NOT NULL DEFAULT '',
    image_id         BIGINT REFERENCES media(id) ON DELETE SET NULL,
    -- the language of the text: its direction, and the words around it
    language         TEXT NOT NULL DEFAULT 'fr',
    audience         JSONB NOT NULL DEFAULT '{}',
    status           TEXT NOT NULL DEFAULT 'draft'
        CHECK (status IN ('draft', 'sending', 'sent', 'cancelled')),
    author_id        BIGINT REFERENCES users(id) ON DELETE SET NULL,
    recipients_count INT NOT NULL DEFAULT 0,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at       TIMESTAMPTZ,
    finished_at      TIMESTAMPTZ
);

-- The free plan takes 300 emails a day: a campaign leaves in batches, each
-- one a list and a campaign in Brevo.
CREATE TABLE email_campaign_batches (
    id                BIGSERIAL PRIMARY KEY,
    campaign_id       BIGINT NOT NULL REFERENCES email_campaigns(id) ON DELETE CASCADE,
    recipients        INT NOT NULL DEFAULT 0,
    -- 0 until Brevo made them; the list is deleted a week later
    brevo_list_id     BIGINT NOT NULL DEFAULT 0,
    brevo_campaign_id BIGINT NOT NULL DEFAULT 0,
    -- preparing (its contacts go to Brevo), sent, failed
    status            TEXT NOT NULL DEFAULT 'preparing'
        CHECK (status IN ('preparing', 'sent', 'failed')),
    error             TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    sent_at           TIMESTAMPTZ,
    -- Brevo's figures, read again for a week
    delivered         INT NOT NULL DEFAULT 0,
    opened            INT NOT NULL DEFAULT 0,
    clicked           INT NOT NULL DEFAULT 0,
    unsubscribed      INT NOT NULL DEFAULT 0,
    bounced           INT NOT NULL DEFAULT 0,
    complaints        INT NOT NULL DEFAULT 0,
    stats_at          TIMESTAMPTZ
);

CREATE INDEX email_campaign_batches_campaign_id_idx ON email_campaign_batches (campaign_id);

CREATE TABLE email_campaign_recipients (
    campaign_id BIGINT NOT NULL REFERENCES email_campaigns(id) ON DELETE CASCADE,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    batch_id    BIGINT REFERENCES email_campaign_batches(id) ON DELETE SET NULL,
    -- pending, added (in the list of its batch), skipped (left meanwhile, no
    -- address any more, refused by Brevo)
    status      TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'added', 'skipped')),
    PRIMARY KEY (campaign_id, user_id)
);

CREATE INDEX email_campaign_recipients_user_id_idx ON email_campaign_recipients (user_id);
CREATE INDEX email_campaign_recipients_batch_id_idx ON email_campaign_recipients (batch_id);
