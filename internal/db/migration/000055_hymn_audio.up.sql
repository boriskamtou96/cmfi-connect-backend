-- A hymn may be heard: its recording, a media of the storage, and how long it
-- lasts. Importing the words again (UpsertHymn) leaves them as they are.
ALTER TABLE hymns
    ADD COLUMN audio_id BIGINT REFERENCES media(id) ON DELETE SET NULL,
    ADD COLUMN audio_seconds INT NOT NULL DEFAULT 0 CHECK (audio_seconds >= 0);
