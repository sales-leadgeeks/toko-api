package jobs

import (
	"context"

	"github.com/noah-isme/backend-toko/internal/platform"
)

// RefundsJobName is the job's name and lock suffix.
const RefundsJobName = "refunds"

// RefundsJob follows refunds that a gateway accepted but had not paid out yet.
type RefundsJob struct {
	FollowUp *platform.RefundFollowUp
}

// Name implements Job.
func (j *RefundsJob) Name() string { return RefundsJobName }

// Run implements Job.
func (j *RefundsJob) Run(ctx context.Context) (Result, error) {
	res := Result{}
	counts, err := j.FollowUp.Run(ctx)
	res.Add("refunds_checked", counts.Checked)
	res.Add("refunds_paid", counts.Paid)
	res.Add("refunds_failed", counts.Failed)
	res.Add("refunds_unknown", counts.Unknown)
	return res, err
}
