SET LOCAL lock_timeout = '5s';
DROP TRIGGER IF EXISTS trg_categories_search_names ON categories;
DROP TRIGGER IF EXISTS trg_brands_search_names ON brands;
DROP FUNCTION IF EXISTS products_search_refresh_names();
CREATE OR REPLACE FUNCTION products_search_vector_simple_refresh() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  NEW.search_vector_simple :=
    setweight(to_tsvector('simple', coalesce(NEW.title, '')), 'A') ||
    setweight(to_tsvector('simple', coalesce(NEW.description, '')), 'B');
  RETURN NEW;
END;
$$;
DROP TRIGGER IF EXISTS trg_products_search_vector_simple ON products;
CREATE TRIGGER trg_products_search_vector_simple
  BEFORE INSERT OR UPDATE OF title, description ON products
  FOR EACH ROW EXECUTE FUNCTION products_search_vector_simple_refresh();
ALTER TABLE products DROP COLUMN IF EXISTS search_version;
