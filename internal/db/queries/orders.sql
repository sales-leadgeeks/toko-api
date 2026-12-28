-- name: CreateOrder :one
INSERT INTO orders (user_id, cart_id, status, currency, pricing_subtotal, pricing_discount, pricing_tax, pricing_shipping, pricing_total, shipping_address, shipping_option, notes, applied_voucher_code, tenant_id, order_number, idempotency_key, idempotency_fingerprint)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
RETURNING *;

-- name: GetOrderByIdempotencyKey :one
-- The order a customer's checkout attempt created, if any.
SELECT *
FROM orders
WHERE tenant_id = sqlc.arg(tenant_id)
  AND user_id = sqlc.arg(user_id)
  AND idempotency_key = sqlc.arg(idempotency_key)::text;

-- name: NextOrderNumber :one
-- Next number of the day. No row means the day has no counter yet: call
-- StartOrderNumbers.
UPDATE order_number_counters
SET last_value = last_value + 1
WHERE day = sqlc.arg(day)
RETURNING last_value;

-- name: StartOrderNumbers :one
-- Creates the day's counter after the highest number already used that day, at 10000 at
-- the earliest. When another checkout created it first, it takes the next number
-- instead. The releases before this counter number an order by counting the day's
-- orders; beginning above what they can reach lets them go on after a rollback, although
-- a refused checkout leaves a gap here.
INSERT INTO order_number_counters AS c (day, last_value)
VALUES (
  sqlc.arg(day),
  (SELECT GREATEST(9999, COALESCE(MAX(substring(o.order_number FROM '^ORD-[0-9]{8}-([0-9]{1,15})$')::bigint), 0)) + 1
   FROM orders o
   WHERE o.created_at >= sqlc.arg(start_at) AND o.created_at < sqlc.arg(end_at))
)
ON CONFLICT (day) DO UPDATE SET last_value = c.last_value + 1
RETURNING last_value;

-- name: CountUnpaidOrders :one
-- Those that can hold stock: new ones, and older ones with an open payment link or a
-- transfer proof of the last three days. The others wait for the worker only.
SELECT count(*) FROM orders o
WHERE o.tenant_id = sqlc.arg(tenant_id) AND o.user_id = sqlc.arg(user_id) AND o.status = 'PENDING_PAYMENT'
  AND (o.created_at > now() - interval '3 days'
       OR EXISTS (SELECT 1 FROM payments p WHERE p.order_id = o.id AND p.status = 'PENDING' AND p.expires_at > now())
       OR EXISTS (SELECT 1 FROM payment_proofs f WHERE f.order_id = o.id HAVING min(f.created_at) > now() - interval '3 days'));

-- name: CountRecentOrders :one
SELECT count(*) FROM orders
WHERE tenant_id = sqlc.arg(tenant_id) AND user_id = sqlc.arg(user_id) AND created_at > now() - interval '24 hours';

-- name: LockCustomerCheckout :exec
SELECT pg_advisory_xact_lock(hashtextextended('checkout:' || sqlc.arg(tenant_id)::uuid::text || ':' || sqlc.arg(user_id)::uuid::text, 0));

-- name: CreateOrderItem :exec
INSERT INTO order_items (order_id, product_id, variant_id, title, slug, qty, unit_price, subtotal)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: GetOrderByIDForUser :one
SELECT *
FROM orders
WHERE id = sqlc.arg(id)
  AND user_id = sqlc.arg(user_id)
  AND tenant_id = sqlc.arg(tenant_id);

-- name: FindOwnOrder :one
-- An order of a customer by its id or by its number, which is what customers see.
SELECT id, status
FROM orders
WHERE user_id = sqlc.arg(user_id)
  AND tenant_id = sqlc.arg(tenant_id)
  AND (id = sqlc.narg(id) OR order_number = sqlc.arg(number)::text);

-- name: GetOrderByID :one
SELECT *
FROM orders
WHERE id = $1
LIMIT 1;

-- Settlement writers (payment webhook, admin payment confirmation, checkout
-- expiry, customer cancel, payment intent creation) lock the order row first;
-- see the lock-order comment in internal/jobs/checkout_expiry.go.
-- name: GetOrderByIDForUpdate :one
-- FOR NO KEY UPDATE, not FOR UPDATE: it still serializes every writer of the
-- order row, but lets child-row inserts (voucher_usages, payment_events, ...)
-- take their FK KEY SHARE lock. Payment settlement keeps this lock while the
-- voucher service inserts voucher_usages on another pooled connection; with
-- FOR UPDATE that insert waited on the settlement's own transaction until the
-- request timed out.
SELECT *
FROM orders
WHERE id = $1
LIMIT 1
FOR NO KEY UPDATE;

-- name: ListOrdersForUser :many
-- With the number of lines, the first picture and the channel of the current payment.
SELECT o.id, o.order_number, o.status, o.pricing_total, o.currency, o.created_at, o.updated_at,
       (SELECT COUNT(*) FROM order_items oi WHERE oi.order_id = o.id) AS item_count,
       COALESCE((SELECT pi.url FROM order_items oi JOIN product_images pi ON pi.product_id = oi.product_id
                 WHERE oi.order_id = o.id ORDER BY pi.sort_order LIMIT 1), '')::text AS thumbnail_url,
       COALESCE((SELECT p.channel FROM payments p WHERE p.order_id = o.id
                 -- The current payment, as in GetCurrentPaymentByOrder.
                 ORDER BY CASE p.status WHEN 'PAID' THEN 0 WHEN 'PARTIALLY_REFUNDED' THEN 0 WHEN 'REFUNDED' THEN 1 ELSE 2 END, p.created_at DESC, p.id DESC
                 LIMIT 1), '')::text AS payment_channel
FROM orders o
WHERE o.user_id = sqlc.arg(user_id)
  AND o.tenant_id = sqlc.arg(tenant_id)
ORDER BY o.created_at DESC, o.id
LIMIT sqlc.arg(limit_value) OFFSET sqlc.arg(offset_value);

-- name: CountOrdersForUser :one
SELECT COUNT(*)
FROM orders
WHERE user_id = sqlc.arg(user_id)
  AND tenant_id = sqlc.arg(tenant_id);

-- name: ListOrderItemsByOrder :many
SELECT oi.id, oi.order_id, oi.product_id, oi.variant_id, oi.title, oi.slug, oi.qty, oi.unit_price, oi.subtotal,
       COALESCE((SELECT pi.url FROM product_images pi WHERE pi.product_id = oi.product_id ORDER BY pi.sort_order, pi.id LIMIT 1), '')::text AS image_url
FROM order_items oi
WHERE oi.order_id = $1
ORDER BY oi.title ASC, oi.id;

-- name: OrderStates :many
-- What the event streams watch. The streams checked whose orders these are.
SELECT o.id, o.status, COALESCE(p.status::text, '')::text AS payment_status, GREATEST(o.updated_at, p.updated_at)::timestamptz AS changed_at
FROM orders o
LEFT JOIN LATERAL (
  -- The current payment, as in GetCurrentPaymentByOrder.
  SELECT status, updated_at FROM payments
  WHERE order_id = o.id
  ORDER BY CASE status WHEN 'PAID' THEN 0 WHEN 'PARTIALLY_REFUNDED' THEN 0 WHEN 'REFUNDED' THEN 1 ELSE 2 END, created_at DESC, id DESC
  LIMIT 1
) p ON true
WHERE o.id = ANY(sqlc.arg(ids)::uuid[]);
