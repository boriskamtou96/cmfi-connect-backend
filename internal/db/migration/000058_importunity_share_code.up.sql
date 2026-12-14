-- The link to join an importunity topic: a secret code, made when a
-- participant first shares it. Null: no link (never shared, or reset).
ALTER TABLE importunities
    ADD COLUMN share_code TEXT UNIQUE;
