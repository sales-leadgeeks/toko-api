# ADR-017: Images are uploaded through the API to S3-compatible storage

**Status:** Accepted
**Date:** 2026-12

## Context

Product images were addresses of files that live elsewhere. Staff need to upload images, and customers want to
add photos to reviews. Files on the disk of the host would not survive a second host and are not in the
database backup.

## Decision

- Keep images in a bucket with the S3 protocol (AWS S3, Cloudflare R2, MinIO). Browsers load them from its
  public address, `MEDIA_PUBLIC_BASE_URL`.
- Upload through the API and not with signed links to the bucket. The API checks the file, turns it upright,
  removes its metadata and stores three sizes.
- Sign requests with the signer of the AWS SDK and send them with the HTTP client of the project, without
  the S3 client of the SDK.
- List the files of an upload in `media_deletions` before it starts and take them off when its row is saved. A
  trigger lists the files of deleted rows. The `housekeeping` job deletes what is listed.
- Off by default (`MEDIA_STORAGE_ENABLED`). Uploads answer `503 STORAGE_UNAVAILABLE` then. Images with an address of
  their own keep working.

## Consequences

- **Positive:** One request per upload, and no place or camera data of a photo is published.
- **Positive:** An interrupted upload or a deleted product leaves no files behind.
- **Negative:** Uploads use memory and time of the API. It decodes one image at a time.
- **Negative:** Transfer proofs stay in PostgreSQL, because they are private and the bucket is public.
