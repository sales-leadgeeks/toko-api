package jobs

import (
	"context"

	"github.com/noah-isme/backend-toko/internal/loyalty"
)

// LoyaltyJobName is the job's name and lock suffix.
const LoyaltyJobName = "loyalty"

// LoyaltyJob gives the points of delivered orders and referrals, and takes back the
// points of refunds. It does nothing while the feature is off.
type LoyaltyJob struct {
	Points *loyalty.Service
}

// Name implements Job.
func (j *LoyaltyJob) Name() string { return LoyaltyJobName }

// Run implements Job.
func (j *LoyaltyJob) Run(ctx context.Context) (Result, error) {
	res := Result{}
	counts, err := j.Points.Run(ctx)
	res.Add("orders_credited", counts.OrdersCredited)
	res.Add("customers_settled", counts.CustomersSettled)
	res.Add("referrals_rewarded", counts.ReferralsRewarded)
	res.Add("referrals_rejected", counts.ReferralsRejected)
	return res, err
}
