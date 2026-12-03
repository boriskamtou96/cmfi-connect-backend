-- Enseignements: des sous-catégories, sur un seul niveau. L'UMPJ regroupe
-- plusieurs cours (Louange, Prière, Jeûne): une catégorie dont [parent_id]
-- est l'UMPJ. Filtrer sur l'UMPJ montre aussi ses sous-catégories (l'API).
-- Le texte [teachings.category], que lisent les apps déjà installées, devient
-- « UMPJ · Louange » pour une sous-catégorie; la recherche le lit aussi.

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

-- A category renamed or moved under another: its teachings, and those of its
-- sub-categories, take the new label (through their before-save trigger).
CREATE OR REPLACE FUNCTION refresh_teachings_for_category()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    UPDATE teachings
    SET category_id = category_id
    WHERE category_id = NEW.id
       OR category_id IN (SELECT id FROM teaching_categories WHERE parent_id = NEW.id);
    RETURN NEW;
END;
$$;

DROP TRIGGER teaching_categories_refresh ON teaching_categories;

CREATE TRIGGER teaching_categories_refresh
AFTER UPDATE OF name, parent_id ON teaching_categories
FOR EACH ROW EXECUTE FUNCTION refresh_teachings_for_category();

-- The courses of the UMPJ, where it exists (the teachings are sorted into
-- them by the admins, not here).
INSERT INTO teaching_categories (name, slug, parent_id, annual, position)
SELECT v.name, v.slug, u.id, u.annual, v.position
FROM teaching_categories u
CROSS JOIN (VALUES
    ('Louange', 'umpj-louange', 10),
    ('Prière', 'umpj-priere', 20),
    ('Jeûne', 'umpj-jeune', 30)
) AS v(name, slug, position)
WHERE u.slug = 'umpj'
ON CONFLICT DO NOTHING;
