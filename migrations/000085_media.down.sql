SET LOCAL lock_timeout = '5s';
DROP TRIGGER IF EXISTS trg_review_photos_media ON review_photos;
DROP TRIGGER IF EXISTS trg_product_images_media ON product_images;
DROP FUNCTION IF EXISTS enqueue_media_deletion();
DROP TABLE IF EXISTS media_deletions;
DROP TABLE IF EXISTS review_photos;
ALTER TABLE product_images
  DROP COLUMN IF EXISTS storage_files,
  DROP COLUMN IF EXISTS variants,
  DROP COLUMN IF EXISTS height,
  DROP COLUMN IF EXISTS width,
  DROP COLUMN IF EXISTS alt_text;
