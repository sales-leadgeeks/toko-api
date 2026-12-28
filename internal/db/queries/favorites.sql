-- name: AddFavorite :exec
INSERT INTO favorites (user_id, product_id, tenant_id)
VALUES ($1, $2, $3)
ON CONFLICT (user_id, product_id) DO NOTHING;

-- name: RemoveFavorite :exec
DELETE FROM favorites
WHERE user_id = $1 AND product_id = $2 AND tenant_id = $3;

-- name: ListFavorites :many
SELECT f.product_id, f.created_at, p.title as product_name, p.slug as product_slug, p.price, COALESCE(p.thumbnail, '')::text as image_url
FROM favorites f
JOIN products p ON p.id = f.product_id AND p.tenant_id = f.tenant_id
WHERE f.user_id = $1 AND f.tenant_id = $2
  AND p.status = 'published'
ORDER BY f.created_at DESC
LIMIT 1000;

-- name: CheckFavorite :one
SELECT 1 
FROM favorites 
WHERE user_id = $1 AND product_id = $2 AND tenant_id = $3
LIMIT 1;
