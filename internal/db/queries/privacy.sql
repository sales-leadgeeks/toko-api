-- Data of one account. An account can shop in several stores, so these queries
-- are scoped by the user and not by a tenant.

-- name: GetPrivacyPreferences :one
SELECT * FROM user_privacy_preferences WHERE user_id = $1;

-- name: SavePrivacyPreferences :exec
WITH saved AS (
  INSERT INTO user_privacy_preferences AS p
    (user_id, marketing_emails, order_updates, security_alerts, profile_visibility, data_processing, analytics_tracking, cart_reminders, updated_at)
  VALUES (sqlc.arg(user_id), sqlc.arg(marketing_emails), sqlc.arg(order_updates), sqlc.arg(security_alerts),
          sqlc.arg(profile_visibility), sqlc.arg(data_processing), sqlc.arg(analytics_tracking), sqlc.arg(cart_reminders), now())
  ON CONFLICT (user_id) DO UPDATE
  SET marketing_emails = EXCLUDED.marketing_emails, order_updates = EXCLUDED.order_updates,
      security_alerts = EXCLUDED.security_alerts, profile_visibility = EXCLUDED.profile_visibility,
      data_processing = EXCLUDED.data_processing, analytics_tracking = EXCLUDED.analytics_tracking,
      cart_reminders = EXCLUDED.cart_reminders, updated_at = now()
  RETURNING p.*
)
INSERT INTO privacy_preference_changes (user_id, preferences)
SELECT saved.user_id, jsonb_build_object(
  'marketingEmails', saved.marketing_emails, 'orderUpdates', saved.order_updates, 'securityAlerts', saved.security_alerts,
  'profileVisibility', saved.profile_visibility, 'dataProcessing', saved.data_processing, 'analyticsTracking', saved.analytics_tracking,
  'cartReminders', saved.cart_reminders)
FROM saved;

-- name: LockUserForDeletion :one
SELECT name, email, locale, email_verified_at FROM users WHERE id = $1 FOR UPDATE;

-- name: LockStaffOfOwnedStores :exec
-- The lock of LockTenantStaff for every store the user owns, always in the same
-- order, so that no other owner leaves at the same moment.
SELECT pg_advisory_xact_lock(hashtextextended('tenant_staff:' || owned.tenant_id::text, 0))
FROM (
  SELECT m.tenant_id FROM tenant_memberships m
  WHERE m.user_id = $1 AND m.role = 'OWNER' AND m.status = 'ACTIVE'
  ORDER BY m.tenant_id
) owned;

-- name: CountDeletionBlockers :one
SELECT
  (SELECT count(*) FROM orders o
   WHERE o.user_id = sqlc.arg(user_id)::uuid
     AND (o.status IN ('PENDING_PAYMENT', 'PAID', 'PACKED', 'SHIPPED', 'OUT_FOR_DELIVERY')
          -- The money still has to go back, and staff need to reach the customer.
          OR o.status IN ('CANCELLED', 'EXPIRED')
             AND EXISTS (SELECT 1 FROM payments p WHERE p.order_id = o.id AND p.status IN ('PAID', 'PARTIALLY_REFUNDED'))
          -- Paid twice.
          OR EXISTS (SELECT 1 FROM payments p JOIN payment_events e ON e.payment_id = p.id AND e.payload->>'event' = 'webhook.duplicate_capture'
                     WHERE p.order_id = o.id AND p.status IN ('PAID', 'PARTIALLY_REFUNDED')))) AS orders,
  (SELECT count(*) FROM returns r
   WHERE r.user_id = sqlc.arg(user_id)::uuid
     AND (r.status IN ('REQUESTED', 'APPROVED', 'RECEIVED')
          OR EXISTS (SELECT 1 FROM refunds f WHERE f.return_id = r.id AND f.settled_at IS NULL AND f.status = 'PENDING'))) AS returns,
  (SELECT count(*) FROM tenant_memberships m
   JOIN tenants t ON t.id = m.tenant_id AND t.status = 'active'
   WHERE m.user_id = sqlc.arg(user_id)::uuid AND m.role = 'OWNER' AND m.status = 'ACTIVE'
     AND NOT EXISTS (SELECT 1 FROM tenant_memberships other
                     WHERE other.tenant_id = m.tenant_id AND other.user_id <> m.user_id
                       AND other.role = 'OWNER' AND other.status = 'ACTIVE')) AS stores;

-- name: ForgetUserInEvents :exec
-- Events carry the address the mail went to. Those of older releases have no userId,
-- but belong to an order or an alert.
WITH subjects AS MATERIALIZED (
  SELECT o.id FROM orders o WHERE o.user_id = sqlc.arg(user_id)
  UNION ALL
  SELECT s.id FROM shipments s JOIN orders o ON o.id = s.order_id WHERE o.user_id = sqlc.arg(user_id)
  UNION ALL
  SELECT a.id FROM product_alert_subscriptions a WHERE a.user_id = sqlc.arg(user_id)
)
UPDATE domain_events e
SET payload = e.payload - 'email'
WHERE e.id IN (
    SELECT x.id FROM domain_events x WHERE x.payload ? 'email' AND x.payload->>'userId' = sqlc.arg(user_id)::uuid::text
    UNION ALL
    SELECT x.id FROM subjects JOIN domain_events x ON x.aggregate_id = subjects.id WHERE x.payload ? 'email');

-- name: ForgetUserInOrders :exec
UPDATE orders
SET user_id = NULL, shipping_address = NULL, notes = NULL, idempotency_key = NULL, updated_at = now()
WHERE user_id = $1;

-- name: ForgetUserInReturns :exec
UPDATE returns SET user_id = NULL, notes = NULL, updated_at = now() WHERE user_id = $1;

-- name: ForgetUserInPaymentProofs :exec
UPDATE payment_proofs SET user_id = NULL WHERE user_id = $1;

-- name: ForgetUserInPayments :exec
-- What providers sent about the person who paid. The rest of their answers stays as
-- evidence of the payment.
WITH mine AS (
  SELECT p.id FROM payments p JOIN orders o ON o.id = p.order_id WHERE o.user_id = $1
), events AS (
  UPDATE payment_events e SET payload = e.payload - ARRAY['customer', 'customer_details', 'customer_email', 'payer_email', 'email']
  FROM mine WHERE e.payment_id = mine.id AND jsonb_typeof(e.payload) = 'object'
)
UPDATE payments p SET provider_payload = p.provider_payload - ARRAY['customer', 'customer_details', 'customer_email', 'payer_email', 'email']
FROM mine WHERE p.id = mine.id AND jsonb_typeof(p.provider_payload) = 'object';

-- name: ForgetUserInVoucherUsages :exec
UPDATE voucher_usages SET user_id = NULL WHERE user_id = $1;

-- name: ForgetAuthorOfSupportMessages :exec
-- Answers in the tickets of other people. The user's own tickets are deleted.
UPDATE support_messages m
SET author_id = NULL
FROM support_tickets t
WHERE t.id = m.ticket_id AND m.author_id = $1 AND t.user_id <> $1;

-- name: ForgetAuthorOfAnswers :exec
UPDATE product_questions SET answered_by = NULL WHERE answered_by = $1;

-- name: DeleteUserCarts :exec
DELETE FROM carts WHERE user_id = $1;

-- name: DeleteUserProductViews :exec
DELETE FROM user_product_views WHERE user_id = $1;

-- name: DeleteUserRecommendations :exec
DELETE FROM user_recommendation_cache WHERE user_id = $1;

-- name: DeleteNewsletterSubscriptions :exec
DELETE FROM newsletter_subscribers WHERE email = $1;

-- name: DeleteUser :exec
DELETE FROM users WHERE id = $1;

-- name: DeleteOldAuditLogs :execrows
DELETE FROM audit_logs
WHERE id IN (SELECT old.id FROM audit_logs old WHERE old.created_at < sqlc.arg(before) ORDER BY old.created_at LIMIT sqlc.arg(batch));

-- name: DeleteOldFailedTasks :execrows
DELETE FROM queue_dlq WHERE created_at < sqlc.arg(before);
