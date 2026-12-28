package jobs

import (
	"context"

	"github.com/noah-isme/backend-toko/internal/stockalert"
)

// LowStockJobName is the job's name and lock suffix.
const LowStockJobName = "low_stock"

// LowStockJob tells the staff of a store about low stock.
type LowStockJob struct {
	Alerts *stockalert.Alerts
}

// Name implements Job.
func (j *LowStockJob) Name() string { return LowStockJobName }

// Run implements Job.
func (j *LowStockJob) Run(ctx context.Context) (Result, error) {
	res := Result{}
	counts, err := j.Alerts.Run(ctx)
	res.Add("stores_checked", counts.Stores)
	res.Add("variants_low", counts.Variants)
	res.Add("notifications", counts.Notifications)
	return res, err
}
