-- name: GetVoucherByCodeForUpdate :one
-- Voucher codes are unique per tenant (uq_vouchers_tenant_code).
SELECT *
FROM vouchers
WHERE tenant_id = sqlc.arg(tenant_id)
  AND code = sqlc.arg(code)
FOR UPDATE;

-- name: CountVoucherUsageByUser :one
-- Uses that count against the per-user limit: paid orders plus the unpaid ones
-- that hold a reservation.
SELECT COUNT(*)
FROM voucher_usages
WHERE voucher_id = $1
  AND user_id = $2
  AND status <> 'RELEASED';

-- name: InsertVoucherUsage :exec
INSERT INTO voucher_usages (voucher_id, user_id, order_id, amount)
VALUES ($1, $2, $3, $4)
ON CONFLICT (voucher_id, order_id) DO NOTHING;

-- name: GetVoucherUsageByOrder :one
SELECT *
FROM voucher_usages
WHERE voucher_id = $1
  AND order_id = $2
LIMIT 1;

-- name: MarkVoucherUsageUsed :execrows
-- Turns the order's reservation into a use when the order is paid.
UPDATE voucher_usages
SET status = 'USED',
    used_at = now(),
    released_at = NULL
WHERE id = $1
  AND status = sqlc.arg(from_status);

-- name: LockVouchersReservedByOrders :many
-- Locks, in ascending id, the vouchers the orders hold a reservation on. Vouchers
-- come last in the lock order of internal/reservation.
SELECT v.id
FROM vouchers v
WHERE v.id IN (
  SELECT vu.voucher_id
  FROM voucher_usages vu
  WHERE vu.order_id = ANY(sqlc.arg(order_ids)::uuid[])
    AND vu.status = 'RESERVED'
)
ORDER BY v.id
FOR UPDATE;

-- name: ReleaseVoucherReservations :execrows
-- Gives back the voucher uses the orders reserved. Each RESERVED row is released
-- once, however often this runs. Call LockVouchersReservedByOrders first.
WITH released AS (
  UPDATE voucher_usages
  SET status = 'RELEASED',
      released_at = now()
  WHERE order_id = ANY(sqlc.arg(order_ids)::uuid[])
    AND status = 'RESERVED'
  RETURNING voucher_id
), counts AS (
  SELECT voucher_id, count(*)::int AS n
  FROM released
  GROUP BY voucher_id
)
UPDATE vouchers v
SET used_count = GREATEST(v.used_count - counts.n, 0),
    updated_at = now()
FROM counts
WHERE v.id = counts.voucher_id;

-- name: ListEndedOrdersWithReservedVoucher :many
-- Orders that ended unpaid but still hold a voucher reservation.
SELECT DISTINCT vu.order_id
FROM voucher_usages vu
JOIN orders o ON o.id = vu.order_id
WHERE vu.status = 'RESERVED'
  AND o.tenant_id = sqlc.arg(tenant_id)
  AND o.status IN ('CANCELLED', 'EXPIRED')
ORDER BY vu.order_id
LIMIT sqlc.arg(batch_size);

-- name: ListProductScopes :many
-- Category and brand of products, for vouchers limited to either.
SELECT id, category_id, brand_id
FROM products
WHERE tenant_id = sqlc.arg(tenant_id)
  AND id = ANY(sqlc.arg(product_ids)::uuid[]);

-- name: ReserveVoucherUsage :exec
-- Holds one use for an order that waits for payment. The caller holds the voucher
-- row lock and has checked the limits; IncreaseVoucherUsedCount counts the use.
INSERT INTO voucher_usages (voucher_id, user_id, order_id, amount, status)
VALUES ($1, $2, $3, $4, 'RESERVED');
