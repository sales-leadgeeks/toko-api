-- Bundles as staff manage them.

-- name: AdminListBundles :many
SELECT b.id, b.name, b.price, b.active, b.starts_at, b.ends_at, b.created_at, b.updated_at, count(*) OVER () AS total
FROM bundles b
WHERE b.tenant_id = sqlc.arg(tenant_id) AND b.deleted_at IS NULL
ORDER BY b.created_at DESC, b.id
LIMIT sqlc.arg(limit_value) OFFSET sqlc.arg(offset_value);

-- name: AdminGetBundle :one
SELECT id, name, price, active, starts_at, ends_at, created_at, updated_at FROM bundles
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) AND deleted_at IS NULL;

-- name: AdminLockBundle :one
SELECT id, name, price, active, starts_at, ends_at, created_at, updated_at FROM bundles
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) AND deleted_at IS NULL FOR UPDATE;

-- name: AdminListBundleItems :many
SELECT bi.bundle_id, bi.variant_id, bi.qty, v.sku, v.price, v.stock, v.product_id, p.title, p.slug, p.status
FROM bundle_items bi
JOIN bundles b ON b.id = bi.bundle_id
JOIN product_variants v ON v.id = bi.variant_id
JOIN products p ON p.id = v.product_id
WHERE b.tenant_id = sqlc.arg(tenant_id) AND bi.bundle_id = ANY(sqlc.arg(bundle_ids)::uuid[])
ORDER BY bi.bundle_id, bi.position, bi.variant_id;

-- name: AdminCreateBundle :one
INSERT INTO bundles (tenant_id, name, price, active, starts_at, ends_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(name), sqlc.arg(price), sqlc.arg(active), sqlc.narg(starts_at), sqlc.narg(ends_at))
RETURNING id;

-- name: AdminUpdateBundle :exec
UPDATE bundles SET name = sqlc.arg(name), price = sqlc.arg(price), active = sqlc.arg(active),
    starts_at = sqlc.narg(starts_at), ends_at = sqlc.narg(ends_at), updated_at = now()
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) AND deleted_at IS NULL;

-- name: AdminDeleteBundle :execrows
-- It stays for the carts that refer to it; the checkout tells them that it is over.
UPDATE bundles SET deleted_at = now(), active = false
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) AND deleted_at IS NULL;

-- name: AdminClearBundleItems :exec
DELETE FROM bundle_items bi USING bundles b
WHERE bi.bundle_id = b.id AND b.id = sqlc.arg(bundle_id) AND b.tenant_id = sqlc.arg(tenant_id);

-- name: AdminAddBundleItem :execrows
-- No row for a variant of another store.
INSERT INTO bundle_items (bundle_id, variant_id, qty, position)
SELECT b.id, v.id, sqlc.arg(qty), sqlc.arg(position)
FROM bundles b
JOIN products p ON p.tenant_id = b.tenant_id
JOIN product_variants v ON v.product_id = p.id
WHERE b.id = sqlc.arg(bundle_id) AND b.tenant_id = sqlc.arg(tenant_id) AND v.id = sqlc.arg(variant_id);
