-- Who to credit for a hymn's recording, when its licence asks for it
-- (CC BY, CC BY-SA): shown as it is under the hymn, with a link.
ALTER TABLE hymns
    ADD COLUMN audio_credit TEXT NOT NULL DEFAULT '',
    ADD COLUMN audio_credit_url TEXT NOT NULL DEFAULT '';
