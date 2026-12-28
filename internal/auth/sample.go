package auth

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// sampleHash is the password of the accounts that migration 000026 and the seeder create
// for development.
const sampleHash = "$argon2id$v=19$m=65536,t=1,p=8$+mDMDRHMbSFiWfl2PbBX7g$ZpFCFV584H9pVGp8fX5JAiAXVkOz41BaVXNxv/ACR6I" //nolint:gosec // for development only

// EndSampleSessions signs the sample accounts out and returns how many accounts still
// have the sample password. A server that is not for development refuses that password.
func EndSampleSessions(ctx context.Context, pool *pgxpool.Pool) (accounts int, err error) {
	err = pool.QueryRow(ctx, `WITH sample AS (SELECT id FROM users WHERE password_hash = $1),
	        ended AS (DELETE FROM sessions s USING sample WHERE s.user_id = sample.id)
	   SELECT count(*) FROM sample`, sampleHash).Scan(&accounts)
	return accounts, err
}
