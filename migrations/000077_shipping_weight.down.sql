SET LOCAL lock_timeout = '5s';
ALTER TABLE product_variants
  DROP CONSTRAINT IF EXISTS product_variants_weight_gram_check,
  DROP COLUMN IF EXISTS weight_gram;
ALTER TABLE products
  DROP CONSTRAINT IF EXISTS products_weight_gram_check,
  DROP COLUMN IF EXISTS weight_gram;
