SET LOCAL lock_timeout = '5s';
-- What guests looked at. visitor is a keyed hash, and rows are deleted after 30 days.
CREATE TABLE IF NOT EXISTS guest_product_views (
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  visitor text NOT NULL,
  product_id uuid NOT NULL REFERENCES products(id) ON DELETE CASCADE,
  viewed_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, visitor, product_id)
);
CREATE INDEX IF NOT EXISTS idx_guest_product_views_age ON guest_product_views (viewed_at);
CREATE INDEX IF NOT EXISTS idx_guest_product_views_product ON guest_product_views (product_id);

-- How many visitors looked at both products (a < b). Written by a worker job, like
-- order_product_pairs for products bought together.
CREATE TABLE IF NOT EXISTS product_view_pairs (
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  product_id_a uuid NOT NULL REFERENCES products(id) ON DELETE CASCADE,
  product_id_b uuid NOT NULL REFERENCES products(id) ON DELETE CASCADE,
  pair_count integer NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, product_id_a, product_id_b),
  CHECK (product_id_a < product_id_b)
);
CREATE INDEX IF NOT EXISTS idx_product_view_pairs_b ON product_view_pairs (tenant_id, product_id_b);
