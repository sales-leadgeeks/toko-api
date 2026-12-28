-- name: ListSavedSearches :many
SELECT *
FROM saved_searches
WHERE user_id = sqlc.arg(user_id) AND tenant_id = sqlc.arg(tenant_id)
ORDER BY created_at DESC, id;

-- name: CreateSavedSearch :one
-- No row means the customer is at the limit.
INSERT INTO saved_searches (tenant_id, user_id, name, filters, alert_enabled)
SELECT sqlc.arg(tenant_id), sqlc.arg(user_id), sqlc.arg(name), sqlc.arg(filters), sqlc.arg(alert_enabled)
WHERE (SELECT count(*) FROM saved_searches s
       WHERE s.user_id = sqlc.arg(user_id) AND s.tenant_id = sqlc.arg(tenant_id)) < sqlc.arg(max_per_user)::int
RETURNING *;

-- name: DeleteSavedSearch :execrows
DELETE FROM saved_searches
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND tenant_id = sqlc.arg(tenant_id);

-- name: SetSavedSearchAlert :one
-- Switching an alert on starts looking from now.
UPDATE saved_searches
SET alert_checked_at = CASE WHEN sqlc.arg(enabled)::boolean AND NOT alert_enabled THEN now() ELSE alert_checked_at END,
    alert_enabled = sqlc.arg(enabled)::boolean
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND tenant_id = sqlc.arg(tenant_id)
RETURNING *;

-- name: ListSavedSearchesDueForAlert :many
SELECT s.id
FROM saved_searches s
JOIN tenants t ON t.id = s.tenant_id AND t.status = 'active'
JOIN tenant_memberships m ON m.tenant_id = s.tenant_id AND m.user_id = s.user_id AND m.status = 'ACTIVE'
WHERE s.alert_enabled
  AND s.alert_checked_at < sqlc.arg(checked_before)
  AND (s.alert_notified_at IS NULL OR s.alert_notified_at < sqlc.arg(notified_before))
ORDER BY s.alert_checked_at, s.id
LIMIT sqlc.arg(batch_size);

-- name: LockSavedSearchForAlert :one
SELECT *
FROM saved_searches
WHERE id = $1 AND alert_enabled
FOR UPDATE SKIP LOCKED;

-- name: MarkSavedSearchChecked :exec
UPDATE saved_searches
SET alert_checked_at = sqlc.arg(checked_at),
    alert_notified_at = CASE WHEN sqlc.arg(notified)::boolean THEN sqlc.arg(checked_at) ELSE alert_notified_at END
WHERE id = sqlc.arg(id);

-- name: MatchNewProducts :many
-- Products that became visible in (since, until] and match a saved search. total
-- counts all of them, also beyond the limit.
SELECT p.id, p.title, p.slug, count(*) OVER () AS total
FROM products p
LEFT JOIN brands b ON b.id = p.brand_id AND b.tenant_id = p.tenant_id
LEFT JOIN categories c ON c.id = p.category_id AND c.tenant_id = p.tenant_id
WHERE p.tenant_id = sqlc.arg(tenant_id)
  AND p.status = 'published'
  AND COALESCE(p.first_published_at, p.created_at) > sqlc.arg(since)
  AND COALESCE(p.first_published_at, p.created_at) <= sqlc.arg(until)
  AND (sqlc.narg(q)::text IS NULL OR p.search_vector_simple @@ websearch_to_tsquery('simple', sqlc.narg(q)::text))
  AND (COALESCE(cardinality(sqlc.arg(categories)::text[]), 0) = 0 OR c.slug = ANY(sqlc.arg(categories)::text[]))
  AND (COALESCE(cardinality(sqlc.arg(brands)::text[]), 0) = 0 OR b.slug = ANY(sqlc.arg(brands)::text[]))
  AND (sqlc.narg(min_price)::bigint IS NULL OR p.price >= sqlc.narg(min_price)::bigint)
  AND (sqlc.narg(max_price)::bigint IS NULL OR p.price <= sqlc.narg(max_price)::bigint)
  AND (NOT sqlc.arg(in_stock_only)::boolean OR p.in_stock)
ORDER BY COALESCE(p.first_published_at, p.created_at) DESC, p.id
LIMIT sqlc.arg(limit_value);

-- name: QueryMatchesProduct :one
SELECT EXISTS (
  SELECT 1 FROM products
  WHERE tenant_id = sqlc.arg(tenant_id)
    AND status = 'published'
    -- Every word has to be there: with "or" and "-" any text would match.
    AND search_vector_simple @@ plainto_tsquery('simple', sqlc.arg(q)::text)
);

-- name: RecordSearchHistory :exec
INSERT INTO search_history (tenant_id, user_id, query)
VALUES ($1, $2, $3)
ON CONFLICT (user_id, tenant_id, query) DO UPDATE SET searched_at = now();

-- name: ListSearchHistory :many
SELECT query
FROM search_history
WHERE user_id = sqlc.arg(user_id) AND tenant_id = sqlc.arg(tenant_id)
ORDER BY searched_at DESC, query
LIMIT sqlc.arg(limit_value);

-- name: ClearSearchHistory :exec
DELETE FROM search_history
WHERE user_id = sqlc.arg(user_id) AND tenant_id = sqlc.arg(tenant_id);

-- name: RecordSearchQuery :exec
INSERT INTO search_query_visitors (tenant_id, query, visitor)
VALUES ($1, $2, $3)
ON CONFLICT (tenant_id, query, visitor)
DO UPDATE SET searches = search_query_visitors.searches + 1, searched_at = now();

-- name: ListPopularQueries :many
-- Queries that start with like_prefix (an escaped LIKE pattern) and were made by
-- enough different visitors, most visitors first.
SELECT query, sum(searches)::bigint AS searches
FROM search_query_visitors
WHERE tenant_id = sqlc.arg(tenant_id)
  AND query LIKE sqlc.arg(like_prefix)::text
  AND searched_at > sqlc.arg(since)
GROUP BY query
HAVING count(*) >= sqlc.arg(min_visitors)::int
ORDER BY count(*) DESC, query
LIMIT sqlc.arg(limit_value);

-- name: PruneSearchQueries :execrows
DELETE FROM search_query_visitors WHERE searched_at < sqlc.arg(before);

-- name: PruneSearchHistory :execrows
DELETE FROM search_history WHERE searched_at < sqlc.arg(before);

-- name: SuggestCategories :many
SELECT c.slug, c.name, count(p.id) AS products
FROM categories c
JOIN products p ON p.category_id = c.id AND p.tenant_id = c.tenant_id AND p.status = 'published'
WHERE c.tenant_id = sqlc.arg(tenant_id)
  AND c.name ILIKE sqlc.arg(like_pattern)::text
GROUP BY c.id
ORDER BY count(p.id) DESC, c.name
LIMIT sqlc.arg(limit_value);

-- name: SuggestBrands :many
SELECT b.slug, b.name, count(p.id) AS products
FROM brands b
JOIN products p ON p.brand_id = b.id AND p.tenant_id = b.tenant_id AND p.status = 'published'
WHERE b.tenant_id = sqlc.arg(tenant_id)
  AND b.name ILIKE sqlc.arg(like_pattern)::text
GROUP BY b.id
ORDER BY count(p.id) DESC, b.name
LIMIT sqlc.arg(limit_value);

-- name: SuggestProducts :many
-- Titles that start with the text first, then by units sold.
SELECT p.slug, p.title, COALESCE(p.thumbnail, '')::text AS thumbnail
FROM products p
LEFT JOIN product_sales ps ON ps.product_id = p.id AND ps.tenant_id = p.tenant_id
WHERE p.tenant_id = sqlc.arg(tenant_id)
  AND p.status = 'published'
  AND p.title ILIKE sqlc.arg(like_pattern)::text
ORDER BY (p.title ILIKE sqlc.arg(like_prefix)::text) DESC, COALESCE(ps.units_sold, 0) DESC, p.title, p.id
LIMIT sqlc.arg(limit_value);

-- name: RefreshProductSearchTerms :execrows
-- Writes the search text of products saved before migration 000086. The row trigger
-- computes it and sets search_version.
UPDATE products SET search_version = 0
WHERE id IN (SELECT old.id FROM products old WHERE old.search_version IS NULL ORDER BY old.id LIMIT sqlc.arg(batch) FOR UPDATE SKIP LOCKED);

-- name: GetSavedSearchFilters :one
SELECT filters FROM saved_searches WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND tenant_id = sqlc.arg(tenant_id);
