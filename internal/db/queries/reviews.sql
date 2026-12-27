-- name: CreateReview :one
INSERT INTO reviews (product_id, user_id, rating, comment, tenant_id)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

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
