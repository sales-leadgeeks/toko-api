-- Low-stock alerts for staff. A store switches them on with its setting
-- inventory.lowStockAlerts; the threshold is that of catalog.EffectiveThreshold.

-- name: ListStoresWithLowStockAlerts :many
SELECT t.id, s.value AS settings
FROM tenants t
JOIN tenant_settings s ON s.tenant_id = t.id AND s.key = 'inventory'
WHERE t.status = 'active' AND s.value -> 'lowStockAlerts' = 'true'::jsonb
ORDER BY t.id;

-- name: ForgetRestockedVariants :execrows
-- The next fall of these variants is reported again.
DELETE FROM low_stock_alerts a
USING product_variants v, products p
WHERE a.tenant_id = sqlc.arg(tenant_id)
  AND v.id = a.variant_id
  AND p.id = v.product_id
  AND v.stock > COALESCE(p.low_stock_threshold, sqlc.arg(default_threshold)::int);

-- name: ClaimLowStockVariants :many
-- Remembers the published variants that are low and were not reported yet.
WITH claimed AS (
  INSERT INTO low_stock_alerts (variant_id, tenant_id, stock)
  SELECT v.id, p.tenant_id, v.stock
  FROM products p
  JOIN product_variants v ON v.product_id = p.id
  WHERE p.tenant_id = sqlc.arg(tenant_id)
    AND p.status = 'published'
    AND v.stock <= COALESCE(p.low_stock_threshold, sqlc.arg(default_threshold)::int)
  ON CONFLICT (variant_id) DO NOTHING
  RETURNING variant_id, stock
)
SELECT c.variant_id, c.stock, v.sku, p.id AS product_id, p.title,
       COALESCE(p.low_stock_threshold, sqlc.arg(default_threshold)::int)::int AS threshold
FROM claimed c
JOIN product_variants v ON v.id = c.variant_id
JOIN products p ON p.id = v.product_id
ORDER BY c.stock, p.title, v.sku;

-- name: NotifyStaff :execrows
-- One notification for every active member of the store with one of the roles.
INSERT INTO notifications (user_id, tenant_id, type, title, body, data)
SELECT m.user_id, m.tenant_id, sqlc.arg(type), sqlc.arg(title), sqlc.arg(body), sqlc.arg(data)
FROM tenant_memberships m
WHERE m.tenant_id = sqlc.arg(tenant_id) AND m.status = 'ACTIVE' AND m.role = ANY(sqlc.arg(roles)::text[]);
