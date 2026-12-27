-- Deleting an account finds the events that hold its mail address (ForgetUserInEvents).
-- After a failure drop the invalid index first:
--   DROP INDEX CONCURRENTLY IF EXISTS idx_domain_events_customer; migrate force 102; migrate up
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_domain_events_customer ON domain_events ((payload->>'userId')) WHERE payload ? 'email';
