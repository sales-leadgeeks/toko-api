SET LOCAL lock_timeout = '5s';
-- Uploaded images. storage_files are the object keys of an image in the media
-- storage; it is empty for an image that lives elsewhere (only url is known).
ALTER TABLE product_images
  ADD COLUMN IF NOT EXISTS alt_text text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS width integer,
  ADD COLUMN IF NOT EXISTS height integer,
  ADD COLUMN IF NOT EXISTS variants jsonb NOT NULL DEFAULT '{}',
  ADD COLUMN IF NOT EXISTS storage_files text[] NOT NULL DEFAULT '{}';

CREATE TABLE IF NOT EXISTS review_photos (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id uuid NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  position integer NOT NULL,
  url text NOT NULL,
  width integer NOT NULL,
  height integer NOT NULL,
  variants jsonb NOT NULL DEFAULT '{}',
  storage_files text[] NOT NULL DEFAULT '{}',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_review_photos_review ON review_photos (review_id, position);

-- Objects to delete from the media storage. An upload is listed before it starts
-- and taken off when its row is saved, so an interrupted upload leaves nothing
-- behind. Deleting a row, also through its product or account, lists its objects.
CREATE TABLE IF NOT EXISTS media_deletions (
  object_key text PRIMARY KEY,
  delete_after timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_media_deletions_due ON media_deletions (delete_after);

CREATE OR REPLACE FUNCTION enqueue_media_deletion() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  INSERT INTO media_deletions (object_key)
  SELECT unnest(OLD.storage_files)
  ON CONFLICT (object_key) DO NOTHING;
  RETURN NULL;
END $$;
DROP TRIGGER IF EXISTS trg_product_images_media ON product_images;
CREATE TRIGGER trg_product_images_media AFTER DELETE ON product_images
  FOR EACH ROW WHEN (OLD.storage_files <> '{}') EXECUTE FUNCTION enqueue_media_deletion();
DROP TRIGGER IF EXISTS trg_review_photos_media ON review_photos;
CREATE TRIGGER trg_review_photos_media AFTER DELETE ON review_photos
  FOR EACH ROW WHEN (OLD.storage_files <> '{}') EXECUTE FUNCTION enqueue_media_deletion();
