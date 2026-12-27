-- Recommendations from what customers bought and looked at
-- (internal/recommendations, RECOMMENDATIONS_V2_ENABLED).

-- name: FindPublishedProduct :one
-- ref is the id or the slug of a product.
SELECT id
FROM products
WHERE tenant_id = sqlc.arg(tenant_id)
  AND status = 'published'
  AND (id = sqlc.narg(id)::uuid OR slug = sqlc.arg(ref)::text)
ORDER BY (id = sqlc.narg(id)::uuid) DESC NULLS LAST
LIMIT 1;

-- name: ListProductsBoughtWith :many
-- Published products from the same orders as the seeds, most orders first.
SELECT p.id, p.in_stock
FROM (
  SELECT ab.product_id_b AS product_id, ab.pair_count
  FROM order_product_pairs ab
  WHERE ab.tenant_id = sqlc.arg(tenant_id) AND ab.product_id_a = ANY(sqlc.arg(seeds)::uuid[])
  UNION ALL
  SELECT ba.product_id_a, ba.pair_count
  FROM order_product_pairs ba
  WHERE ba.tenant_id = sqlc.arg(tenant_id) AND ba.product_id_b = ANY(sqlc.arg(seeds)::uuid[])
) pair
JOIN products p ON p.id = pair.product_id AND p.tenant_id = sqlc.arg(tenant_id) AND p.status = 'published'
WHERE p.id <> ALL(sqlc.arg(seeds)::uuid[]) AND p.id <> ALL(sqlc.arg(exclude)::uuid[])
GROUP BY p.id
ORDER BY p.in_stock DESC, sum(pair.pair_count) DESC, p.id
LIMIT sqlc.arg(limit_value);

-- name: ListProductsViewedWith :many
-- Published products looked at by the same visitors as the seeds, most visitors first.
SELECT p.id, p.in_stock
FROM (
  SELECT ab.product_id_b AS product_id, ab.pair_count
  FROM product_view_pairs ab
  WHERE ab.tenant_id = sqlc.arg(tenant_id) AND ab.product_id_a = ANY(sqlc.arg(seeds)::uuid[])
  UNION ALL
  SELECT ba.product_id_a, ba.pair_count
  FROM product_view_pairs ba
  WHERE ba.tenant_id = sqlc.arg(tenant_id) AND ba.product_id_b = ANY(sqlc.arg(seeds)::uuid[])
) pair
JOIN products p ON p.id = pair.product_id AND p.tenant_id = sqlc.arg(tenant_id) AND p.status = 'published'
WHERE p.id <> ALL(sqlc.arg(seeds)::uuid[]) AND p.id <> ALL(sqlc.arg(exclude)::uuid[])
GROUP BY p.id
ORDER BY p.in_stock DESC, sum(pair.pair_count) DESC, p.id
LIMIT sqlc.arg(limit_value);

-- name: ListPopularProducts :many
-- Published products by units sold (internal/catalog/popularity.go), then the newest.
SELECT p.id, p.in_stock
FROM products p
LEFT JOIN product_sales s ON s.product_id = p.id AND s.tenant_id = p.tenant_id
WHERE p.tenant_id = sqlc.arg(tenant_id)
  AND p.status = 'published'
  AND p.id <> ALL(sqlc.arg(exclude)::uuid[])
ORDER BY p.in_stock DESC, COALESCE(s.units_sold, 0) DESC, p.created_at DESC, p.id
LIMIT sqlc.arg(limit_value);

-- name: ListRecommendedProducts :many
-- What the answers show of these products, in the given order.
SELECT p.id, p.title, p.slug, p.price, p.in_stock, p.thumbnail,
       COALESCE((SELECT avg(r.rating) FROM reviews r WHERE r.product_id = p.id AND r.tenant_id = p.tenant_id), 0)::float8 AS rating
FROM products p
WHERE p.tenant_id = sqlc.arg(tenant_id)
  AND p.id = ANY(sqlc.arg(ids)::uuid[])
  AND p.status = 'published'
ORDER BY array_position(sqlc.arg(ids)::uuid[], p.id);

-- name: RecordCustomerView :execrows
-- Stores nothing for an unknown product or without consent. The lock on the
-- preferences makes a customer who switches tracking off wait for this row, which
-- is then deleted with the others (DeleteUserProductViews).
INSERT INTO user_product_views (tenant_id, user_id, product_id)
SELECT p.tenant_id, c.user_id, p.id
FROM products p
JOIN user_privacy_preferences c ON c.user_id = sqlc.arg(user_id) AND c.analytics_tracking AND c.data_processing
WHERE p.id = sqlc.arg(product_id) AND p.tenant_id = sqlc.arg(tenant_id) AND p.status = 'published'
FOR SHARE OF c
ON CONFLICT (tenant_id, user_id, product_id)
DO UPDATE SET view_count = user_product_views.view_count + 1, last_viewed_at = now(), updated_at = now();

-- name: TrimCustomerViews :exec
-- Keeps the latest views of a customer in a store.
DELETE FROM user_product_views v
WHERE v.id IN (
  SELECT old.id FROM user_product_views old
  WHERE old.tenant_id = sqlc.arg(tenant_id) AND old.user_id = sqlc.arg(user_id)
  ORDER BY old.last_viewed_at DESC, old.id
  OFFSET sqlc.arg(keep));

-- name: RecordGuestView :execrows
-- Stores nothing for an unknown product.
INSERT INTO guest_product_views (tenant_id, visitor, product_id)
SELECT p.tenant_id, sqlc.arg(visitor), p.id
FROM products p
WHERE p.id = sqlc.arg(product_id) AND p.tenant_id = sqlc.arg(tenant_id) AND p.status = 'published'
ON CONFLICT (tenant_id, visitor, product_id) DO UPDATE SET viewed_at = now();

-- name: TrimGuestViews :exec
-- Keeps the latest views of a guest in a store.
DELETE FROM guest_product_views v
WHERE v.tenant_id = sqlc.arg(tenant_id) AND v.visitor = sqlc.arg(visitor)
  AND v.product_id IN (
    SELECT old.product_id FROM guest_product_views old
    WHERE old.tenant_id = sqlc.arg(tenant_id) AND old.visitor = sqlc.arg(visitor)
    ORDER BY old.viewed_at DESC, old.product_id
    OFFSET sqlc.arg(keep));

-- name: DeleteOldGuestViews :execrows
DELETE FROM guest_product_views WHERE viewed_at < sqlc.arg(before);

-- name: DeleteSurplusGuestViews :execrows
-- Keeps the latest rows of a store. A guest id is whatever the client sends, so
-- nothing else limits how many guests there are.
DELETE FROM guest_product_views v
WHERE v.tenant_id = sqlc.arg(tenant_id)
  AND v.viewed_at <= (
    SELECT g.viewed_at FROM guest_product_views g
    WHERE g.tenant_id = sqlc.arg(tenant_id)
    ORDER BY g.viewed_at DESC
    OFFSET sqlc.arg(keep) LIMIT 1);

-- name: DeleteOldCustomerViews :execrows
DELETE FROM user_product_views WHERE last_viewed_at < sqlc.arg(before);

-- name: ListProductIDsAfter :many
SELECT id FROM products
WHERE tenant_id = sqlc.arg(tenant_id) AND id > sqlc.arg(after)
ORDER BY id
LIMIT sqlc.arg(limit_value);

-- name: TryLockRecommendationPairs :one
-- Held until the transaction ends, so one run at a time works on a store.
SELECT pg_try_advisory_xact_lock(hashtextextended('recommendation_pairs:' || sqlc.arg(tenant_id)::uuid::text, 0)) AS locked;

-- name: RebuildOrderPairs :one
-- Counts, for the pairs whose first product is in products, the orders that hold
-- both. Only orders that count as sales (see product_sales.sql) made since then
-- count. Very large orders are left out: they say little and hold many pairs.
-- Rows that are right already are not written, and pairs without an order go.
-- EXCEPT always compares by hash. A join can turn quadratic when estimates are off.
WITH fresh AS (
  SELECT a.product_id AS product_id_a, b.product_id AS product_id_b, count(DISTINCT o.id)::int AS pair_count
  FROM order_items a
  JOIN orders o ON o.id = a.order_id
  JOIN order_items b ON b.order_id = a.order_id AND b.product_id > a.product_id
  JOIN products partner ON partner.id = b.product_id AND partner.tenant_id = o.tenant_id
  WHERE a.product_id = ANY(sqlc.arg(products)::uuid[])
    AND o.tenant_id = sqlc.arg(tenant_id)
    AND o.status IN ('PAID', 'PACKED', 'SHIPPED', 'OUT_FOR_DELIVERY', 'DELIVERED')
    AND o.created_at > sqlc.arg(since)
    AND (SELECT count(*) FROM order_items n WHERE n.order_id = o.id) <= sqlc.arg(max_items)::int
  GROUP BY a.product_id, b.product_id
), saved AS (
  INSERT INTO order_product_pairs (tenant_id, product_id_a, product_id_b, pair_count)
  SELECT sqlc.arg(tenant_id), changed.product_id_a, changed.product_id_b, changed.pair_count
  FROM (
    SELECT f.product_id_a, f.product_id_b, f.pair_count FROM fresh f
    EXCEPT
    SELECT have.product_id_a, have.product_id_b, have.pair_count FROM order_product_pairs have
    WHERE have.tenant_id = sqlc.arg(tenant_id) AND have.product_id_a = ANY(sqlc.arg(products)::uuid[])
  ) changed
  ORDER BY changed.product_id_a, changed.product_id_b
  ON CONFLICT (tenant_id, product_id_a, product_id_b) WHERE product_id_a < product_id_b
  DO UPDATE SET pair_count = EXCLUDED.pair_count, updated_at = now()
  RETURNING 1
), gone AS (
  DELETE FROM order_product_pairs p
  USING (
    SELECT have.product_id_a, have.product_id_b FROM order_product_pairs have
    WHERE have.tenant_id = sqlc.arg(tenant_id) AND have.product_id_a = ANY(sqlc.arg(products)::uuid[])
    EXCEPT
    SELECT f.product_id_a, f.product_id_b FROM fresh f
  ) old
  WHERE p.tenant_id = sqlc.arg(tenant_id) AND p.product_id_a = old.product_id_a AND p.product_id_b = old.product_id_b
  RETURNING 1
)
SELECT (SELECT count(*) FROM saved)::int AS saved, (SELECT count(*) FROM gone)::int AS deleted;

-- name: RebuildViewPairs :one
-- Like RebuildOrderPairs, for the visitors who looked at both products. A pair needs
-- min_visitors, so it does not show what one person looked at. A customer counts
-- only with consent.
WITH fresh AS (
  SELECT seen.product_id_a, seen.product_id_b, count(*)::int AS pair_count
  FROM (
    SELECT ga.product_id AS product_id_a, gb.product_id AS product_id_b
    FROM guest_product_views ga
    JOIN guest_product_views gb ON gb.tenant_id = ga.tenant_id AND gb.visitor = ga.visitor AND gb.product_id > ga.product_id
    WHERE ga.tenant_id = sqlc.arg(tenant_id) AND ga.product_id = ANY(sqlc.arg(products)::uuid[])
      AND ga.viewed_at > sqlc.arg(since) AND gb.viewed_at > sqlc.arg(since)
    UNION ALL
    SELECT ua.product_id, ub.product_id
    FROM user_product_views ua
    JOIN user_product_views ub ON ub.tenant_id = ua.tenant_id AND ub.user_id = ua.user_id AND ub.product_id > ua.product_id
    JOIN user_privacy_preferences c ON c.user_id = ua.user_id AND c.analytics_tracking AND c.data_processing
    WHERE ua.tenant_id = sqlc.arg(tenant_id) AND ua.product_id = ANY(sqlc.arg(products)::uuid[])
      AND ua.last_viewed_at > sqlc.arg(since) AND ub.last_viewed_at > sqlc.arg(since)
  ) seen
  GROUP BY seen.product_id_a, seen.product_id_b
  HAVING count(*) >= sqlc.arg(min_visitors)::int
), saved AS (
  INSERT INTO product_view_pairs (tenant_id, product_id_a, product_id_b, pair_count)
  SELECT sqlc.arg(tenant_id), changed.product_id_a, changed.product_id_b, changed.pair_count
  FROM (
    SELECT f.product_id_a, f.product_id_b, f.pair_count FROM fresh f
    EXCEPT
    SELECT have.product_id_a, have.product_id_b, have.pair_count FROM product_view_pairs have
    WHERE have.tenant_id = sqlc.arg(tenant_id) AND have.product_id_a = ANY(sqlc.arg(products)::uuid[])
  ) changed
  ORDER BY changed.product_id_a, changed.product_id_b
  ON CONFLICT (tenant_id, product_id_a, product_id_b)
  DO UPDATE SET pair_count = EXCLUDED.pair_count, updated_at = now()
  RETURNING 1
), gone AS (
  DELETE FROM product_view_pairs p
  USING (
    SELECT have.product_id_a, have.product_id_b FROM product_view_pairs have
    WHERE have.tenant_id = sqlc.arg(tenant_id) AND have.product_id_a = ANY(sqlc.arg(products)::uuid[])
    EXCEPT
    SELECT f.product_id_a, f.product_id_b FROM fresh f
  ) old
  WHERE p.tenant_id = sqlc.arg(tenant_id) AND p.product_id_a = old.product_id_a AND p.product_id_b = old.product_id_b
  RETURNING 1
)
SELECT (SELECT count(*) FROM saved)::int AS saved, (SELECT count(*) FROM gone)::int AS deleted;
