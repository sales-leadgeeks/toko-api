package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// HousekeepingJobName is the job's name and lock suffix.
const HousekeepingJobName = "housekeeping"

// usedTokenRetention is how long an exchanged refresh token is remembered. It is
// longer than any session lives without being refreshed.
const usedTokenRetention = 90 * 24 * time.Hour

// HousekeepingJob deletes sign-in data that can no longer be used: expired
// sessions, and password reset and verification tokens a week after they expired.
type HousekeepingJob struct {
	Q interface {
		PruneExpiredAuth(context.Context, dbgen.PruneExpiredAuthParams) (int64, error)
	}
}

// Name implements Job.
func (j *HousekeepingJob) Name() string { return HousekeepingJobName }

// Run implements Job.
func (j *HousekeepingJob) Run(ctx context.Context) (Result, error) {
	now := time.Now()
	at := func(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
	res := Result{}
	deleted, err := j.Q.PruneExpiredAuth(ctx, dbgen.PruneExpiredAuthParams{
		Now: at(now), UsedBefore: at(now.Add(-usedTokenRetention)), TokensBefore: at(now.AddDate(0, 0, -7)),
	})
	if err != nil {
		return res, fmt.Errorf("housekeeping: %w", err)
	}
	res.Add("auth_rows_deleted", int(deleted))
	return res, nil
}
