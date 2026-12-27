// Package marketing reminds customers of carts they left. Only customers who asked
// for it are reminded, and cart reminders and product alerts share a weekly limit
// (marketing_messages).
package marketing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
)

// batchSize is how many carts one run handles. The rest follows in the next run.
const batchSize = 200

// Reminders sends cart reminders.
type Reminders struct {
	Pool   *pgxpool.Pool
	Q      *dbgen.Queries
	Events *events.Bus
	// After is how long a cart is left alone before the reminder.
	After time.Duration
	// PerWeek is how many marketing messages a customer gets in seven days.
	PerWeek int
}

// Run reminds the customers who are due and returns how many. The reminder is
// stored together with its event, so a cart is announced once; the outbox relay
// repeats the delivery when it fails here.
func (r *Reminders) Run(ctx context.Context) (int, error) {
	var due []dbgen.DomainEvent
	err := pgx.BeginFunc(ctx, r.Pool, func(tx pgx.Tx) error {
		q := r.Q.WithTx(tx)
		carts, err := q.ListCartsToRemind(ctx, dbgen.ListCartsToRemindParams{
			LeftBefore: pgtype.Timestamptz{Time: time.Now().Add(-r.After), Valid: true}, MaxPerWeek: int32(r.PerWeek), MaxRows: batchSize,
		})
		if err != nil {
			return fmt.Errorf("list carts: %w", err)
		}
		for _, c := range carts {
			event, sent, err := remind(ctx, q, c, r.PerWeek)
			if err != nil {
				return err
			}
			if sent {
				due = append(due, event)
			}
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("cart reminders: %w", err)
	}
	var failed error
	for _, event := range due {
		if err := r.Events.Deliver(ctx, event); err != nil {
			failed = errors.Join(failed, err)
		}
	}
	return len(due), failed
}

func remind(ctx context.Context, q *dbgen.Queries, c dbgen.ListCartsToRemindRow, perWeek int) (dbgen.DomainEvent, bool, error) {
	if err := q.MarkCartReminded(ctx, dbgen.MarkCartRemindedParams{ID: c.ID, TenantID: c.TenantID}); err != nil {
		return dbgen.DomainEvent{}, false, fmt.Errorf("mark cart: %w", err)
	}
	n, err := q.RecordMarketingMessage(ctx, dbgen.RecordMarketingMessageParams{
		TenantID: c.TenantID, UserID: c.UserID, Kind: events.TopicCartReminder, MaxPerWeek: int32(perWeek),
	})
	if err != nil || n == 0 {
		return dbgen.DomainEvent{}, false, err
	}
	payload := map[string]any{"cartId": c.ID.String(), "userId": c.UserID.String(), "tenantId": c.TenantID.String()}
	if c.VerifiedEmail != "" {
		payload["email"] = c.VerifiedEmail
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return dbgen.DomainEvent{}, false, err
	}
	event, err := q.InsertDomainEvent(ctx, dbgen.InsertDomainEventParams{
		Topic: events.TopicCartReminder, AggregateID: c.ID, Payload: raw, TenantID: c.TenantID,
	})
	if err != nil {
		return dbgen.DomainEvent{}, false, fmt.Errorf("store event: %w", err)
	}
	return event, true, nil
}
