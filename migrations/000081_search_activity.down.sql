SET LOCAL lock_timeout = '5s';
DROP TRIGGER IF EXISTS trg_products_first_published_at ON products;
DROP FUNCTION IF EXISTS products_first_published_at();
ALTER TABLE products DROP COLUMN IF EXISTS first_published_at;
DROP TABLE IF EXISTS search_query_visitors;
DROP TABLE IF EXISTS search_history;
DROP TABLE IF EXISTS saved_searches;
