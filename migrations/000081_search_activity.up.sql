SET LOCAL lock_timeout = '5s';
-- Saved searches of a customer. filters is what the storefront sent. The alert
-- job looks at products published after alert_checked_at and notifies at most
-- once a day (alert_notified_at).
CREATE TABLE IF NOT EXISTS saved_searches (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name text NOT NULL,
  filters jsonb NOT NULL,
  alert_enabled boolean NOT NULL DEFAULT false,
  alert_checked_at timestamptz NOT NULL DEFAULT now(),
  alert_notified_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  last_used_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_saved_searches_user ON saved_searches (user_id, tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_saved_searches_alerts ON saved_searches (alert_checked_at) WHERE alert_enabled;

-- A signed-in customer's own recent queries.
CREATE TABLE IF NOT EXISTS search_history (
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  query text NOT NULL,
  searched_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, tenant_id, query)
);

-- Popular queries: one row per query and visitor, so that a query counts as
-- popular by how many visitors made it. visitor is a keyed hash. Rows are deleted
-- after 30 days. COLLATE "C" lets the primary key answer prefix lookups.
CREATE TABLE IF NOT EXISTS search_query_visitors (
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  query text COLLATE "C" NOT NULL,
  visitor text NOT NULL,
  searches integer NOT NULL DEFAULT 1,
  searched_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, query, visitor)
);
CREATE INDEX IF NOT EXISTS idx_search_query_visitors_age ON search_query_visitors (searched_at);

-- When a product became visible for the first time; NULL for products from before
-- this migration, which count from created_at. The trigger serves every writer,
-- the previous binary included.
ALTER TABLE products ADD COLUMN IF NOT EXISTS first_published_at timestamptz;
CREATE OR REPLACE FUNCTION products_first_published_at() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.first_published_at IS NULL AND NEW.status = 'published' THEN
    IF TG_OP = 'UPDATE' AND OLD.status = 'published' THEN
      NEW.first_published_at := NEW.created_at;
    ELSE
      NEW.first_published_at := now();
    END IF;
  END IF;
  RETURN NEW;
END;
$$;
DROP TRIGGER IF EXISTS trg_products_first_published_at ON products;
CREATE TRIGGER trg_products_first_published_at
  BEFORE INSERT OR UPDATE OF status ON products
  FOR EACH ROW EXECUTE FUNCTION products_first_published_at();
