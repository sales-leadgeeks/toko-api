-- name: ListCartItems :many
-- The image is joined live rather than snapshotted into cart_items alongside
-- title and unit_price: those are frozen because a cart's price must not shift
-- underneath the shopper, whereas the image is presentational and should track
-- the product. weight_gram is the variant's weight, else the product's, else 0.
SELECT ci.id, ci.cart_id, ci.product_id, ci.variant_id, ci.campaign_id, ci.title, ci.slug,
       ci.qty, ci.unit_price, ci.subtotal,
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
SET qty = sqlc.arg(qty),
    subtotal = sqlc.arg(subtotal)
WHERE id = sqlc.arg(id)
  AND cart_id = sqlc.arg(cart_id)
RETURNING id, cart_id, product_id, variant_id, title, slug, qty, unit_price, subtotal, campaign_id;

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

-- name: DeleteOrderedCartItems :exec
DELETE FROM cart_items
WHERE cart_id = sqlc.arg(cart_id)
  AND id = ANY(sqlc.arg(item_ids)::uuid[]);
