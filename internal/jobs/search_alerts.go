package jobs

import (
	"context"
	"fmt"

	"github.com/noah-isme/backend-toko/internal/search"
)

// SearchAlertsJobName is the job's name and lock suffix.
const SearchAlertsJobName = "search_alerts"

// SearchAlertsJob notifies customers of new products matching their saved
// searches and deletes search activity past its retention.
type SearchAlertsJob struct {
	Alerts *search.Alerts
}

// Name implements Job.
func (j *SearchAlertsJob) Name() string { return SearchAlertsJobName }

// Run implements Job.
func (j *SearchAlertsJob) Run(ctx context.Context) (Result, error) {
	res := Result{}
	counts, err := j.Alerts.Run(ctx)
	res.Add("searches_checked", counts.Checked)
	res.Add("searches_notified", counts.Notified)
	res.Add("errors", counts.Failed)
	if err != nil {
		return res, fmt.Errorf("search_alerts: %w", err)
	}
	pruned, err := j.Alerts.Prune(ctx)
	res.Add("activity_pruned", int(pruned))
	return res, err
}
