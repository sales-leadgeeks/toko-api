-- name: RefreshCartPrices :many
-- Gives every line its current price and returns the lines that changed. This is
-- the only place that decides what a line costs: a flash-sale line the sale price
-- while the sale runs and has enough left, any other line the price of its variant
-- or product, or the price for its quantity when that is lower (with_tiers). A sale
-- never makes a cheaper variant dearer. A
-- flash-sale line whose sale is over becomes an ordinary line. A line without a variant
-- gets the only variant of its product, since an order needs one. item_id limits it to
-- one line.
WITH current AS (
  SELECT i.id, i.unit_price AS old_price, i.campaign_id AS old_campaign, COALESCE(i.variant_id, only_one.id) AS variant_id,
         sale.campaign_id, GREATEST(LEAST(sale.price, COALESCE(v.price, p.price), tier.unit_price), 0) AS price
  FROM cart_items i
  JOIN carts c ON c.id = i.cart_id
  JOIN products p ON p.id = i.product_id AND p.tenant_id = c.tenant_id
  LEFT JOIN LATERAL (
    SELECT (array_agg(x.id))[1] AS id FROM product_variants x
    WHERE i.variant_id IS NULL AND x.product_id = i.product_id HAVING count(*) = 1
  ) only_one ON true
  LEFT JOIN product_variants v ON v.id = COALESCE(i.variant_id, only_one.id)
  LEFT JOIN LATERAL (
    SELECT fc.id AS campaign_id, fi.sale_price AS price
    FROM flash_sale_items fi
    JOIN flash_sale_campaigns fc ON fc.id = fi.campaign_id
    WHERE fc.id = i.campaign_id AND fi.product_id = i.product_id AND fc.tenant_id = c.tenant_id
      AND fc.status IN ('SCHEDULED', 'ACTIVE') AND now() >= fc.starts_at AND now() < fc.ends_at
      AND (fi.stock_limit IS NULL OR fi.sold_count + i.qty <= fi.stock_limit)
  ) sale ON true
  LEFT JOIN LATERAL (
    SELECT t.unit_price
    FROM product_price_tiers t
    WHERE sqlc.arg(with_tiers)::boolean AND t.product_id = p.id AND t.tenant_id = p.tenant_id AND t.min_qty <= i.qty
    ORDER BY t.min_qty DESC
    LIMIT 1
  ) tier ON true
  WHERE i.cart_id = sqlc.arg(cart_id) AND (sqlc.narg(item_id)::uuid IS NULL OR i.id = sqlc.narg(item_id)::uuid)
), changed AS (
  UPDATE cart_items i
  SET unit_price = current.price, subtotal = current.price * i.qty, campaign_id = current.campaign_id, variant_id = current.variant_id
  FROM current
  WHERE i.id = current.id
    AND (current.price <> current.old_price OR current.campaign_id IS DISTINCT FROM current.old_campaign
         OR i.variant_id IS DISTINCT FROM current.variant_id)
  RETURNING i.id, i.product_id, i.variant_id, i.title, current.old_price, current.price
)
SELECT id, product_id, variant_id, title, old_price::bigint AS old_price, price::bigint AS price
FROM changed
WHERE price <> old_price
ORDER BY title, id;

-- name: ListCartItems :many
-- weight_gram is the variant's weight, else the product's, else 0.
SELECT ci.id, ci.cart_id, ci.product_id, ci.variant_id, ci.campaign_id, ci.title, ci.slug,
       ci.qty, ci.unit_price, ci.subtotal,
       COALESCE(pv.price, p.price, ci.unit_price)::bigint AS base_unit_price,
       p.thumbnail AS image_url,
       COALESCE(pv.weight_gram, p.weight_gram, 0)::int AS weight_gram
FROM cart_items ci
LEFT JOIN products p ON p.id = ci.product_id
LEFT JOIN product_variants pv ON pv.id = ci.variant_id
WHERE ci.cart_id = $1
ORDER BY ci.title ASC, ci.id;

-- name: CreateCartItem :one
INSERT INTO cart_items (cart_id, product_id, variant_id, campaign_id, title, slug, qty, unit_price, subtotal)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING id, cart_id, product_id, variant_id, title, slug, qty, unit_price, subtotal, campaign_id;

-- name: UpdateCartItemQty :one
UPDATE cart_items
SET qty = sqlc.arg(qty)::int,
    subtotal = sqlc.arg(qty)::int * unit_price
WHERE id = sqlc.arg(id)
  AND cart_id = sqlc.arg(cart_id)
RETURNING id, cart_id, product_id, variant_id, title, slug, qty, unit_price, subtotal, campaign_id;

-- name: LowerCartItemPrice :exec
-- For the merge: the lower price that the customer has seen, in either cart. The checkout
-- asks when the goods cost more now.
UPDATE cart_items SET unit_price = sqlc.arg(unit_price), subtotal = qty * sqlc.arg(unit_price)
WHERE id = sqlc.arg(id) AND cart_id = sqlc.arg(cart_id) AND unit_price > sqlc.arg(unit_price);

-- name: DeleteCartItem :exec
DELETE FROM cart_items
WHERE id = $1
  AND cart_id = $2;

-- name: FindCartItemByProductVariant :one
SELECT id, cart_id, product_id, variant_id, title, slug, qty, unit_price, subtotal, campaign_id
FROM cart_items
WHERE cart_id = $1
  AND product_id = $2
  AND (variant_id IS NOT DISTINCT FROM $3)
  AND (campaign_id IS NOT DISTINCT FROM $4)
LIMIT 1;

-- name: GetCartItem :one
SELECT id, cart_id, product_id, variant_id, title, slug, qty, unit_price, subtotal, campaign_id
FROM cart_items
WHERE id = sqlc.arg(id)
  AND cart_id = sqlc.arg(cart_id);

-- name: LockCartItems :many
-- Freezes the lines while checkout prices and orders them. A quantity change that
-- arrives meanwhile waits and then finds the line gone.
SELECT id
FROM cart_items
WHERE cart_id = $1
ORDER BY id
FOR UPDATE;

-- name: SumCartItemQty :one
-- All lines of the same goods. After a sale has ended there can be two.
SELECT COALESCE(sum(qty), 0)::bigint FROM cart_items
WHERE cart_id = sqlc.arg(cart_id) AND product_id = sqlc.arg(product_id)
  AND variant_id IS NOT DISTINCT FROM sqlc.arg(variant_id) AND campaign_id IS NOT DISTINCT FROM sqlc.arg(campaign_id);

-- name: CountCartItems :one
SELECT count(*) FROM cart_items WHERE cart_id = $1;

-- name: DeleteMergedCartItems :exec
-- The lines are in the cart of the customer now. A browser tab that still knows the guest
-- cart must not order them again.
DELETE FROM cart_items WHERE cart_id = sqlc.arg(cart_id);

-- name: DeleteOrderedCartItems :exec
DELETE FROM cart_items
WHERE cart_id = sqlc.arg(cart_id)
  AND id = ANY(sqlc.arg(item_ids)::uuid[]);

-- name: GetRunningFlashSaleItem :one
SELECT i.sale_price, i.stock_limit, i.sold_count
FROM flash_sale_items i
JOIN flash_sale_campaigns c ON c.id = i.campaign_id
WHERE i.campaign_id = sqlc.arg(campaign_id) AND i.product_id = sqlc.arg(product_id) AND c.tenant_id = sqlc.arg(tenant_id)
  AND c.status IN ('SCHEDULED', 'ACTIVE') AND c.starts_at <= now() AND c.ends_at > now();
