SET LOCAL lock_timeout = '5s';
ALTER TABLE user_privacy_preferences ADD COLUMN IF NOT EXISTS cart_reminders boolean NOT NULL DEFAULT false;
-- When the customer was reminded of this cart. A cart is announced once until it
-- changes again.
ALTER TABLE carts ADD COLUMN IF NOT EXISTS reminded_at timestamptz;

-- Messages a customer did not ask for at that moment. They share a weekly limit.
CREATE TABLE IF NOT EXISTS marketing_messages (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind text NOT NULL,
  reference uuid,
  sent_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_marketing_messages_user ON marketing_messages (user_id, tenant_id, sent_at);
CREATE UNIQUE INDEX IF NOT EXISTS uq_marketing_messages_reference ON marketing_messages (user_id, kind, reference) WHERE reference IS NOT NULL;
