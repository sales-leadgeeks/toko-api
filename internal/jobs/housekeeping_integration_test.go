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
	count := func(table, column string) int {
		return d.Int(`SELECT count(*) FROM `+table+` WHERE `+column+` = $1`, user)
	}

	_, err := (&HousekeepingJob{Q: d.Q}).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count("sessions", "user_id"))
	require.Equal(t, 1, count("password_resets", "user_id"))
	require.Equal(t, 1, count("email_verifications", "user_id"))
	require.Equal(t, 3, count("audit_logs", "actor_user_id"), "kept unless a period is set")

	_, err = (&HousekeepingJob{Q: d.Q, AuditRetention: 365 * 24 * time.Hour}).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, count("audit_logs", "actor_user_id"))
}
