-- Bundles and quantity prices. A bundle runs while it is active, between its times.

-- name: ListCartBundles :many
-- The bundles a shopper chose with their items, in the order they were chosen.
-- running is false for a bundle that is over; it saves nothing.
SELECT cb.bundle_id, b.name, b.price, cb.qty AS wanted, cb.shown_discount, bi.variant_id, bi.qty AS item_qty,
       (b.active AND b.deleted_at IS NULL AND (b.starts_at IS NULL OR b.starts_at <= now()) AND (b.ends_at IS NULL OR b.ends_at > now()))::boolean AS running
FROM cart_bundles cb
JOIN carts c ON c.id = cb.cart_id
JOIN bundles b ON b.id = cb.bundle_id AND b.tenant_id = c.tenant_id
JOIN bundle_items bi ON bi.bundle_id = b.id
WHERE cb.cart_id = sqlc.arg(cart_id)
ORDER BY cb.added_at, cb.bundle_id, bi.position, bi.variant_id;

-- name: SetCartBundleDiscount :exec
UPDATE cart_bundles SET shown_discount = sqlc.arg(shown_discount)
WHERE cart_id = sqlc.arg(cart_id) AND bundle_id = sqlc.arg(bundle_id);

-- name: AddCartBundle :exec
INSERT INTO cart_bundles (cart_id, bundle_id, qty) VALUES (sqlc.arg(cart_id), sqlc.arg(bundle_id), sqlc.arg(qty))
ON CONFLICT (cart_id, bundle_id) DO UPDATE SET qty = LEAST(cart_bundles.qty + EXCLUDED.qty, sqlc.arg(max_qty)::int);

-- name: ClearCartBundles :exec
DELETE FROM cart_bundles WHERE cart_id = sqlc.arg(cart_id);

-- name: MoveCartBundles :exec
-- For the merge of a guest cart: the larger number of sets wins, as for the lines, and the
-- larger discount that the customer has seen.
INSERT INTO cart_bundles (cart_id, bundle_id, qty, shown_discount)
SELECT sqlc.arg(to_cart), g.bundle_id, g.qty, g.shown_discount FROM cart_bundles g WHERE g.cart_id = sqlc.arg(from_cart)
ON CONFLICT (cart_id, bundle_id) DO UPDATE SET qty = GREATEST(cart_bundles.qty, EXCLUDED.qty),
  shown_discount = GREATEST(cart_bundles.shown_discount, EXCLUDED.shown_discount);

-- name: CreateOrderBundle :exec
INSERT INTO order_bundles (order_id, bundle_id, name, qty, discount)
VALUES (sqlc.arg(order_id), sqlc.arg(bundle_id), sqlc.arg(name), sqlc.arg(qty), sqlc.arg(discount));

-- name: SumOrderBundleDiscount :one
SELECT COALESCE(sum(discount), 0)::bigint FROM order_bundles WHERE order_id = $1;

-- name: GetBundleForSale :many
-- The items of a bundle of the store, with what the cart needs to add them. buyable is
-- false for a bundle that is not running or a product that is not published.
SELECT b.name, bi.variant_id, bi.qty, v.product_id, v.stock, p.title, p.slug,
       (p.status = 'published' AND b.active AND (b.starts_at IS NULL OR b.starts_at <= now()) AND (b.ends_at IS NULL OR b.ends_at > now()))::boolean AS buyable
FROM bundles b
JOIN bundle_items bi ON bi.bundle_id = b.id
JOIN product_variants v ON v.id = bi.variant_id
JOIN products p ON p.id = v.product_id AND p.tenant_id = b.tenant_id
WHERE b.id = sqlc.arg(id) AND b.tenant_id = sqlc.arg(tenant_id) AND b.deleted_at IS NULL
ORDER BY bi.position, bi.variant_id;

-- name: ListBundlesOfProduct :many
-- The running bundles a product is part of, with all their items, as the product page
-- shows them. Only bundles that can be bought now.
SELECT b.id, b.name, b.price, bi.variant_id, bi.qty, v.price AS variant_price, v.product_id, p.title, p.slug, p.thumbnail
FROM bundles b
JOIN bundle_items bi ON bi.bundle_id = b.id
JOIN product_variants v ON v.id = bi.variant_id
JOIN products p ON p.id = v.product_id AND p.tenant_id = b.tenant_id
WHERE b.tenant_id = sqlc.arg(tenant_id) AND b.active AND b.deleted_at IS NULL
  AND (b.starts_at IS NULL OR b.starts_at <= now()) AND (b.ends_at IS NULL OR b.ends_at > now())
  AND EXISTS (SELECT 1 FROM bundle_items own JOIN product_variants ov ON ov.id = own.variant_id WHERE own.bundle_id = b.id AND ov.product_id = sqlc.arg(product_id))
  AND NOT EXISTS (SELECT 1 FROM bundle_items x JOIN product_variants xv ON xv.id = x.variant_id JOIN products xp ON xp.id = xv.product_id
                  WHERE x.bundle_id = b.id AND (xv.stock < x.qty OR xp.status <> 'published'))
ORDER BY b.created_at DESC, b.id, bi.position, bi.variant_id;

-- name: ListPriceTiers :many
SELECT min_qty, unit_price FROM product_price_tiers
WHERE product_id = sqlc.arg(product_id) AND tenant_id = sqlc.arg(tenant_id)
ORDER BY min_qty;

-- name: DeletePriceTiers :exec
DELETE FROM product_price_tiers WHERE product_id = sqlc.arg(product_id) AND tenant_id = sqlc.arg(tenant_id);

-- name: CreatePriceTier :exec
INSERT INTO product_price_tiers (product_id, tenant_id, min_qty, unit_price)
VALUES (sqlc.arg(product_id), sqlc.arg(tenant_id), sqlc.arg(min_qty), sqlc.arg(unit_price));

-- name: LockProductForTiers :one
SELECT id, slug, price FROM products WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) FOR NO KEY UPDATE;
