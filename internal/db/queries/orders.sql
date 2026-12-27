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
-- Creates the day's counter after the highest number already used that day. When
-- another checkout created it first, it takes the next number instead.
INSERT INTO order_number_counters AS c (day, last_value)
VALUES (
  sqlc.arg(day),
  (SELECT COALESCE(MAX(substring(o.order_number FROM '^ORD-[0-9]{8}-([0-9]{1,15})$')::bigint), 0) + 1
   FROM orders o
   WHERE o.created_at >= sqlc.arg(start_at) AND o.created_at < sqlc.arg(end_at))
)
ON CONFLICT (day) DO UPDATE SET last_value = c.last_value + 1
RETURNING last_value;

-- name: CreateOrderItem :exec
INSERT INTO order_items (order_id, product_id, variant_id, title, slug, qty, unit_price, subtotal)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: GetOrderByIDForUser :one
SELECT *
FROM orders
WHERE id = sqlc.arg(id)
  AND user_id = sqlc.arg(user_id)
  AND tenant_id = sqlc.arg(tenant_id);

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
SELECT *
FROM orders
WHERE user_id = sqlc.arg(user_id)
  AND tenant_id = sqlc.arg(tenant_id)
ORDER BY created_at DESC
LIMIT sqlc.arg(limit_value) OFFSET sqlc.arg(offset_value);

-- name: CountOrdersForUser :one
SELECT COUNT(*)
FROM orders
WHERE user_id = sqlc.arg(user_id)
  AND tenant_id = sqlc.arg(tenant_id);

-- name: UpdateOrderStatus :exec
UPDATE orders
SET status = $2,
    updated_at = now()
WHERE id = $1;

-- name: ListOrderItemsByOrder :many
SELECT id, order_id, product_id, variant_id, title, slug, qty, unit_price, subtotal
FROM order_items
WHERE order_id = $1
ORDER BY title ASC, id;

-- name: CountOrderItems :one
SELECT COUNT(*)
FROM order_items
WHERE order_id = $1;

-- name: GetOrderThumbnail :one
SELECT pi.url
FROM order_items oi
JOIN product_images pi ON pi.product_id = oi.product_id
WHERE oi.order_id = $1
ORDER BY pi.sort_order ASC
LIMIT 1;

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
