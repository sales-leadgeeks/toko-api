-- Queries of an admin cancellation of a PAID order (reservation.ReleasePaidOrder).
-- They cover both RESERVED and COMMITTED rows; the queries the unpaid paths use
-- (orders_settlement.sql) cover only RESERVED ones.

-- Stock a paid order holds, locked in ascending variant_id. Callers hold the
-- order row lock first.
-- name: ListHeldInventoryByOrderForUpdate :many
SELECT *
FROM inventory_reservations
WHERE order_id = $1
  AND tenant_id = $2
  AND status IN ('RESERVED', 'COMMITTED')
ORDER BY variant_id, id
FOR UPDATE;

-- Locks the flash-sale items a paid order holds quota on, in ascending id.
-- name: LockHeldFlashSaleItemsForOrder :many
SELECT i.id
FROM flash_sale_items i
WHERE i.id IN (
  SELECT f.flash_sale_item_id
  FROM flash_sale_order_items f
  JOIN orders o ON o.id = f.order_id
  WHERE f.order_id = sqlc.arg(order_id)
    AND o.tenant_id = sqlc.arg(tenant_id)
    AND f.status IN ('RESERVED', 'COMMITTED')
)
ORDER BY i.id
FOR UPDATE OF i;

-- Returns the flash-sale quota of a paid order. A row leaves RESERVED/COMMITTED
-- exactly once, so running it again changes nothing.
-- name: ReleaseHeldFlashSaleQuota :exec
WITH released AS (
  UPDATE flash_sale_order_items f
  SET status = 'RELEASED', updated_at = now()
  FROM orders o
  WHERE f.order_id = sqlc.arg(order_id)
    AND o.id = f.order_id
    AND o.tenant_id = sqlc.arg(tenant_id)
    AND f.status IN ('RESERVED', 'COMMITTED')
  RETURNING f.flash_sale_item_id, f.qty
)
UPDATE flash_sale_items item
SET sold_count = GREATEST(0, item.sold_count - released.qty)
FROM released
WHERE item.id = released.flash_sale_item_id;
