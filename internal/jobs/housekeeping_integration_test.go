package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

func TestHousekeepingIntegration(t *testing.T) {
	d, ctx := fx.Open(t), context.Background()
	user, _ := d.User()
	store := d.Tenant()
	exec := func(sql string) {
		t.Helper()
		_, err := d.Pool.Exec(ctx, sql, user)
		require.NoError(t, err)
	}
	t.Cleanup(func() { _, _ = d.Pool.Exec(ctx, `DELETE FROM audit_logs WHERE actor_user_id = $1`, user) })
	for _, age := range []string{"-1 hour", "10 days", "400 days"} {
		exec(`INSERT INTO sessions(user_id, refresh_token, expires_at) VALUES ($1::uuid, $1::text || '` + age + `', now() - interval '` + age + `')`)
		exec(`INSERT INTO password_resets(user_id, token, expires_at) VALUES ($1::uuid, $1::text || '` + age + `', now() - interval '` + age + `')`)
		exec(`INSERT INTO email_verifications(user_id, token, expires_at) VALUES ($1::uuid, $1::text || '` + age + `', now() - interval '` + age + `')`)
		exec(`INSERT INTO audit_logs(actor_kind, actor_user_id, action, resource_type, method, path, status, created_at) VALUES ('user', $1, 'x', 'auth', 'GET', '/x', 200, now() - interval '` + age + `')`)
	}
	_, err := d.Pool.Exec(ctx, `INSERT INTO newsletter_subscribers(tenant_id, email, status, confirm_expires_at) VALUES
		($1, 'new@example.test', 'PENDING', now() + interval '1 day'), ($1, 'late@example.test', 'PENDING', now() - interval '1 day'),
		($1, 'forgotten@example.test', 'PENDING', now() - interval '8 days'), ($1, 'reader@example.test', 'SUBSCRIBED', now() - interval '8 days')`, store)
	require.NoError(t, err)
	seen, _ := d.Variant(store, 1)
	again, _ := d.Variant(store, 1)
	_, err = d.Pool.Exec(ctx, `INSERT INTO guest_product_views(tenant_id, visitor, product_id, viewed_at) VALUES
		($1, 'g', $2, now() - interval '29 days'), ($1, 'g', $3, now() - interval '31 days')`, store, seen, again)
	require.NoError(t, err)
	_, err = d.Pool.Exec(ctx, `INSERT INTO user_product_views(tenant_id, user_id, product_id, last_viewed_at) VALUES
		($1, $4, $2, now() - interval '179 days'), ($1, $4, $3, now() - interval '181 days')`, store, seen, again, user)
	require.NoError(t, err)
	count := func(table, column string) int {
		return d.Int(`SELECT count(*) FROM `+table+` WHERE `+column+` = $1`, user)
	}

	_, err = (&HousekeepingJob{Q: d.Q}).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, "late@example.test new@example.test reader@example.test",
		d.Str(`SELECT string_agg(email::text, ' ' ORDER BY email) FROM newsletter_subscribers WHERE tenant_id = $1`, store))
	for _, table := range []string{"guest_product_views", "user_product_views"} {
		require.Equal(t, 1, d.Int(`SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, store), table)
		require.Equal(t, 1, d.Int(`SELECT count(*) FROM `+table+` WHERE tenant_id = $1 AND product_id = $2`, store, seen), table)
	}
	require.Equal(t, 1, count("sessions", "user_id"))
	require.Equal(t, 1, count("password_resets", "user_id"))
	require.Equal(t, 1, count("email_verifications", "user_id"))
	require.Equal(t, 3, count("audit_logs", "actor_user_id"), "kept unless a period is set")

	kind := "housekeeping-" + fx.RandSuffix()
	for _, days := range []int{10, 100} {
		_, err = d.Pool.Exec(ctx, `INSERT INTO queue_dlq(kind, idem_key, payload, attempts, created_at) VALUES ($1, 'k', '{}', 1, now() - make_interval(days => $2))`, kind, days)
		require.NoError(t, err)
		_, err = d.Pool.Exec(ctx, `INSERT INTO carts(tenant_id, anon_id, user_id, expires_at) VALUES ($1, $2, NULL, now() - make_interval(days => $3)), ($1, NULL, $4, now() - make_interval(days => $3))`,
			store, kind, days, user)
		require.NoError(t, err)
	}
	_, err = d.Pool.Exec(ctx, `INSERT INTO cart_items(cart_id, product_id, title, slug, qty, unit_price, subtotal) SELECT id, $2, 'x', 'x', 1, 1, 1 FROM carts WHERE tenant_id = $1`, store, seen)
	require.NoError(t, err)
	_, err = (&HousekeepingJob{Q: d.Q, AuditRetention: 365 * 24 * time.Hour, FailedTaskRetention: 90 * 24 * time.Hour}).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, count("audit_logs", "actor_user_id"))
	require.Equal(t, 1, d.Int(`SELECT count(*) FROM queue_dlq WHERE kind = $1`, kind))
	require.Equal(t, "1 2", d.Str(`SELECT count(*) FILTER (WHERE c.user_id IS NULL) || ' ' || count(c.user_id) FROM carts c JOIN cart_items i ON i.cart_id = c.id WHERE c.tenant_id = $1`, store), "carts of customers stay")
	require.Equal(t, 4, d.Int(`SELECT count(*) FROM carts WHERE tenant_id = $1`, store), "a browser cannot replace a cart it knows")
	_, _ = d.Pool.Exec(ctx, `DELETE FROM queue_dlq WHERE kind = $1`, kind)
}
