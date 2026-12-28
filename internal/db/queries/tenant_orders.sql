-- name: GetOrderByTenant :one
SELECT id,
       user_id,
       status,
       created_at
FROM orders
WHERE tenant_id = sqlc.arg(tenant_id)
  AND id = sqlc.arg(id)
LIMIT 1;
