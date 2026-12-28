package jobs

import (
	"context"

	"github.com/noah-isme/backend-toko/internal/marketing"
)

// CartRemindersJobName is the job's name and lock suffix.
const CartRemindersJobName = "cart_reminders"

// CartRemindersJob reminds customers of carts they left (CART_REMINDERS_ENABLED).
type CartRemindersJob struct {
	Enabled   bool
	Reminders *marketing.Reminders
}

// Name implements Job.
func (j *CartRemindersJob) Name() string { return CartRemindersJobName }

// Run implements Job.
func (j *CartRemindersJob) Run(ctx context.Context) (Result, error) {
	res := Result{}
	if !j.Enabled {
		return res, nil
	}
	sent, err := j.Reminders.Run(ctx)
	res.Add("reminders", sent)
	return res, err
}
