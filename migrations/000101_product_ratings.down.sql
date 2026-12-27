SET LOCAL lock_timeout = '5s';
DROP TRIGGER IF EXISTS trg_count_product_rating ON reviews;
DROP FUNCTION IF EXISTS count_product_rating();
DROP TABLE IF EXISTS product_ratings;
