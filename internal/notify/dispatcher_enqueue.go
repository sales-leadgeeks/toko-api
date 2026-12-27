package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/queue"
)

const webhookDeliveryTask = "webhook-delivery"

// EnqueueDelivery publishes a webhook delivery task for processing by the
// worker. While a task of the same delivery is queued or running, another call
// adds none.
func (d *Dispatcher) EnqueueDelivery(ctx context.Context, deliveryID string, delay time.Duration, maxAttempts int) error {
	return d.enqueue(ctx, deliveryID, deliveryID, delay, maxAttempts)
}

// enqueueRetry publishes the next attempt of a failed delivery. It is called
// while the failed attempt's task still holds the delivery's dedup key, so the
// retry has a key of its own.
func (d *Dispatcher) enqueueRetry(ctx context.Context, del dbgen.WebhookDelivery, delay time.Duration) error {
	id := uuidFrom(del.ID)
	return d.enqueue(ctx, id, fmt.Sprintf("%s:%d", id, del.Attempt+1), delay, int(del.MaxAttempt))
}

func (d *Dispatcher) enqueue(ctx context.Context, deliveryID, dedupKey string, delay time.Duration, maxAttempts int) error {
	if strings.TrimSpace(deliveryID) == "" {
		return nil
	}
	if d.Queue.R == nil {
		return nil
	}
	if maxAttempts <= 0 {
		maxAttempts = d.DefaultMaxAttempts
		if maxAttempts <= 0 {
			maxAttempts = 6
		}
	}
	task := queue.Task{
		Kind:           webhookDeliveryTask,
		Payload:        []byte(deliveryID),
		IdempotencyKey: dedupKey,
		MaxAttempts:    maxAttempts,
		Delay:          delay,
	}
	return d.Queue.Enqueue(ctx, task)
}

// WebhookDeliveryTask returns the queue kind used for webhook deliveries.
func WebhookDeliveryTask() string {
	return webhookDeliveryTask
}
