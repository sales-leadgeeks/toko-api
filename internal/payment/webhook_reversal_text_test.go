package payment

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// Every text says that nobody may pay the customer, and asks only for what is possible.
func TestReversalText(t *testing.T) {
	number := pgtype.Text{String: "ORD-7", Valid: true}
	for status, want := range map[dbgen.OrderStatus]string{
		dbgen.OrderStatusPAID:      "batalkan pesanan",
		dbgen.OrderStatusPACKED:    "pengelola sistem",
		dbgen.OrderStatusSHIPPED:   "pembukuan",
		dbgen.OrderStatusDELIVERED: "pembukuan",
		dbgen.OrderStatusCANCELLED: "sudah berakhir",
	} {
		text := textForStatus(dbgen.Order{Status: status, OrderNumber: number}, false, "Penyedia pembayaran menarik kembali")
		require.Contains(t, text, want)
		require.Contains(t, text, "ORD-7")
		require.Contains(t, text, "Jangan transfer apa pun")
	}
	second := textForStatus(dbgen.Order{Status: dbgen.OrderStatusPAID, OrderNumber: number}, true, "Penyedia pembayaran menarik kembali")
	require.Contains(t, second, "tetap lunas")
	require.Contains(t, second, "Jangan transfer apa pun")
}
