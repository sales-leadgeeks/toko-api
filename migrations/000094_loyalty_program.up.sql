SET LOCAL lock_timeout = '5s';
-- How a store gives points. config: {"earning": {...}, "tiers": [...], "referral": {...}}
CREATE TABLE IF NOT EXISTS loyalty_programs (
  tenant_id uuid PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
  enabled boolean NOT NULL DEFAULT false,
  config jsonb NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now()
);
-- The points of an order, once per order. reversed grows with refunds and never
-- passes earned.
CREATE TABLE IF NOT EXISTS loyalty_order_points (
  order_id uuid PRIMARY KEY REFERENCES orders(id) ON DELETE CASCADE,
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  user_id uuid REFERENCES users(id) ON DELETE SET NULL,
  earned integer NOT NULL CHECK (earned >= 0),
  reversed integer NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CHECK (reversed BETWEEN 0 AND earned)
);
CREATE INDEX IF NOT EXISTS idx_loyalty_order_points_user ON loyalty_order_points (user_id);
CREATE TABLE IF NOT EXISTS referral_codes (
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  code text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, user_id),
  UNIQUE (tenant_id, code)
);
-- A new customer has at most one referrer per store.
CREATE TABLE IF NOT EXISTS referrals (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  referrer_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  -- NULL after the new customer deleted the account; the referrer's limit still counts it.
  referee_id uuid REFERENCES users(id) ON DELETE SET NULL,
  status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'rewarded', 'rejected')),
  reason text,
  order_id uuid REFERENCES orders(id) ON DELETE SET NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  settled_at timestamptz,
  UNIQUE (tenant_id, referee_id),
  CHECK (referrer_id <> referee_id)
);
CREATE INDEX IF NOT EXISTS idx_referrals_referrer ON referrals (tenant_id, referrer_id, status);
