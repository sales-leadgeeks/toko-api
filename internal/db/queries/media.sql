-- name: ReserveMediaObjects :exec
-- Lists objects for deletion before they are uploaded. KeepMediaObjects takes them
-- off when the row that uses them is saved.
INSERT INTO media_deletions (object_key, delete_after)
SELECT unnest(sqlc.arg(object_keys)::text[]), sqlc.arg(delete_after)::timestamptz;

-- name: KeepMediaObjects :execrows
DELETE FROM media_deletions WHERE object_key = ANY(sqlc.arg(object_keys)::text[]);

-- name: ListDueMediaDeletions :many
SELECT object_key FROM media_deletions
WHERE delete_after <= now()
ORDER BY delete_after
LIMIT sqlc.arg(batch)
FOR UPDATE SKIP LOCKED;

-- name: ListUsedMediaURLs :many
SELECT i.url FROM product_images i WHERE i.url = ANY(sqlc.arg(urls)::text[])
UNION SELECT r.url FROM review_photos r WHERE r.url = ANY(sqlc.arg(urls)::text[])
UNION SELECT p.thumbnail FROM products p WHERE p.thumbnail = ANY(sqlc.arg(urls)::text[]);

-- name: AddReviewPhoto :exec
-- The review was created in the same transaction.
INSERT INTO review_photos (review_id, position, url, width, height, variants, storage_files)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: LockProductForImages :one
-- Every change of the images of a product takes this lock first.
SELECT id, slug, thumbnail FROM products WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) FOR UPDATE;

-- name: AdminProductExists :one
SELECT EXISTS (SELECT 1 FROM products WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id));

-- name: ListProductImages :many
SELECT i.id, i.url, i.alt_text, i.width, i.height, i.variants
FROM product_images i
JOIN products p ON p.id = i.product_id
WHERE i.product_id = sqlc.arg(product_id) AND p.tenant_id = sqlc.arg(tenant_id)
ORDER BY i.sort_order, i.id;

-- name: AddProductImage :one
INSERT INTO product_images (product_id, url, sort_order, alt_text, width, height, variants, storage_files)
VALUES (sqlc.arg(product_id), sqlc.arg(url), sqlc.arg(sort_order), sqlc.arg(alt_text), sqlc.arg(width), sqlc.arg(height),
        sqlc.arg(variants), sqlc.arg(storage_files))
RETURNING id;

-- name: SetProductImageText :exec
UPDATE product_images SET alt_text = sqlc.arg(alt_text) WHERE id = sqlc.arg(id) AND product_id = sqlc.arg(product_id);

-- name: SetProductImageOrder :exec
UPDATE product_images i
SET sort_order = o.position - 1
FROM unnest(sqlc.arg(image_ids)::uuid[]) WITH ORDINALITY AS o(image_id, position)
WHERE i.id = o.image_id AND i.product_id = sqlc.arg(product_id);

-- name: DeleteProductImage :exec
DELETE FROM product_images WHERE id = sqlc.arg(id) AND product_id = sqlc.arg(product_id);

-- name: SetProductThumbnail :exec
UPDATE products SET thumbnail = sqlc.narg(thumbnail), updated_at = now()
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id);
