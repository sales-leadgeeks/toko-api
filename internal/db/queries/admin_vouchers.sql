-- Tenant-scoped voucher writes for the admin API (moved from voucher_rules.sql).

-- name: CreateVoucher :one
INSERT INTO vouchers (code, value, kind, percent_bps, min_spend, usage_limit, valid_from, valid_to, product_ids, category_ids, brand_ids, combinable, priority, per_user_limit, tenant_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
RETURNING *;

-- name: UpdateVoucher :one
-- The lists stay unless they are sent: a form that does not show them must not turn a
-- voucher for some products into one for all.
UPDATE vouchers
SET value = $2,
    kind = $3,
    percent_bps = $4,
    min_spend = $5,
    usage_limit = $6,
    valid_from = $7,
    valid_to = $8,
    product_ids = CASE WHEN sqlc.arg(set_products)::boolean THEN $9 ELSE product_ids END,
    category_ids = CASE WHEN sqlc.arg(set_categories)::boolean THEN $10 ELSE category_ids END,
    brand_ids = CASE WHEN sqlc.arg(set_brands)::boolean THEN $11 ELSE brand_ids END,
    combinable = $12,
    priority = $13,
    per_user_limit = $14,
    updated_at = now()
WHERE code = $1
  AND tenant_id = $15
RETURNING *;

-- name: AdminVoucherExistsForTenant :one
SELECT EXISTS(
  SELECT 1 FROM vouchers
  WHERE tenant_id = sqlc.arg(tenant_id)
    AND code = sqlc.arg(code)
);
