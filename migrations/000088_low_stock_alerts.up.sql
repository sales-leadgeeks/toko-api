SET LOCAL lock_timeout = '5s';
-- Variants whose low stock the staff already know about. A row goes when the
-- variant is restocked above its threshold, so the next fall is reported again.
CREATE TABLE IF NOT EXISTS low_stock_alerts (
  variant_id uuid PRIMARY KEY REFERENCES product_variants(id) ON DELETE CASCADE,
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  stock integer NOT NULL,
  alerted_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_low_stock_alerts_tenant ON low_stock_alerts (tenant_id);
