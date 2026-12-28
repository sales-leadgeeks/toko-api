-- name: GetUserProductViews :many
SELECT product_id, view_count, last_viewed_at
FROM user_product_views
WHERE tenant_id = $1 AND user_id = $2
ORDER BY last_viewed_at DESC
LIMIT $3;

-- name: GetFrequentlyBoughtTogether :many
SELECT 
    opp.product_id_a,
    opp.product_id_b,
    opp.pair_count,
    p.id,
    p.title,
    p.slug,
    p.price,
    p.compare_at,
    p.in_stock,
    p.thumbnail,
    p.badges,
    p.created_at,
    c.id AS category_id,
    c.name AS category_name,
    b.id AS brand_id,
    b.name AS brand_name,
    COALESCE(pr.average, 0)::float8 AS rating,
    COALESCE(pr.reviews, 0)::int AS review_count,
    (SELECT LEAST(COALESCE(SUM(stock), 0), 2147483647) FROM product_variants WHERE product_id = p.id)::int AS total_stock
FROM order_product_pairs opp
JOIN products p ON (
    (opp.product_id_a = $2 AND p.id = opp.product_id_b) OR
    (opp.product_id_b = $2 AND p.id = opp.product_id_a)
) AND p.tenant_id = opp.tenant_id
LEFT JOIN brands b ON b.id = p.brand_id AND b.tenant_id = p.tenant_id
LEFT JOIN categories c ON c.id = p.category_id AND c.tenant_id = p.tenant_id
LEFT JOIN product_ratings pr ON pr.product_id = p.id
WHERE opp.tenant_id = $1
  AND (opp.product_id_a = $2 OR opp.product_id_b = $2)
  AND p.in_stock = true
  AND p.status = 'published'
ORDER BY opp.pair_count DESC, rating DESC
LIMIT $3;

-- name: GetCustomersAlsoViewed :many
SELECT 
    upv.product_id,
    p.id,
    p.title,
    p.slug,
    p.price,
    p.compare_at,
    p.in_stock,
    p.thumbnail,
    p.badges,
    p.created_at,
    c.id AS category_id,
    c.name AS category_name,
    b.id AS brand_id,
    b.name AS brand_name,
    COALESCE(pr.average, 0)::float8 AS rating,
    COALESCE(pr.reviews, 0)::int AS review_count,
    (SELECT LEAST(COALESCE(SUM(stock), 0), 2147483647) FROM product_variants WHERE product_id = p.id)::int AS total_stock
FROM user_product_views upv
JOIN products p ON p.id = upv.product_id AND p.tenant_id = upv.tenant_id
LEFT JOIN brands b ON b.id = p.brand_id AND b.tenant_id = p.tenant_id
LEFT JOIN categories c ON c.id = p.category_id AND c.tenant_id = p.tenant_id
LEFT JOIN product_ratings pr ON pr.product_id = p.id
WHERE upv.tenant_id = $1
  AND upv.user_id IN (
      SELECT DISTINCT uv2.user_id
      FROM user_product_views uv2
      WHERE uv2.tenant_id = $1 AND uv2.product_id = $2
  )
  AND upv.product_id != $2
  AND p.in_stock = true
  AND p.status = 'published'
GROUP BY upv.product_id, p.id, p.title, p.slug, p.price, p.compare_at, p.in_stock, p.thumbnail, p.badges, p.created_at, c.id, c.name, b.id, b.name, pr.average, pr.reviews
ORDER BY COUNT(DISTINCT upv.user_id) DESC, rating DESC
LIMIT $3;

-- name: GetPersonalizedRecommendations :many
-- The products are picked first; what is shown of them is read for the picked ones only.
WITH user_views AS (
    SELECT upv.product_id, upv.view_count
    FROM user_product_views upv
    WHERE upv.tenant_id = $1 AND upv.user_id = $2
    ORDER BY upv.view_count DESC, upv.last_viewed_at DESC
    LIMIT 50
),
user_categories AS (
    SELECT DISTINCT p.category_id
    FROM user_product_views upv
    JOIN products p ON p.id = upv.product_id AND p.tenant_id = upv.tenant_id
    WHERE upv.tenant_id = $1 AND upv.user_id = $2 AND p.category_id IS NOT NULL
    LIMIT 10
),
user_brands AS (
    SELECT DISTINCT p.brand_id
    FROM user_product_views upv
    JOIN products p ON p.id = upv.product_id AND p.tenant_id = upv.tenant_id
    WHERE upv.tenant_id = $1 AND upv.user_id = $2 AND p.brand_id IS NOT NULL
    LIMIT 10
),
viewed_products AS (
    SELECT upv3.product_id FROM user_product_views upv3 WHERE upv3.tenant_id = $1 AND upv3.user_id = $2
),
category_picks AS (
    SELECT p.id, 2.0 AS score
    FROM products p
    LEFT JOIN product_ratings pr ON pr.product_id = p.id
    WHERE p.tenant_id = $1 AND p.in_stock = true AND p.status = 'published'
      AND p.id NOT IN (SELECT product_id FROM viewed_products)
      AND p.category_id IN (SELECT category_id FROM user_categories)
    ORDER BY COALESCE(pr.average, 0) DESC, p.created_at DESC
    LIMIT $3
),
brand_picks AS (
    SELECT p.id, 1.5 AS score
    FROM products p
    LEFT JOIN product_ratings pr ON pr.product_id = p.id
    WHERE p.tenant_id = $1 AND p.in_stock = true AND p.status = 'published'
      AND p.id NOT IN (SELECT product_id FROM viewed_products)
      AND p.brand_id IN (SELECT brand_id FROM user_brands)
      AND p.id NOT IN (SELECT id FROM category_picks)
    ORDER BY COALESCE(pr.average, 0) DESC, p.created_at DESC
    LIMIT $3
),
trending_picks AS (
    SELECT p.id, 1.0 AS score
    FROM products p
    LEFT JOIN product_ratings pr ON pr.product_id = p.id
    WHERE p.tenant_id = $1 AND p.in_stock = true AND p.status = 'published'
      AND p.id NOT IN (SELECT product_id FROM viewed_products)
      AND p.id NOT IN (SELECT id FROM category_picks UNION ALL SELECT id FROM brand_picks)
    ORDER BY COALESCE(pr.average, 0) DESC, p.created_at DESC
    LIMIT $3
)
SELECT p.id, p.title, p.slug, p.price, p.compare_at, p.in_stock, p.thumbnail, p.badges, p.created_at,
       c.id AS category_id, c.name AS category_name, b.id AS brand_id, b.name AS brand_name,
       COALESCE(pr.average, 0)::float8 AS rating,
       COALESCE(pr.reviews, 0)::int AS review_count,
       (SELECT LEAST(COALESCE(SUM(stock), 0), 2147483647) FROM product_variants WHERE product_id = p.id)::int AS total_stock,
       picked.score
FROM (SELECT * FROM category_picks UNION ALL SELECT * FROM brand_picks UNION ALL SELECT * FROM trending_picks) picked
JOIN products p ON p.id = picked.id
LEFT JOIN brands b ON b.id = p.brand_id AND b.tenant_id = p.tenant_id
LEFT JOIN categories c ON c.id = p.category_id AND c.tenant_id = p.tenant_id
LEFT JOIN product_ratings pr ON pr.product_id = p.id
ORDER BY picked.score DESC, rating DESC, p.created_at DESC
LIMIT $3;

-- name: GetTrendingProducts :many
WITH best AS (
  SELECT p.id, COALESCE(pr.average, 0)::float8 AS rating, COALESCE(pr.reviews, 0)::int AS review_count
  FROM products p
  LEFT JOIN product_ratings pr ON pr.product_id = p.id
  WHERE p.tenant_id = sqlc.arg(tenant_id) AND p.in_stock = true AND p.status = 'published'
  ORDER BY rating DESC, p.created_at DESC
  LIMIT sqlc.arg(limit_value)
)
SELECT p.id, p.title, p.slug, p.price, p.compare_at, p.in_stock, p.thumbnail, p.badges, p.created_at,
       c.id AS category_id, c.name AS category_name, b.id AS brand_id, b.name AS brand_name,
       best.rating, best.review_count,
       (SELECT LEAST(COALESCE(SUM(stock), 0), 2147483647) FROM product_variants WHERE product_id = p.id)::int AS total_stock
FROM best
JOIN products p ON p.id = best.id
LEFT JOIN brands b ON b.id = p.brand_id AND b.tenant_id = p.tenant_id
LEFT JOIN categories c ON c.id = p.category_id AND c.tenant_id = p.tenant_id
ORDER BY best.rating DESC, p.created_at DESC;
