package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/media"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/recommendations"
)

// HousekeepingJobName is the job's name and lock suffix.
const HousekeepingJobName = "housekeeping"

const (
	// usedTokenRetention is how long an exchanged refresh token is remembered. It
	// is longer than any session lives without being refreshed.
	usedTokenRetention = 90 * 24 * time.Hour
	auditBatchSize     = 5000
	// guestCartRetention is how long a guest's cart stays after it expired.
	guestCartRetention = 90 * 24 * time.Hour
)

// HousekeepingJob deletes data whose purpose has ended: expired sessions,
// password reset and verification tokens and unconfirmed newsletter addresses a
// week after they expired, product views, the record of marketing messages after a
// year, carts of guests, failed tasks and audit logs past their retention. docs/ops/DATA_PROTECTION.md lists the
// periods.
type HousekeepingJob struct {
	Q *dbgen.Queries
	// AuditRetention keeps audit logs this long; zero keeps them.
	AuditRetention time.Duration
	// FailedTaskRetention keeps failed queue tasks this long; zero keeps them.
	FailedTaskRetention time.Duration
	// Media, when set, loses the files of deleted images.
	Media *media.Service
}

// Name implements Job.
func (j *HousekeepingJob) Name() string { return HousekeepingJobName }

// Run implements Job.
func (j *HousekeepingJob) Run(ctx context.Context) (Result, error) {
	now := time.Now()
	at := func(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
	weekAgo := at(now.AddDate(0, 0, -7))
	res := Result{}
	size, err := j.Q.DatabaseSize(ctx)
	if err != nil {
		return res, fmt.Errorf("housekeeping: size of the database: %w", err)
	}
	obs.SetDatabaseSize(size)
	deleted, err := j.Q.PruneExpiredAuth(ctx, dbgen.PruneExpiredAuthParams{
		Now: at(now), UsedBefore: at(now.Add(-usedTokenRetention)), TokensBefore: weekAgo,
	})
	if err != nil {
		return res, fmt.Errorf("housekeeping: sign-in data: %w", err)
	}
	res.Add("auth_rows_deleted", int(deleted))

	deleted, err = j.Q.DeleteUnconfirmedSubscribers(ctx, weekAgo)
	if err != nil {
		return res, fmt.Errorf("housekeeping: newsletter: %w", err)
	}
	res.Add("newsletter_rows_deleted", int(deleted))

	if _, err := j.Q.PruneMarketingMessages(ctx, at(now.AddDate(-1, 0, 0))); err != nil {
		return res, fmt.Errorf("housekeeping: marketing messages: %w", err)
	}
	deleted, err = j.Q.DeleteOldExposures(ctx, at(now.AddDate(-1, 0, 0)))
	if err != nil {
		return res, fmt.Errorf("housekeeping: experiment exposures: %w", err)
	}
	res.Add("exposures_deleted", int(deleted))
	deleted, err = j.Q.DeleteOldGuestViews(ctx, at(now.Add(-recommendations.GuestViewRetention)))
	if err != nil {
		return res, fmt.Errorf("housekeeping: guest views: %w", err)
	}
	res.Add("product_views_deleted", int(deleted))
	deleted, err = j.Q.DeleteOldCustomerViews(ctx, at(now.Add(-recommendations.CustomerViewRetention)))
	if err != nil {
		return res, fmt.Errorf("housekeeping: customer views: %w", err)
	}
	res.Add("product_views_deleted", int(deleted))

	for j.AuditRetention > 0 {
		deleted, err := j.Q.DeleteOldAuditLogs(ctx, dbgen.DeleteOldAuditLogsParams{Before: at(now.Add(-j.AuditRetention)), Batch: auditBatchSize})
		if err != nil {
			return res, fmt.Errorf("housekeeping: audit logs: %w", err)
		}
		res.Add("audit_logs_deleted", int(deleted))
		if deleted < auditBatchSize {
			break
		}
	}
	if j.FailedTaskRetention > 0 {
		deleted, err := j.Q.DeleteOldFailedTasks(ctx, at(now.Add(-j.FailedTaskRetention)))
		if err != nil {
			return res, fmt.Errorf("housekeeping: failed tasks: %w", err)
		}
		res.Add("failed_tasks_deleted", int(deleted))
	}
	for range 20 {
		deleted, err := j.Q.DeleteOldGuestCartLines(ctx, at(now.Add(-guestCartRetention)))
		if err != nil {
			return res, fmt.Errorf("housekeeping: guest carts: %w", err)
		}
		res.Add("guest_cart_lines_deleted", int(deleted))
		if deleted == 0 {
			break
		}
	}
	if j.Media != nil {
		deleted, err := j.Media.DeleteLeftovers(ctx)
		res.Add("media_files_deleted", deleted)
		if err != nil {
			return res, fmt.Errorf("housekeeping: %w", err)
		}
	}
	return res, nil
}
