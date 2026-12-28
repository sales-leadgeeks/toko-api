SET LOCAL lock_timeout = '5s';
-- Products are also found by the name of their brand and category: title (A), brand
-- and category (B), description (C). The function sets search_version to the version
-- of these rules. Rows of older versions keep their previous search text until the
-- worker has written them once, in small batches (catalog.RefreshSearchTerms).
ALTER TABLE products ADD COLUMN IF NOT EXISTS search_version smallint;

CREATE OR REPLACE FUNCTION products_search_vector_simple_refresh() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
  names text;
BEGIN
  SELECT concat_ws(' ', b.name, c.name, parent.name) INTO names
  FROM (SELECT NEW.brand_id AS brand_id, NEW.category_id AS category_id) n
  LEFT JOIN brands b ON b.id = n.brand_id
  LEFT JOIN categories c ON c.id = n.category_id
  LEFT JOIN categories parent ON parent.id = c.parent_id;
  NEW.search_vector_simple :=
    setweight(to_tsvector('simple', coalesce(NEW.title, '')), 'A') ||
    setweight(to_tsvector('simple', coalesce(names, '')), 'B') ||
    setweight(to_tsvector('simple', coalesce(NEW.description, '')), 'C');
  NEW.search_version := 2;
  RETURN NEW;
END;
$$;
DROP TRIGGER IF EXISTS trg_products_search_vector_simple ON products;
CREATE TRIGGER trg_products_search_vector_simple
  BEFORE INSERT OR UPDATE OF title, description, brand_id, category_id, search_version ON products
  FOR EACH ROW EXECUTE FUNCTION products_search_vector_simple_refresh();

-- A renamed brand or category: its products get the new name.
CREATE OR REPLACE FUNCTION products_search_refresh_names() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_TABLE_NAME = 'brands' THEN
    UPDATE products SET search_version = NULL WHERE brand_id = NEW.id;
  ELSE
    UPDATE products SET search_version = NULL
    WHERE category_id IN (SELECT id FROM categories WHERE id = NEW.id OR parent_id = NEW.id);
  END IF;
  RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS trg_brands_search_names ON brands;
CREATE TRIGGER trg_brands_search_names AFTER UPDATE OF name ON brands
  FOR EACH ROW WHEN (OLD.name IS DISTINCT FROM NEW.name) EXECUTE FUNCTION products_search_refresh_names();
DROP TRIGGER IF EXISTS trg_categories_search_names ON categories;
CREATE TRIGGER trg_categories_search_names AFTER UPDATE OF name, parent_id ON categories
  FOR EACH ROW WHEN (OLD.name IS DISTINCT FROM NEW.name OR OLD.parent_id IS DISTINCT FROM NEW.parent_id)
  EXECUTE FUNCTION products_search_refresh_names();
