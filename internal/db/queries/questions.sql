-- Every statement is scoped to the tenant and the product. Votes belong to a
-- question, so they are only changed after LockQuestion found it.

-- name: CreateQuestion :one
INSERT INTO product_questions (product_id, user_id, question, tenant_id)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: ListProductQuestions :many
SELECT q.*,
       EXISTS (
         SELECT 1 FROM question_votes v
         WHERE v.question_id = q.id AND v.user_id = sqlc.narg(viewer_id)::uuid
       ) AS voted
FROM product_questions q
WHERE q.product_id = sqlc.arg(product_id)
  AND q.tenant_id = sqlc.arg(tenant_id)
ORDER BY CASE WHEN sqlc.arg(sort)::text = 'popular' THEN q.helpful_count END DESC,
         CASE WHEN sqlc.arg(sort)::text = 'unanswered' AND q.answer IS NULL THEN 0 ELSE 1 END,
         q.created_at DESC, q.id
LIMIT sqlc.arg(limit_value) OFFSET sqlc.arg(offset_value);

-- name: CountProductQuestions :one
SELECT count(*)
FROM product_questions
WHERE product_id = sqlc.arg(product_id)
  AND tenant_id = sqlc.arg(tenant_id);

-- name: AnswerQuestion :one
UPDATE product_questions q
SET answer = sqlc.arg(answer)::text,
    answered_by = sqlc.arg(answered_by),
    answered_at = now(),
    updated_at = now()
WHERE q.id = sqlc.arg(id)
  AND q.product_id = sqlc.arg(product_id)
  AND q.tenant_id = sqlc.arg(tenant_id)
RETURNING q.*,
  EXISTS (SELECT 1 FROM question_votes v WHERE v.question_id = q.id AND v.user_id = sqlc.arg(answered_by)) AS voted;

-- name: LockQuestion :one
SELECT id
FROM product_questions
WHERE id = sqlc.arg(id)
  AND product_id = sqlc.arg(product_id)
  AND tenant_id = sqlc.arg(tenant_id)
FOR UPDATE;

-- name: VoteQuestion :exec
INSERT INTO question_votes (question_id, user_id)
VALUES ($1, $2)
ON CONFLICT (question_id, user_id) DO NOTHING;

-- name: UnvoteQuestion :exec
DELETE FROM question_votes
WHERE question_id = $1 AND user_id = $2;

-- name: RecountQuestionVotes :one
UPDATE product_questions q
SET helpful_count = (SELECT count(*) FROM question_votes v WHERE v.question_id = q.id)
WHERE q.id = $1
RETURNING q.helpful_count;

-- name: AdminDeleteQuestion :one
DELETE FROM product_questions WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id)
RETURNING product_id;
