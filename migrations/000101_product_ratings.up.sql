-- The rating of every product, kept by a trigger on reviews. Lists that sort or filter
-- by rating read it instead of all reviews of the store.
--
-- Two transactions, so that the locks for the foreign keys (products, tenants) are gone
-- before reviews is locked. That lock lets nobody write a review while the existing ones
-- are added up, which takes well under a second for some hundred thousand reviews.
-- After a failure: `migrate force 100`, then `migrate up`; every statement can run again.
BEGIN;
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS product_ratings (
  product_id uuid PRIMARY KEY REFERENCES products(id) ON DELETE CASCADE,
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  reviews integer NOT NULL DEFAULT 0,
  stars bigint NOT NULL DEFAULT 0,
  average double precision GENERATED ALWAYS AS (stars::double precision / NULLIF(reviews, 0)) STORED
);
CREATE INDEX IF NOT EXISTS idx_product_ratings_average ON product_ratings (tenant_id, average DESC NULLS LAST);
COMMIT;

BEGIN;
SET LOCAL lock_timeout = '5s';
CREATE OR REPLACE FUNCTION count_product_rating() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP <> 'INSERT' THEN
    UPDATE product_ratings SET reviews = reviews - 1, stars = stars - OLD.rating WHERE product_id = OLD.product_id;
  END IF;
  IF TG_OP <> 'DELETE' THEN
    INSERT INTO product_ratings AS r (product_id, tenant_id, reviews, stars)
    VALUES (NEW.product_id, NEW.tenant_id, 1, NEW.rating)
    ON CONFLICT (product_id) DO UPDATE SET reviews = r.reviews + 1, stars = r.stars + EXCLUDED.stars;
  END IF;
  RETURN NULL;
END $$;
DROP TRIGGER IF EXISTS trg_count_product_rating ON reviews;
CREATE TRIGGER trg_count_product_rating AFTER INSERT OR DELETE OR UPDATE OF rating, product_id ON reviews
  FOR EACH ROW EXECUTE FUNCTION count_product_rating();
DELETE FROM product_ratings;
INSERT INTO product_ratings (product_id, tenant_id, reviews, stars)
SELECT r.product_id, p.tenant_id, count(*), sum(r.rating)
FROM reviews r JOIN products p ON p.id = r.product_id
GROUP BY r.product_id, p.tenant_id;
COMMIT;
