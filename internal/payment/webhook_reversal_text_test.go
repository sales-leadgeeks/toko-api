package payment

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// Every text asks only for what is possible, and to pay the customer only when the store
// still has a payment for goods that were not sent.
func TestWhatIsLeft(t *testing.T) {
	const (
		paid, packed, shipped, delivered = dbgen.OrderStatusPAID, dbgen.OrderStatusPACKED, dbgen.OrderStatusSHIPPED, dbgen.OrderStatusDELIVERED
		cancelled, expired               = dbgen.OrderStatusCANCELLED, dbgen.OrderStatusEXPIRED
	)
	for _, tc := range []struct {
		status          dbgen.OrderStatus
		second, otherIn bool
		pay             bool
		want            string
	}{
		{paid, false, false, false, "batalkan pesanan"},
		{packed, false, false, false, "pengelola sistem"},
		{shipped, false, false, false, "pembukuan"},
		{delivered, false, false, false, "pembukuan"},
		{cancelled, false, false, false, "sudah berakhir"},
		// Paid twice: the one that settled the order is gone.
		{paid, false, true, true, "batalkan pesanan"},
		{packed, false, true, true, "pengelola sistem"},
		{shipped, false, true, false, "membayarnya"},
		{delivered, false, true, false, "membayarnya"},
		{cancelled, false, true, true, "masih ada pada toko"},
		{expired, false, true, true, "masih ada pada toko"},
		// The second one is gone.
		{paid, true, true, false, "tetap lunas"},
		{delivered, true, true, false, "tetap lunas"},
		{cancelled, true, true, true, "masih ada pada toko"},
		// Both are gone.
		{paid, true, false, false, "batalkan pesanan"},
		{delivered, true, false, false, "pembukuan"},
		{cancelled, true, false, false, "sudah berakhir"},
	} {
		text := whatIsLeft(dbgen.Order{Status: tc.status, OrderNumber: pgtype.Text{String: "ORD-7", Valid: true}}, "ref-1", tc.second, tc.otherIn, "Penyedia pembayaran menarik kembali")
		require.Contains(t, text, tc.want, tc)
		require.Contains(t, text, "ORD-7", tc)
		if tc.pay {
			require.Contains(t, text, "kembalikan pembayaran yang lain itu kepada pelanggan", tc)
			require.NotContains(t, text, "Jangan transfer", tc)
		} else {
			require.Contains(t, text, "Jangan transfer apa pun", tc)
			require.NotContains(t, text, "yang lain itu kepada pelanggan", tc)
		}
	}
}
