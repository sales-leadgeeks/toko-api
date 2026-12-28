-- Messages customers did not ask for at that moment: cart reminders and product
-- alerts by mail. They share a limit per customer, store and week.

-- name: RecordMarketingMessage :execrows
-- No row when the customer had max_per_week messages in the last seven days. Two
-- messages at the very same moment can exceed the limit by one.
INSERT INTO marketing_messages (tenant_id, user_id, kind)
SELECT sqlc.arg(tenant_id), sqlc.arg(user_id), sqlc.arg(kind)
WHERE (SELECT count(*) FROM marketing_messages m
       WHERE m.user_id = sqlc.arg(user_id) AND m.tenant_id = sqlc.arg(tenant_id) AND m.sent_at > now() - interval '7 days')
      < sqlc.arg(max_per_week)::int;

-- name: ListCartsToRemind :many
-- The newest cart of customers who want reminders, left alone since left_before,
-- with something in it that can still be bought. A cart that expires within a day is
-- left out: it may be gone when the customer comes. An order placed since then means
-- the customer came back.
SELECT c.id, c.tenant_id, c.user_id, (CASE WHEN u.email_verified_at IS NOT NULL THEN u.email::text ELSE '' END)::text AS verified_email
FROM carts c
JOIN users u ON u.id = c.user_id
JOIN tenants t ON t.id = c.tenant_id AND t.status = 'active'
WHERE c.user_id IS NOT NULL AND c.reminded_at IS NULL
  -- As a join, PostgreSQL compares all carts with all customers who said yes.
  AND (SELECT p.cart_reminders FROM user_privacy_preferences p WHERE p.user_id = c.user_id)
  AND c.updated_at < sqlc.arg(left_before)::timestamptz
  AND c.updated_at > sqlc.arg(left_before)::timestamptz - interval '7 days'
  AND (c.expires_at IS NULL OR c.expires_at > now() + interval '1 day')
  AND NOT EXISTS (SELECT 1 FROM carts newer WHERE newer.user_id = c.user_id AND newer.tenant_id = c.tenant_id AND (newer.updated_at, newer.id) > (c.updated_at, c.id))
  AND NOT EXISTS (SELECT 1 FROM orders o WHERE o.user_id = c.user_id AND o.tenant_id = c.tenant_id AND o.created_at > c.updated_at)
  AND EXISTS (
    SELECT 1 FROM cart_items i
    JOIN products pr ON pr.id = i.product_id AND pr.tenant_id = c.tenant_id AND pr.status = 'published'
    LEFT JOIN product_variants v ON v.id = i.variant_id
    WHERE i.cart_id = c.id AND CASE WHEN i.variant_id IS NULL THEN pr.in_stock ELSE v.stock > 0 END)
  AND (SELECT count(*) FROM marketing_messages m
       WHERE m.user_id = c.user_id AND m.tenant_id = c.tenant_id AND m.sent_at > now() - interval '7 days') < sqlc.arg(max_per_week)::int
ORDER BY c.updated_at
LIMIT sqlc.arg(max_rows)
FOR UPDATE OF c SKIP LOCKED;

-- name: MarkCartReminded :exec
UPDATE carts SET reminded_at = now() WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id);

-- name: GetCartForReminder :many
-- What is in the cart when the mail is sent. No row when it is empty or the customer
-- does not want reminders any more.
SELECT u.name AS customer_name, u.locale AS customer_locale, i.title, i.qty, i.subtotal
FROM carts c
JOIN users u ON u.id = c.user_id
JOIN user_privacy_preferences p ON p.user_id = c.user_id AND p.cart_reminders
JOIN cart_items i ON i.cart_id = c.id
WHERE c.id = sqlc.arg(id) AND c.tenant_id = sqlc.arg(tenant_id) AND c.user_id = sqlc.arg(user_id)
ORDER BY i.title, i.id;

-- name: PruneMarketingMessages :execrows
-- The limit looks back a week; the rest is kept for the customer's data export.
DELETE FROM marketing_messages WHERE sent_at < sqlc.arg(before)::timestamptz;
