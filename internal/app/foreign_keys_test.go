package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

// PostgreSQL looks for the children of every deleted row. Without an index it reads the
// whole table each time: harmless for one parent, but a request that deletes thousands
// keeps the shop waiting. These have none, because their parents go one at a time.
var withoutIndex = map[string]string{
	"cart_bundles.bundle_id":                 "bundles are only hidden",
	"favorites.product_id":                   "one product at a time",
	"cart_items.product_id":                  "one product at a time",
	"flash_sale_items.product_id":            "one product at a time",
	"inventory_reservations.product_id":      "one product at a time",
	"order_product_pairs.product_id_a":       "one product at a time",
	"order_product_pairs.product_id_b":       "one product at a time",
	"product_view_pairs.product_id_a":        "one product at a time",
	"product_view_pairs.product_id_b":        "one product at a time",
	"product_alert_subscriptions.product_id": "one product at a time",
	"user_product_views.product_id":          "one product at a time",
	"product_alert_subscriptions.variant_id": "at most 500 variants, and a small table",
	"referrals.order_id":                     "orders are never deleted",
	"returns.order_id":                       "orders are never deleted",
	"support_tickets.order_id":               "orders are never deleted",
	"webhook_deliveries.event_id":            "events are never deleted",
	"subscriptions.plan_id":                  "plans are never deleted",
	"payment_proofs.user_id":                 "one account at a time",
	"product_questions.answered_by":          "one account at a time",
	"question_votes.user_id":                 "one account at a time",
	"referral_codes.user_id":                 "one account at a time",
	"referrals.referee_id":                   "one account at a time",
	"referrals.referrer_id":                  "one account at a time",
	"returns.user_id":                        "one account at a time",
	"support_messages.author_id":             "one account at a time",
	"support_tickets.user_id":                "one account at a time",
}

func TestForeignKeysHaveAnIndex(t *testing.T) {
	d := pgfixture.Open(t)
	rows, err := d.Pool.Query(t.Context(), `
		SELECT fk.conrelid::regclass || '.' || a.attname
		FROM pg_constraint fk
		JOIN pg_attribute a ON a.attrelid = fk.conrelid AND a.attnum = fk.conkey[1]
		WHERE fk.contype = 'f' AND fk.connamespace = 'public'::regnamespace AND fk.confrelid <> 'tenants'::regclass
		  AND NOT EXISTS (SELECT 1 FROM pg_index i WHERE i.indrelid = fk.conrelid AND i.indkey[0] = ANY (fk.conkey)
		                  AND (i.indpred IS NULL OR pg_get_expr(i.indpred, i.indrelid) = format('(%s IS NOT NULL)', a.attname)))
		ORDER BY 1`)
	require.NoError(t, err)
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var key string
		require.NoError(t, rows.Scan(&key))
		seen[key] = true
		require.Contains(t, withoutIndex, key, "add an index, or say here why nobody deletes many of its parents at once")
	}
	require.NoError(t, rows.Err())
	for key := range withoutIndex {
		require.True(t, seen[key], "%s has an index: take it out of the list", key)
	}
}
