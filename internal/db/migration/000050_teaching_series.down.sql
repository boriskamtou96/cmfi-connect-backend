DROP VIEW teaching_details;

DROP TRIGGER teaching_series_refresh ON teaching_series;
DROP FUNCTION refresh_teachings_for_series();

CREATE OR REPLACE FUNCTION teachings_before_save()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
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

-- teaching_search_text reads the series columns: back to its 000035 form
-- before they go.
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
        t.year::text,
        CASE WHEN t.day_number IS NOT NULL THEN 'jour ' || t.day_number ELSE '' END
    )));
$$;

ALTER TABLE teachings DROP COLUMN part_number, DROP COLUMN series_id;
DROP TABLE teaching_series;

-- the view without the series (t.* is read when it is made)
CREATE VIEW teaching_details AS
SELECT t.*,
       m.key AS audio_key,
       m.content_type AS audio_type,
       m.size_bytes AS audio_size,
       c.slug AS category_slug,
       c.name AS category_name,
       e.title AS edition_title,
       e.theme AS edition_theme,
       s.slug AS speaker_slug
FROM teachings t
JOIN media m ON m.id = t.audio_id
LEFT JOIN teaching_categories c ON c.id = t.category_id
LEFT JOIN teaching_editions e ON e.id = t.edition_id
LEFT JOIN teaching_speakers s ON s.id = t.speaker_id;

UPDATE teachings SET search_text = teaching_search_text(teachings);
