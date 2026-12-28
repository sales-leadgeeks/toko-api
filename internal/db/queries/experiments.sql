-- Feature flags and experiments (internal/experiments).

-- name: ListFeatureFlags :many
SELECT * FROM feature_flags WHERE tenant_id = $1 ORDER BY key;

-- name: GetFeatureFlag :one
SELECT * FROM feature_flags WHERE tenant_id = $1 AND key = $2;

-- name: SaveFeatureFlag :one
INSERT INTO feature_flags (tenant_id, key, enabled, rollout_bps, description)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, key) DO UPDATE
SET enabled = EXCLUDED.enabled, rollout_bps = EXCLUDED.rollout_bps, description = EXCLUDED.description, updated_at = now()
RETURNING *;

-- name: ListExperiments :many
SELECT * FROM experiments WHERE tenant_id = $1 ORDER BY key;

-- name: ListRunningExperiments :many
SELECT key, variants FROM experiments WHERE tenant_id = $1 AND status = 'running' ORDER BY key;

-- name: GetRunningExperiment :one
SELECT variants FROM experiments WHERE tenant_id = $1 AND key = $2 AND status = 'running';

-- name: CreateExperiment :one
-- No row when the experiment exists.
INSERT INTO experiments (tenant_id, key, status, description, variants)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, key) DO NOTHING
RETURNING *;

-- name: LockExperiment :one
-- Waits for the exposures that are being recorded (RecordExposure).
SELECT * FROM experiments WHERE tenant_id = $1 AND key = $2 FOR UPDATE;

-- name: UpdateExperiment :one
UPDATE experiments
SET status = sqlc.arg(status), description = sqlc.arg(description), variants = sqlc.arg(variants), updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id) AND key = sqlc.arg(key)
RETURNING *;

-- name: RecordExposure :execrows
-- Keeps the first variant of a subject. The variants are those the subject was
-- assigned from: when staff change the experiment at this moment, nothing is stored.
INSERT INTO experiment_exposures (tenant_id, experiment_key, subject, variant)
SELECT e.tenant_id, e.key, sqlc.arg(subject), sqlc.arg(variant)
FROM experiments e
WHERE e.tenant_id = sqlc.arg(tenant_id) AND e.key = sqlc.arg(key)
  AND e.status = 'running' AND e.variants = sqlc.arg(variants)::jsonb
FOR SHARE OF e
ON CONFLICT (tenant_id, experiment_key, subject) DO NOTHING;

-- name: CountExposures :many
SELECT experiment_key, variant, count(*) AS subjects
FROM experiment_exposures
WHERE tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(experiment_key)::text IS NULL OR experiment_key = sqlc.narg(experiment_key)::text)
GROUP BY experiment_key, variant;

-- name: DeleteOldExposures :execrows
DELETE FROM experiment_exposures WHERE exposed_at < sqlc.arg(before)::timestamptz;
