-- The accounts that subscribed in the same browser (CreatePushSubscription).
-- After a failure drop the invalid index first:
--   DROP INDEX CONCURRENTLY IF EXISTS idx_push_subscriptions_endpoint; migrate force 107; migrate up
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_push_subscriptions_endpoint ON push_subscriptions (endpoint);
