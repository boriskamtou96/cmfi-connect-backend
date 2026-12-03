-- Enseignements: les séries. Une série est un ensemble ordonné de messages
-- (« Les rencontres dynamiques quotidiennes avec Dieu », parties 1 à 10),
-- donnés au fil des semaines, souvent par le même orateur. Elle se range
-- dans une catégorie (CFDS) et s'écoute dans l'ordre de ses parties.

CREATE TABLE teaching_series (
    id          BIGSERIAL PRIMARY KEY,
    title       TEXT NOT NULL CHECK (btrim(title) <> ''),
    -- "les-rencontres-dynamiques-quotidiennes-avec-dieu": the stable name
    -- in the addresses and the API
    slug        TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    -- where its messages go when none is given; null for none
    category_id BIGINT REFERENCES teaching_categories(id) ON DELETE SET NULL,
    -- who gives it; null when several or unknown
    speaker_id  BIGINT REFERENCES teaching_speakers(id) ON DELETE SET NULL,
    -- a square picture for its card; null for none
    cover_id    BIGINT REFERENCES media(id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX teaching_series_category_idx ON teaching_series (category_id);

ALTER TABLE teachings
    ADD COLUMN series_id BIGINT REFERENCES teaching_series(id) ON DELETE SET NULL,
    -- part 1, 2… of the series; two messages may share one (a part in two
    -- recordings), [position] orders them
    ADD COLUMN part_number SMALLINT CHECK (part_number IS NULL OR part_number > 0);

CREATE INDEX teachings_series_idx ON teachings (series_id, part_number, position) WHERE series_id IS NOT NULL;

-- The searchable text: the title of the series too.
CREATE OR REPLACE FUNCTION teaching_search_text(t teachings)
RETURNS text
LANGUAGE sql
STABLE
AS $$
    SELECT lower(public.unaccent(concat_ws(' ',
        t.title,
        t.speaker,
        t.description,
        t.category,
        (SELECT c.name FROM teaching_categories c WHERE c.id = t.category_id),
        (SELECT e.title FROM teaching_editions e WHERE e.id = t.edition_id),
        (SELECT e.theme FROM teaching_editions e WHERE e.id = t.edition_id),
        (SELECT e.year::text FROM teaching_editions e WHERE e.id = t.edition_id),
        (SELECT s.title FROM teaching_series s WHERE s.id = t.series_id),
        t.year::text,
        CASE WHEN t.day_number IS NOT NULL THEN 'jour ' || t.day_number ELSE '' END,
        CASE WHEN t.part_number IS NOT NULL THEN 'partie ' || t.part_number ELSE '' END
    )));
$$;

-- A message put in a series without a category takes the series' one.
CREATE OR REPLACE FUNCTION teachings_before_save()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.series_id IS NOT NULL AND NEW.category_id IS NULL THEN
        SELECT category_id INTO NEW.category_id FROM teaching_series WHERE id = NEW.series_id;
    END IF;
    -- the old text columns stay in step for the apps that still read them
    IF NEW.category_id IS NOT NULL THEN
        SELECT concat_ws(' · ', p.name, c.name) INTO NEW.category
        FROM teaching_categories c
        LEFT JOIN teaching_categories p ON p.id = c.parent_id
        WHERE c.id = NEW.category_id;
    END IF;
    IF NEW.speaker_id IS NOT NULL THEN
        SELECT name INTO NEW.speaker FROM teaching_speakers WHERE id = NEW.speaker_id;
    END IF;
    IF NEW.edition_id IS NOT NULL THEN
        SELECT year INTO NEW.year FROM teaching_editions WHERE id = NEW.edition_id;
    ELSIF NEW.year IS NULL AND NEW.recorded_on IS NOT NULL THEN
        NEW.year := EXTRACT(YEAR FROM NEW.recorded_on)::smallint;
    END IF;
    NEW.updated_at := now();
    NEW.search_text := teaching_search_text(NEW);
    RETURN NEW;
END;
$$;

-- A series renamed: its messages are found by the new title at once.
CREATE OR REPLACE FUNCTION refresh_teachings_for_series()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    UPDATE teachings SET series_id = series_id WHERE series_id = NEW.id;
    RETURN NEW;
END;
$$;

CREATE TRIGGER teaching_series_refresh
AFTER UPDATE OF title ON teaching_series
FOR EACH ROW EXECUTE FUNCTION refresh_teachings_for_series();

-- The list of teachings with what the API shows, the series now too. The
-- view gains columns, so it is rebuilt.
DROP VIEW teaching_details;

CREATE VIEW teaching_details AS
SELECT t.*,
       m.key AS audio_key,
       m.content_type AS audio_type,
       m.size_bytes AS audio_size,
       c.slug AS category_slug,
       c.name AS category_name,
       e.title AS edition_title,
       e.theme AS edition_theme,
       s.slug AS speaker_slug,
       r.title AS series_title,
       r.slug AS series_slug
FROM teachings t
JOIN media m ON m.id = t.audio_id
LEFT JOIN teaching_categories c ON c.id = t.category_id
LEFT JOIN teaching_editions e ON e.id = t.edition_id
LEFT JOIN teaching_speakers s ON s.id = t.speaker_id
LEFT JOIN teaching_series r ON r.id = t.series_id;
