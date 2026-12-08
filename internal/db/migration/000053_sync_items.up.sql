-- The member's own data kept by the app (Bible marks and notes, reading
-- plan, meditations, favourite hymns, fasts, teachings heard…), so they
-- follow the account from one phone to another. The server never reads them:
-- each item is the phone's JSON, encrypted here (AES-256-GCM with
-- SYNC_ENCRYPTION_KEY, never in the database nor its backups).
CREATE SEQUENCE sync_seq;

CREATE TABLE sync_items (
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    -- "bible_marks", "meditations"…
    collection TEXT NOT NULL,
    -- the item in its collection ("JHN.3.16")
    key TEXT NOT NULL,
    -- encrypted; null: deleted (kept, so that the other phones delete it too)
    data BYTEA,
    -- when a phone changed it (never later than the server's clock): the
    -- latest change wins
    updated_at TIMESTAMPTZ NOT NULL,
    -- the order of the changes: each phone reads on from the last it saw
    seq BIGINT NOT NULL DEFAULT nextval('sync_seq'),
    PRIMARY KEY (user_id, collection, key)
);

CREATE INDEX sync_items_user_seq ON sync_items (user_id, seq);
