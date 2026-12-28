-- name: CreateReview :one
INSERT INTO reviews (product_id, user_id, rating, comment, tenant_id)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: HasReviewed :one
SELECT EXISTS (SELECT 1 FROM reviews WHERE product_id = $1 AND user_id = $2 AND tenant_id = $3);

-- name: ListProductReviews :many
SELECT r.*,
       EXISTS (
         SELECT 1 FROM review_votes v
         WHERE v.review_id = r.id AND v.user_id = sqlc.narg(viewer_id)::uuid
       ) AS voted,
       (SELECT COALESCE(array_agg(p.url ORDER BY p.position), '{}')::text[] FROM review_photos p WHERE p.review_id = r.id) AS photos
FROM reviews r
WHERE r.product_id = sqlc.arg(product_id)
  AND r.tenant_id = sqlc.arg(tenant_id)
ORDER BY CASE WHEN sqlc.arg(sort)::text = 'rating' THEN r.rating END DESC,
         CASE WHEN sqlc.arg(sort)::text = 'helpful' THEN r.helpful_count END DESC,
         r.created_at DESC, r.id
LIMIT sqlc.arg(limit_value) OFFSET sqlc.arg(offset_value);

-- name: GetReviewStats :one
SELECT 
    COUNT(*) as total_reviews,
    COALESCE(AVG(rating), 0)::float8 as average_rating,
    COUNT(*) FILTER (WHERE rating = 5) as count_5_star,
    COUNT(*) FILTER (WHERE rating = 4) as count_4_star,
    COUNT(*) FILTER (WHERE rating = 3) as count_3_star,
    COUNT(*) FILTER (WHERE rating = 2) as count_2_star,
    COUNT(*) FILTER (WHERE rating = 1) as count_1_star
FROM reviews
WHERE product_id = $1 AND tenant_id = $2;

-- name: DeleteReviewByUser :execrows
DELETE FROM reviews
WHERE product_id = sqlc.arg(product_id) AND user_id = sqlc.arg(user_id) AND tenant_id = sqlc.arg(tenant_id);

-- name: LockReview :one
SELECT user_id
FROM reviews
WHERE id = sqlc.arg(id)
  AND tenant_id = sqlc.arg(tenant_id)
FOR UPDATE;

-- name: VoteReview :exec
INSERT INTO review_votes (review_id, user_id)
VALUES ($1, $2)
ON CONFLICT (review_id, user_id) DO NOTHING;

-- name: UnvoteReview :exec
DELETE FROM review_votes
WHERE review_id = $1 AND user_id = $2;

-- name: RecountReviewVotes :one
UPDATE reviews r
SET helpful_count = (SELECT count(*) FROM review_votes v WHERE v.review_id = r.id)
WHERE r.id = $1
RETURNING r.helpful_count;

-- name: AdminListReviews :many
SELECT r.id, r.rating, r.comment, r.helpful_count, r.created_at,
       p.id AS product_id, p.title AS product_title, p.slug AS product_slug,
       u.id AS user_id, u.name AS user_name,
       (SELECT COALESCE(array_agg(f.url ORDER BY f.position), '{}')::text[] FROM review_photos f WHERE f.review_id = r.id) AS photos
FROM reviews r
JOIN products p ON p.id = r.product_id
JOIN users u ON u.id = r.user_id
WHERE r.tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(product_id)::uuid IS NULL OR r.product_id = sqlc.narg(product_id))
  AND (sqlc.narg(rating)::int IS NULL OR r.rating = sqlc.narg(rating))
  AND (NOT sqlc.arg(with_photos)::boolean OR EXISTS (SELECT 1 FROM review_photos f WHERE f.review_id = r.id))
ORDER BY r.created_at DESC, r.id
LIMIT sqlc.arg(limit_value) OFFSET sqlc.arg(offset_value);

-- name: AdminCountReviews :one
SELECT count(*) FROM reviews r
WHERE r.tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(product_id)::uuid IS NULL OR r.product_id = sqlc.narg(product_id))
  AND (sqlc.narg(rating)::int IS NULL OR r.rating = sqlc.narg(rating))
  AND (NOT sqlc.arg(with_photos)::boolean OR EXISTS (SELECT 1 FROM review_photos f WHERE f.review_id = r.id));

-- name: AdminDeleteReview :one
DELETE FROM reviews WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id)
RETURNING product_id;
