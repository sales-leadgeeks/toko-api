package marketing

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/notifications"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

type env struct {
	*testing.T
	d     *fx.DB
	store pgtype.UUID
	r     *Reminders
}

func newEnv(t *testing.T) *env {
	d := fx.Open(t)
	bus := &events.Bus{Store: d.Q, Notifiers: []events.Notifier{&notifications.Notifier{Svc: &notifications.Service{Q: d.Q}, Orders: d.Q}}}
	return &env{T: t, d: d, store: d.Tenant(), r: &Reminders{Pool: d.Pool, Q: d.Q, Events: bus, After: 4 * time.Hour, PerWeek: 3}}
}

func (e *env) exec(sql string, args ...any) {
	e.Helper()
	_, err := e.d.Pool.Exec(context.Background(), sql, args...)
	require.NoError(e, err, sql)
}

// shopper left a cart five hours ago and wants reminders.
func (e *env) shopper() (user, cart, variant pgtype.UUID) {
	e.Helper()
	user, _ = e.d.User()
	product, variant := e.d.Variant(e.store, 5)
	cart, _ = e.d.Cart(e.store, user, fx.CartLine{ProductID: product, VariantID: variant, Title: "Kopi", Qty: 2})
	e.exec(`INSERT INTO user_privacy_preferences(user_id, cart_reminders) VALUES ($1, true)`, user)
	e.exec(`UPDATE carts SET updated_at = now() - interval '5 hours', expires_at = now() + interval '6 days' WHERE id = $1`, cart)
	e.exec(`UPDATE users SET email_verified_at = now() WHERE id = $1`, user)
	return user, cart, variant
}

func (e *env) run() {
	e.Helper()
	_, err := e.r.Run(context.Background())
	require.NoError(e, err)
}

func (e *env) reminders(user pgtype.UUID) int {
	return e.d.Int(`SELECT count(*) FROM notifications WHERE user_id = $1 AND type = 'cart.reminder'`, user)
}

func TestReminderIsSentOncePerChange(t *testing.T) {
	e := newEnv(t)
	user, cart, _ := e.shopper()
	e.run()
	e.run()
	require.Equal(t, 1, e.reminders(user))
	require.Equal(t, cart.String(), e.d.Str(`SELECT data->>'cartId' FROM notifications WHERE user_id = $1`, user))
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM domain_events WHERE topic = 'cart.reminder' AND aggregate_id = $1 AND tenant_id = $2 AND dispatched_at IS NOT NULL AND payload ? 'email'`, cart, e.store))

	// The customer changes the cart and leaves it again.
	require.NoError(t, e.d.Q.TouchCart(context.Background(), dbgen.TouchCartParams{ID: cart, TenantID: e.store, ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(7 * 24 * time.Hour), Valid: true}}))
	e.run()
	require.Equal(t, 1, e.reminders(user), "not yet left alone")
	e.exec(`UPDATE carts SET updated_at = now() - interval '5 hours' WHERE id = $1`, cart)
	e.run()
	require.Equal(t, 2, e.reminders(user))
}

func TestWhoIsNotReminded(t *testing.T) {
	e := newEnv(t)
	for name, change := range map[string]func(user, cart, variant pgtype.UUID){
		"no consent": func(user, _, _ pgtype.UUID) {
			e.exec(`UPDATE user_privacy_preferences SET cart_reminders = false WHERE user_id = $1`, user)
		},
		"never asked": func(user, _, _ pgtype.UUID) { e.exec(`DELETE FROM user_privacy_preferences WHERE user_id = $1`, user) },
		"just left": func(_, cart, _ pgtype.UUID) {
			e.exec(`UPDATE carts SET updated_at = now() - interval '3 hours' WHERE id = $1`, cart)
		},
		"long ago": func(_, cart, _ pgtype.UUID) {
			e.exec(`UPDATE carts SET updated_at = now() - interval '9 days' WHERE id = $1`, cart)
		},
		"about to expire": func(_, cart, _ pgtype.UUID) {
			e.exec(`UPDATE carts SET expires_at = now() + interval '2 hours' WHERE id = $1`, cart)
		},
		"empty": func(_, cart, _ pgtype.UUID) { e.exec(`DELETE FROM cart_items WHERE cart_id = $1`, cart) },
		"sold out": func(_, _, variant pgtype.UUID) {
			e.exec(`UPDATE product_variants SET stock = 0 WHERE id = $1`, variant)
		},
		"not for sale": func(_, cart, _ pgtype.UUID) {
			e.exec(`UPDATE products SET status = 'archived' WHERE id = (SELECT product_id FROM cart_items WHERE cart_id = $1)`, cart)
		},
		"has bought since": func(user, _, _ pgtype.UUID) {
			e.d.Order(fx.OrderOpts{TenantID: e.store, UserID: user, Status: dbgen.OrderStatusPAID})
		},
		"has a newer cart": func(user, _, _ pgtype.UUID) { e.d.Cart(e.store, user) },
		"weekly limit": func(user, _, _ pgtype.UUID) {
			e.exec(`INSERT INTO marketing_messages(tenant_id, user_id, kind) SELECT $1, $2, 'alert.price_drop' FROM generate_series(1, 3)`, e.store, user)
		},
	} {
		user, cart, variant := e.shopper()
		change(user, cart, variant)
		e.run()
		require.Zero(t, e.reminders(user), name)
	}

	// Old messages and those of another store do not count.
	user, _, _ := e.shopper()
	e.exec(`INSERT INTO marketing_messages(tenant_id, user_id, kind, sent_at) SELECT $1, $2, 'x', now() - interval '8 days' FROM generate_series(1, 3)`, e.store, user)
	e.exec(`INSERT INTO marketing_messages(tenant_id, user_id, kind) SELECT $1, $2, 'x' FROM generate_series(1, 3)`, e.d.Tenant(), user)
	e.run()
	require.Equal(t, 1, e.reminders(user))
}

func TestReminderWithoutVerifiedAddressStaysInTheApp(t *testing.T) {
	e := newEnv(t)
	user, cart, _ := e.shopper()
	e.exec(`UPDATE users SET email_verified_at = NULL WHERE id = $1`, user)
	e.run()
	require.Equal(t, 1, e.reminders(user))
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM domain_events WHERE aggregate_id = $1 AND NOT payload ? 'email'`, cart))
}

func TestWorkersDoNotRemindTwice(t *testing.T) {
	e := newEnv(t)
	var users []pgtype.UUID
	for range 10 {
		user, _, _ := e.shopper()
		users = append(users, user)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = e.r.Run(context.Background()) }()
	}
	wg.Wait()
	for _, user := range users {
		require.Equal(t, 1, e.reminders(user))
	}
}

type downNotifier struct{}

func (downNotifier) Notify(context.Context, dbgen.DomainEvent) error {
	return errors.New("queue is down")
}

func TestFailedDeliveryIsLeftToTheRelay(t *testing.T) {
	e := newEnv(t)
	_, cart, _ := e.shopper()
	e.r.Events = &events.Bus{Store: e.d.Q, Notifiers: []events.Notifier{downNotifier{}}}
	_, err := e.r.Run(context.Background())
	require.Error(t, err)
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM domain_events WHERE aggregate_id = $1 AND dispatched_at IS NULL`, cart))
	require.Contains(t, events.RelayTopics(), events.TopicCartReminder)
}
