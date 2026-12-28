-- Admin order and voucher management queries. These power the admin dashboard
-- list/detail views, which need cross-user visibility that the customer-facing
-- order queries deliberately do not provide.

-- name: AdminCountOrders :one
SELECT COUNT(*)
FROM orders o
WHERE o.tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(status)::order_status IS NULL OR o.status = sqlc.arg(status)::order_status)
  AND (sqlc.narg(search)::text IS NULL
       OR o.order_number ILIKE '%' || sqlc.arg(search)::text || '%'
       OR o.user_id IN (SELECT u.id FROM users u
                        WHERE u.email ILIKE '%' || sqlc.arg(search)::text || '%' OR u.name ILIKE '%' || sqlc.arg(search)::text || '%'))
  AND (sqlc.narg(start_at)::timestamptz IS NULL OR o.created_at >= sqlc.arg(start_at)::timestamptz)
  AND (sqlc.narg(end_at)::timestamptz IS NULL OR o.created_at < sqlc.arg(end_at)::timestamptz);

-- name: AdminListOrders :many
-- The page is picked first, so that the parts of the orders before it are not read.
WITH page AS (
  SELECT o.id
  FROM orders o
  WHERE o.tenant_id = sqlc.arg(tenant_id)
    AND (sqlc.narg(status)::order_status IS NULL OR o.status = sqlc.arg(status)::order_status)
    AND (sqlc.narg(search)::text IS NULL
         OR o.order_number ILIKE '%' || sqlc.arg(search)::text || '%'
         OR o.user_id IN (SELECT u.id FROM users u
                          WHERE u.email ILIKE '%' || sqlc.arg(search)::text || '%' OR u.name ILIKE '%' || sqlc.arg(search)::text || '%'))
    AND (sqlc.narg(start_at)::timestamptz IS NULL OR o.created_at >= sqlc.arg(start_at)::timestamptz)
    AND (sqlc.narg(end_at)::timestamptz IS NULL OR o.created_at < sqlc.arg(end_at)::timestamptz)
  ORDER BY o.created_at DESC, o.id
  LIMIT sqlc.arg(limit_value) OFFSET sqlc.arg(offset_value)
)
SELECT o.id,
       o.order_number,
       o.user_id,
       o.status,
       o.currency,
       o.pricing_total,
       o.pricing_subtotal,
       o.pricing_discount,
       o.pricing_tax,
       o.pricing_shipping,
       o.applied_voucher_code,
       o.created_at,
       o.updated_at,
       u.name  AS customer_name,
       u.email AS customer_email,
       COALESCE((SELECT SUM(qty) FROM order_items WHERE order_id = o.id), 0)::int AS items_count,
       COALESCE((SELECT status::text FROM payments WHERE order_id = o.id AND tenant_id = o.tenant_id ORDER BY CASE status WHEN 'PAID' THEN 0 WHEN 'PARTIALLY_REFUNDED' THEN 0 WHEN 'REFUNDED' THEN 1 ELSE 2 END, created_at DESC LIMIT 1), '')::text AS payment_status,
       (SELECT courier FROM shipments WHERE order_id = o.id AND tenant_id = o.tenant_id LIMIT 1) AS courier,
       (SELECT tracking_number FROM shipments WHERE order_id = o.id AND tenant_id = o.tenant_id LIMIT 1) AS tracking_number
FROM page
JOIN orders o ON o.id = page.id
LEFT JOIN users u ON u.id = o.user_id
ORDER BY o.created_at DESC, o.id;

-- name: AdminGetOrder :one
SELECT o.id,
       o.order_number,
       o.user_id,
       o.status,
       o.currency,
       o.pricing_total,
       o.pricing_subtotal,
       o.pricing_discount,
       o.pricing_tax,
       o.pricing_shipping,
       o.applied_voucher_code,
       o.shipping_address,
       o.shipping_option,
       o.notes,
       o.created_at,
       o.updated_at,
       u.name  AS customer_name,
       u.email AS customer_email,
       COALESCE((SELECT SUM(qty) FROM order_items WHERE order_id = o.id), 0)::int AS items_count,
       COALESCE((SELECT status::text FROM payments WHERE order_id = o.id AND tenant_id = o.tenant_id ORDER BY CASE status WHEN 'PAID' THEN 0 WHEN 'PARTIALLY_REFUNDED' THEN 0 WHEN 'REFUNDED' THEN 1 ELSE 2 END, created_at DESC LIMIT 1), '')::text AS payment_status,
       (SELECT courier FROM shipments WHERE order_id = o.id AND tenant_id = o.tenant_id LIMIT 1) AS courier,
       (SELECT tracking_number FROM shipments WHERE order_id = o.id AND tenant_id = o.tenant_id LIMIT 1) AS tracking_number
FROM orders o
LEFT JOIN users u ON u.id = o.user_id
WHERE o.id = sqlc.arg(id)
  AND o.tenant_id = sqlc.arg(tenant_id)
LIMIT 1;

-- name: AdminOrderStats :one
-- Revenue rule (docs/contracts/analytics.md): total_revenue is net of
-- non-FAILED refunds over revenue orders; average_order_value =
-- total_revenue / revenue_orders. Status counters count every order.
WITH refunded AS (
    SELECT rf.order_id, SUM(rf.amount)::bigint AS amount
    FROM refunds rf
    WHERE rf.tenant_id = sqlc.arg(tenant_id) AND rf.status <> 'FAILED'
    GROUP BY rf.order_id
)
SELECT COUNT(*)::bigint                                                                    AS total_orders,
       COALESCE(SUM(o.pricing_total - COALESCE(r.amount, 0)) FILTER (WHERE o.status IN ('PAID','PACKED','SHIPPED','OUT_FOR_DELIVERY','DELIVERED') AND (r.order_id IS NULL OR r.amount < o.pricing_total)), 0)::bigint AS total_revenue,
       COUNT(*) FILTER (WHERE o.status IN ('PAID','PACKED','SHIPPED','OUT_FOR_DELIVERY','DELIVERED') AND (r.order_id IS NULL OR r.amount < o.pricing_total))::bigint AS revenue_orders,
       COUNT(*) FILTER (WHERE o.status = 'PENDING_PAYMENT')::bigint                        AS pending_orders,
       COUNT(*) FILTER (WHERE o.status = 'PAID')::bigint                                   AS paid_orders,
       COUNT(*) FILTER (WHERE o.status IN ('SHIPPED', 'OUT_FOR_DELIVERY'))::bigint         AS shipped_orders,
       COUNT(*) FILTER (WHERE o.status = 'DELIVERED')::bigint                              AS delivered_orders,
       COUNT(*) FILTER (WHERE o.status = 'CANCELLED')::bigint                              AS cancelled_orders,
       COUNT(*) FILTER (WHERE o.status = 'EXPIRED')::bigint                                AS expired_orders,
       COALESCE(SUM(o.pricing_total - COALESCE(r.amount, 0)) FILTER (WHERE o.status IN ('PAID','PACKED','SHIPPED','OUT_FOR_DELIVERY','DELIVERED') AND (r.order_id IS NULL OR r.amount < o.pricing_total))
                / NULLIF(COUNT(*) FILTER (WHERE o.status IN ('PAID','PACKED','SHIPPED','OUT_FOR_DELIVERY','DELIVERED') AND (r.order_id IS NULL OR r.amount < o.pricing_total)), 0), 0)::bigint AS average_order_value
FROM orders o
LEFT JOIN refunded r ON r.order_id = o.id
WHERE o.tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(start_at)::timestamptz IS NULL OR o.created_at >= sqlc.arg(start_at)::timestamptz)
  AND (sqlc.narg(end_at)::timestamptz IS NULL OR o.created_at < sqlc.arg(end_at)::timestamptz);

-- name: AdminCountCustomers :one
-- A user has one membership per store.
SELECT COUNT(*)::bigint
FROM tenant_memberships tm
JOIN users u ON u.id = tm.user_id
WHERE tm.tenant_id = sqlc.arg(tenant_id)
  AND NOT ('admin' = ANY(u.roles));

-- name: AdminCountProductsTotal :one
SELECT COUNT(*)::bigint
FROM products
WHERE tenant_id = sqlc.arg(tenant_id);

-- name: AdminTopProductsByRevenue :many
-- Item-level gross subtotal of revenue orders (fully refunded orders excluded).
-- The names are looked up for the winners only.
WITH refunded AS (
    SELECT rf.order_id, SUM(rf.amount)::bigint AS amount
    FROM refunds rf
    WHERE rf.tenant_id = sqlc.arg(tenant_id) AND rf.status <> 'FAILED'
    GROUP BY rf.order_id
), top AS (
    SELECT oi.product_id, SUM(oi.qty)::bigint AS units_sold, SUM(oi.subtotal)::bigint AS revenue
    FROM order_items oi
    JOIN orders o ON o.id = oi.order_id
    LEFT JOIN refunded r ON r.order_id = o.id
    WHERE o.tenant_id = sqlc.arg(tenant_id)
      AND o.status IN ('PAID','PACKED','SHIPPED','OUT_FOR_DELIVERY','DELIVERED') AND (r.order_id IS NULL OR r.amount < o.pricing_total)
      AND (sqlc.narg(start_at)::timestamptz IS NULL OR o.created_at >= sqlc.arg(start_at)::timestamptz)
      AND (sqlc.narg(end_at)::timestamptz IS NULL OR o.created_at < sqlc.arg(end_at)::timestamptz)
    GROUP BY oi.product_id
    ORDER BY revenue DESC, oi.product_id
    LIMIT sqlc.arg(limit_value)
)
SELECT top.product_id, name.title::text AS title, name.slug::text AS slug, top.units_sold, top.revenue
FROM top
CROSS JOIN LATERAL (SELECT MIN(oi.title) AS title, MIN(oi.slug) AS slug FROM order_items oi WHERE oi.product_id = top.product_id) name
ORDER BY top.revenue DESC, top.product_id;

-- name: AdminListVouchers :many
SELECT v.id,
       v.code,
       v.kind,
       v.value,
       v.percent_bps,
       v.min_spend,
       v.usage_limit,
       v.used_count,
       v.per_user_limit,
       v.valid_from,
       v.valid_to,
       v.combinable,
       v.priority,
       v.product_ids,
       v.category_ids,
       v.brand_ids,
       v.created_at,
       v.updated_at
FROM vouchers v
WHERE v.tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(search)::text IS NULL OR v.code ILIKE '%' || sqlc.arg(search)::text || '%')
  AND (sqlc.narg(kind)::discount_kind IS NULL OR v.kind = sqlc.arg(kind)::discount_kind)
ORDER BY v.created_at DESC, v.id
LIMIT sqlc.arg(limit_value) OFFSET sqlc.arg(offset_value);

-- name: AdminCountVouchers :one
SELECT COUNT(*)
FROM vouchers v
WHERE v.tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(search)::text IS NULL OR v.code ILIKE '%' || sqlc.arg(search)::text || '%')
  AND (sqlc.narg(kind)::discount_kind IS NULL OR v.kind = sqlc.arg(kind)::discount_kind);

-- name: AdminVoucherStats :one
SELECT COUNT(*)::bigint                                                                     AS total_vouchers,
       COUNT(*) FILTER (
           WHERE (valid_from IS NULL OR valid_from <= now())
             AND (valid_to IS NULL OR valid_to >= now())
             AND (usage_limit IS NULL OR used_count < usage_limit)
       )::bigint                                                                            AS active_vouchers,
       COALESCE(SUM(used_count), 0)::bigint                                                 AS total_usage
FROM vouchers
WHERE tenant_id = sqlc.arg(tenant_id);

-- name: AdminDeleteVoucher :execrows
-- The code as given, or else in capitals, which is how codes are stored today.
DELETE FROM vouchers v
WHERE v.tenant_id = sqlc.arg(tenant_id)
  AND v.code = COALESCE((SELECT e.code FROM vouchers e WHERE e.code = sqlc.arg(code) AND e.tenant_id = sqlc.arg(tenant_id)), upper(sqlc.arg(code)))
  -- Its uses would go with it, and with them the limit per customer.
  AND NOT EXISTS (SELECT 1 FROM voucher_usages u WHERE u.voucher_id = v.id);

-- name: AdminVoucherExists :one
SELECT EXISTS (SELECT 1 FROM vouchers WHERE tenant_id = sqlc.arg(tenant_id) AND code IN (sqlc.arg(code), upper(sqlc.arg(code))));

-- Refund-needed payments: captured payments (PAID, or PARTIALLY_REFUNDED with
-- the rest still to return) whose money the shop must give back by hand,
-- because the order is outside the paid lineage (expired or cancelled) or
-- because another payment had already settled the order. The webhook records
-- the second case with a payment_events row whose payload "event" is
-- payment.DuplicateCaptureEvent. All three queries use the same predicate.
-- name: AdminCountRefundNeededPayments :one
-- The money of an order that is not paid, and second payments of a paid order. Two
-- small sets with an index each, instead of a look at every payment.
WITH needed AS (
    SELECT p.id
    FROM orders o
    JOIN payments p ON p.order_id = o.id AND p.tenant_id = o.tenant_id AND p.status IN ('PAID', 'PARTIALLY_REFUNDED')
    WHERE o.tenant_id = sqlc.arg(tenant_id) AND o.status IN ('PENDING_PAYMENT', 'EXPIRED', 'CANCELLED')
    UNION
    SELECT p.id
    FROM payment_events e
    JOIN payments p ON p.id = e.payment_id AND p.status IN ('PAID', 'PARTIALLY_REFUNDED')
    WHERE p.tenant_id = sqlc.arg(tenant_id) AND e.payload ->> 'event' = 'webhook.duplicate_capture'
)
SELECT COUNT(*) FROM needed;

-- amount is what is still to be returned.
-- name: AdminListRefundNeededPayments :many
WITH needed AS (
    SELECT p.id
    FROM orders o
    JOIN payments p ON p.order_id = o.id AND p.tenant_id = o.tenant_id AND p.status IN ('PAID', 'PARTIALLY_REFUNDED')
    WHERE o.tenant_id = sqlc.arg(tenant_id) AND o.status IN ('PENDING_PAYMENT', 'EXPIRED', 'CANCELLED')
    UNION
    SELECT p.id
    FROM payment_events e
    JOIN payments p ON p.id = e.payment_id AND p.status IN ('PAID', 'PARTIALLY_REFUNDED')
    WHERE p.tenant_id = sqlc.arg(tenant_id) AND e.payload ->> 'event' = 'webhook.duplicate_capture'
)
SELECT p.id,
       p.order_id,
       o.order_number,
       p.provider,
       (COALESCE(p.amount, o.pricing_total) - p.refunded_amount)::bigint AS amount,
       o.status AS order_status,
       p.updated_at AS paid_at,
       (CASE WHEN p.provider = 'midtrans' THEN COALESCE(NULLIF(p.provider_reference, ''), p.order_id::text) ELSE COALESCE(p.intent_token, '') END)::text AS reference,
       EXISTS (SELECT 1 FROM refunds rf WHERE rf.order_id = p.order_id AND (rf.payment_id = p.id OR rf.payment_id IS NULL)
               AND rf.settled_at IS NULL AND rf.status <> 'FAILED')::boolean AS refund_open,
       EXISTS (SELECT 1 FROM returns rt WHERE rt.order_id = p.order_id AND rt.status IN ('REQUESTED', 'APPROVED'))::boolean AS return_open,
       EXISTS (SELECT 1 FROM returns rt WHERE rt.order_id = p.order_id AND rt.status = 'RECEIVED')::boolean AS goods_back,
       u.email
FROM needed
JOIN payments p ON p.id = needed.id
JOIN orders o ON o.id = p.order_id AND o.tenant_id = sqlc.arg(tenant_id)
LEFT JOIN users u ON u.id = o.user_id
ORDER BY p.updated_at DESC, p.id
LIMIT sqlc.arg(limit_value) OFFSET sqlc.arg(offset_value);

-- Locks the payment row before AdminMarkPaymentRefunded reads the refunds of
-- the payment, so a gateway refund being reserved under the same lock is seen.
-- name: AdminLockPaymentForRefund :one
SELECT p.refunded_amount
FROM payments p
WHERE p.id = sqlc.arg(id)
  AND p.tenant_id = sqlc.arg(tenant_id)
FOR UPDATE;

-- Drains one refund-needed payment (manual ops: no provider refund is called).
-- Anything outside the refund-needed set, or with a gateway refund still
-- unsettled, matches no row (ErrNoRows -> 409 NOT_REFUNDABLE).
-- refunded_amount is set to the paid amount, keeping the refund lifecycle rule
-- (REFUNDED <=> refunded_amount equals the paid amount, migration 000044).
-- name: AdminMarkPaymentRefunded :one
UPDATE payments p
SET status = 'REFUNDED',
    refunded_amount = COALESCE(p.amount, o.pricing_total),
    updated_at = now()
FROM orders o
WHERE p.id = sqlc.arg(id)
  AND p.tenant_id = sqlc.arg(tenant_id)
  AND o.id = p.order_id
  AND o.tenant_id = sqlc.arg(tenant_id)
  AND p.status IN ('PAID', 'PARTIALLY_REFUNDED')
  AND (o.status NOT IN ('PAID', 'PACKED', 'SHIPPED', 'OUT_FOR_DELIVERY', 'DELIVERED')
       OR EXISTS (SELECT 1 FROM payment_events e
                  WHERE e.payment_id = p.id AND e.payload ->> 'event' = 'webhook.duplicate_capture'))
  AND NOT EXISTS (SELECT 1 FROM refunds rf
                  WHERE rf.tenant_id = sqlc.arg(tenant_id)
                    AND rf.order_id = p.order_id
                    AND (rf.payment_id = p.id OR rf.payment_id IS NULL)
                    AND rf.settled_at IS NULL
                    AND rf.status <> 'FAILED')
RETURNING p.id, p.order_id, p.status, p.refunded_amount;

-- name: AdminListCustomers :many
-- Customers with an order in the store, newest first. Without a limit it lists all
-- of them, as clients from before the paging expect.
SELECT u.id, u.name, u.email, u.created_at
FROM users u
WHERE EXISTS (SELECT 1 FROM orders o WHERE o.tenant_id = sqlc.arg(tenant_id) AND o.user_id = u.id)
  AND (sqlc.narg(search)::text IS NULL OR u.name ILIKE '%' || sqlc.narg(search)::text || '%' OR u.email::text ILIKE '%' || sqlc.narg(search)::text || '%')
ORDER BY u.created_at DESC, u.id
LIMIT sqlc.narg(limit_value)::int OFFSET sqlc.arg(offset_value)::int;

-- name: AdminCountOrderingCustomers :one
SELECT COUNT(*)
FROM users u
WHERE EXISTS (SELECT 1 FROM orders o WHERE o.tenant_id = sqlc.arg(tenant_id) AND o.user_id = u.id)
  AND (sqlc.narg(search)::text IS NULL OR u.name ILIKE '%' || sqlc.narg(search)::text || '%' OR u.email::text ILIKE '%' || sqlc.narg(search)::text || '%');
