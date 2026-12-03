-- The sub-categories go: their teachings go back to their parent, and the
-- label of a category is its name again.

UPDATE teachings t
SET category_id = c.parent_id
FROM teaching_categories c
WHERE t.category_id = c.id AND c.parent_id IS NOT NULL;

DELETE FROM teaching_categories WHERE slug IN ('umpj-louange', 'umpj-priere', 'umpj-jeune');

DROP TRIGGER teaching_categories_refresh ON teaching_categories;

CREATE OR REPLACE FUNCTION refresh_teachings_for_category()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    UPDATE teachings
    SET category = NEW.name,
        search_text = teaching_search_text(teachings)
    WHERE category_id = NEW.id;
    RETURN NEW;
END;
$$;

CREATE TRIGGER teaching_categories_refresh
AFTER UPDATE OF name ON teaching_categories
FOR EACH ROW EXECUTE FUNCTION refresh_teachings_for_category();

CREATE OR REPLACE FUNCTION teachings_before_save()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    -- the old text columns stay in step for the apps that still read them
    IF NEW.category_id IS NOT NULL THEN
        SELECT name INTO NEW.category FROM teaching_categories WHERE id = NEW.category_id;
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

UPDATE teachings SET category_id = category_id WHERE category_id IS NOT NULL;
