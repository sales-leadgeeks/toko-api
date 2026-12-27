SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS feature_flags (
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  key text NOT NULL,
  enabled boolean NOT NULL DEFAULT false,
  rollout_bps integer NOT NULL DEFAULT 10000 CHECK (rollout_bps BETWEEN 0 AND 10000),
  description text NOT NULL DEFAULT '',
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, key)
);
CREATE TABLE IF NOT EXISTS experiments (
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  key text NOT NULL,
  status text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'running', 'stopped')),
  description text NOT NULL DEFAULT '',
  variants jsonb NOT NULL, -- [{"key": "a", "weight": 50}, ...]
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, key)
);
-- Who saw which variant first. subject is a keyed hash of the account or the guest id.
CREATE TABLE IF NOT EXISTS experiment_exposures (
  tenant_id uuid NOT NULL,
  experiment_key text NOT NULL,
  subject text NOT NULL,
  variant text NOT NULL,
  exposed_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, experiment_key, subject),
  FOREIGN KEY (tenant_id, experiment_key) REFERENCES experiments(tenant_id, key) ON DELETE CASCADE
);
