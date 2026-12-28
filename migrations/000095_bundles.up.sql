-- One transaction per table: a foreign key locks the table it points to, and a checkout
-- holds locks on several of them.
-- A lower unit price from min_qty pieces of a product in one cart line.
BEGIN;
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS product_price_tiers (
  product_id uuid NOT NULL REFERENCES products(id) ON DELETE CASCADE,
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  min_qty integer NOT NULL CHECK (min_qty >= 2),
  unit_price bigint NOT NULL CHECK (unit_price > 0),
  PRIMARY KEY (product_id, min_qty)
);
COMMIT;
-- Several products sold together for one price.
BEGIN;
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS bundles (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  name text NOT NULL,
  price bigint NOT NULL CHECK (price > 0),
  active boolean NOT NULL DEFAULT true,
  starts_at timestamptz,
  ends_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CHECK (ends_at IS NULL OR starts_at IS NULL OR ends_at > starts_at)
);
COMMIT;
CREATE INDEX IF NOT EXISTS idx_bundles_tenant ON bundles (tenant_id, created_at DESC);
BEGIN;
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS bundle_items (
  bundle_id uuid NOT NULL REFERENCES bundles(id) ON DELETE CASCADE,
  variant_id uuid NOT NULL REFERENCES product_variants(id) ON DELETE CASCADE,
  qty integer NOT NULL CHECK (qty >= 1),
  position integer NOT NULL DEFAULT 0,
  PRIMARY KEY (bundle_id, variant_id)
);
COMMIT;
CREATE INDEX IF NOT EXISTS idx_bundle_items_variant ON bundle_items (variant_id);
-- Bundles the shopper chose. The discount is worked out from the lines each time.
BEGIN;
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS cart_bundles (
  cart_id uuid NOT NULL REFERENCES carts(id) ON DELETE CASCADE,
  bundle_id uuid NOT NULL REFERENCES bundles(id) ON DELETE CASCADE,
  qty integer NOT NULL CHECK (qty >= 1),
  -- What the shopper last saw it save. The checkout asks again when it saves less.
  shown_discount bigint NOT NULL DEFAULT 0,
  added_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (cart_id, bundle_id)
);
COMMIT;
-- What an order saved with bundles, as it was sold.
BEGIN;
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS order_bundles (
  order_id uuid NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
  bundle_id uuid NOT NULL,
  name text NOT NULL,
  qty integer NOT NULL CHECK (qty >= 1),
  discount bigint NOT NULL CHECK (discount >= 0),
  PRIMARY KEY (order_id, bundle_id)
);
COMMIT;
