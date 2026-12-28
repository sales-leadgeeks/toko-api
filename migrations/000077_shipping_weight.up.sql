-- Shipping weight in grams. A variant without a weight uses the product's, a
-- product without one uses SHIPPING_DEFAULT_WEIGHT_GRAM. Nullable columns without a
-- default are metadata-only, and the previous binary never names them. The checks
-- are NOT VALID; every row that exists is NULL, so VALIDATE can run at any time.
-- One transaction per table: the shop locks these two in either order.
BEGIN;
SET LOCAL lock_timeout = '5s';
ALTER TABLE products
  ADD COLUMN IF NOT EXISTS weight_gram integer,
  DROP CONSTRAINT IF EXISTS products_weight_gram_check,
  ADD CONSTRAINT products_weight_gram_check CHECK (weight_gram BETWEEN 1 AND 100000) NOT VALID;
COMMIT;
BEGIN;
SET LOCAL lock_timeout = '5s';
ALTER TABLE product_variants
  ADD COLUMN IF NOT EXISTS weight_gram integer,
  DROP CONSTRAINT IF EXISTS product_variants_weight_gram_check,
  ADD CONSTRAINT product_variants_weight_gram_check CHECK (weight_gram BETWEEN 1 AND 100000) NOT VALID;
COMMIT;
