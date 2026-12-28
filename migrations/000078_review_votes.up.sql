SET LOCAL lock_timeout = '5s';
-- One "helpful" vote per customer and review. helpful_count is the number of its
-- votes, kept on the review so that lists can sort by it. The default is a
-- constant, so reviews is not rewritten, and the previous binary never names it.
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS helpful_count integer NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS review_votes (
  review_id uuid NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (review_id, user_id)
);
CREATE INDEX IF NOT EXISTS idx_review_votes_user ON review_votes (user_id);
