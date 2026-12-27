package checkout

import (
	"errors"
	"net/http"
	"testing"

	"github.com/noah-isme/backend-toko/internal/pricing"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/voucher"
)

// withVoucher adds a voucher (extra is the SET clause applied to a fixed 5000
// voucher) and puts its code on the cart.
func (e *checkoutEnv) withVoucher(t *testing.T, extra string) string {
	t.Helper()
	code := "IT" + fx.RandSuffix()
	e.exec(t, `INSERT INTO vouchers(code, value, tenant_id) VALUES ($1, 5000, $2)`, code, e.tenant)
	if extra != "" {
		e.exec(t, `UPDATE vouchers SET `+extra+` WHERE code = $1 AND tenant_id = $2`, code, e.tenant)
	}
	e.exec(t, `UPDATE carts SET applied_voucher_code = $1 WHERE id = $2`, code, e.cart)
	e.svc.Vouchers = &voucher.Service{Q: e.d.Q, DefaultPerUserLimit: 1}
	return code
}

func (e *checkoutEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.d.Pool.Exec(e.ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func TestVoucherDiscountsTheOrderedLines(t *testing.T) {
	e := newCheckoutEnv(t)
	code := e.withVoucher(t, "")
	// The stored line subtotal is not what the order charges.
	e.exec(t, `UPDATE cart_items SET subtotal = 1 WHERE cart_id = $1`, e.cart)

	draft, err := e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if v := draft.Voucher; v == nil || !v.Applied || v.Discount != 5000 || v.Code != code || v.Error != nil {
		t.Fatalf("draft voucher = %+v", v)
	}
	out, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	want := pricing.Compute([]pricing.Item{{Qty: 2, UnitPrice: 10000}}, 5000, 1100, 15000)
	if out.Total != want.Total || draft.Totals.Total != want.Total {
		t.Fatalf("total = %d, draft %d, want %d", out.Total, draft.Totals.Total, want.Total)
	}
	if got := e.d.Int(`SELECT pricing_discount FROM orders WHERE id = $1`, out.OrderID); got != 5000 {
		t.Fatalf("pricing_discount = %d, want 5000", got)
	}
}

func TestVoucherThatDoesNotApplyRefusesTheOrder(t *testing.T) {
	tests := []struct {
		name, set    string
		usedByUser   int
		status       int
		code, reason string
	}{
		{name: "not started", set: `valid_from = now() + interval '1 day'`, status: 409, code: "VOUCHER_NOT_APPLICABLE", reason: "NOT_STARTED"},
		{name: "expired", set: `valid_to = now() - interval '1 day'`, status: 409, code: "VOUCHER_NOT_APPLICABLE", reason: "EXPIRED"},
		{name: "minimum spend", set: `min_spend = 20001`, status: 409, code: "VOUCHER_NOT_APPLICABLE", reason: "MIN_SPEND"},
		{name: "no eligible item", set: `category_ids = ARRAY[gen_random_uuid()]`, status: 409, code: "VOUCHER_NOT_APPLICABLE", reason: "NO_ELIGIBLE_ITEMS"},
		{name: "usage limit", set: `usage_limit = 2, used_count = 2`, status: 409, code: "VOUCHER_USAGE_EXCEEDED", reason: "USAGE_LIMIT"},
		{name: "default per-user limit", usedByUser: 1, status: 409, code: "VOUCHER_USAGE_EXCEEDED", reason: "PER_USER_LIMIT"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newCheckoutEnv(t)
			code := e.withVoucher(t, tc.set)
			for range tc.usedByUser {
				e.previousUse(t, code)
			}
			before := e.d.Int(`SELECT count(*) FROM orders WHERE tenant_id = $1`, e.tenant)
			_, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
			details := requireAppError(t, err, tc.status, tc.code)
			if details["reason"] != tc.reason || details["voucherCode"] != code {
				t.Fatalf("details = %v", details)
			}
			if n := e.d.Int(`SELECT count(*) FROM orders WHERE tenant_id = $1`, e.tenant); n != before {
				t.Fatalf("orders = %d, want %d", n, before)
			}
			if got := e.d.Stock(e.variant); got != 10 {
				t.Fatalf("stock = %d, want 10", got)
			}

			draft, err := e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
			if err != nil {
				t.Fatalf("CreateDraft: %v", err)
			}
			v := draft.Voucher
			if v == nil || v.Applied || v.Error == nil || v.Error.Code != tc.code || v.Error.Reason != tc.reason || draft.Totals.Discount != 0 {
				t.Fatalf("draft voucher = %+v, totals = %+v", v, draft.Totals)
			}
			if (v.Error.MinSpend != nil) != (tc.reason == "MIN_SPEND") {
				t.Fatalf("draft minSpend = %v", v.Error.MinSpend)
			}
		})
	}
}

// previousUse records a paid order of the shopper that used the voucher.
func (e *checkoutEnv) previousUse(t *testing.T, code string) {
	t.Helper()
	e.exec(t, `WITH o AS (
		INSERT INTO orders(user_id, status, pricing_subtotal, pricing_total, tenant_id, applied_voucher_code)
		VALUES ($1, 'PAID', 1, 1, $2, $3) RETURNING id)
		INSERT INTO voucher_usages(voucher_id, user_id, order_id, amount)
		SELECT v.id, $1, o.id, 1 FROM vouchers v, o WHERE v.code = $3 AND v.tenant_id = $2`, e.user, e.tenant, code)
}

func TestVoucherPerUserZeroIsUnlimited(t *testing.T) {
	e := newCheckoutEnv(t)
	code := e.withVoucher(t, `per_user_limit = 0`)
	e.previousUse(t, code)
	if _, err := e.svc.Create(e.ctx, &e.user, e.input(nil)); err != nil {
		t.Fatalf("Create: %v", err)
	}
}

func TestVoucherOfAnotherTenantIsUnknown(t *testing.T) {
	e := newCheckoutEnv(t)
	code := e.withVoucher(t, "")
	e.exec(t, `UPDATE vouchers SET tenant_id = $1 WHERE code = $2`, e.d.Tenant(), code)
	_, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	requireAppError(t, err, http.StatusBadRequest, "VOUCHER_INVALID")
	e.requireNoOrder(t)
}

func TestDraftWithoutVoucherOmitsIt(t *testing.T) {
	e := newCheckoutEnv(t)
	draft, err := e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
	if err != nil || draft.Voucher != nil {
		t.Fatalf("voucher = %+v, err = %v; want none", draft.Voucher, err)
	}
}

func TestReservedVoucherIsCountedAtCheckout(t *testing.T) {
	for _, reserve := range []bool{false, true} {
		e := newCheckoutEnv(t)
		code := e.withVoucher(t, `usage_limit = 1`)
		e.svc.ReserveVouchers = reserve
		out, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		if reserve {
			want = 1
		}
		if n := e.d.Int(`SELECT used_count FROM vouchers WHERE code = $1`, code); n != want {
			t.Fatalf("reserve=%v: used_count = %d, want %d", reserve, n, want)
		}
		if n := e.d.Int(`SELECT count(*) FROM voucher_usages WHERE order_id = $1 AND status = 'RESERVED' AND amount = 5000`, out.OrderID); n != want {
			t.Fatalf("reserve=%v: reservations = %d, want %d", reserve, n, want)
		}
	}
}

// More shoppers than uses check out at once: exactly the limit succeeds.
func TestConcurrentReservationsStayWithinTheLimit(t *testing.T) {
	e := newCheckoutEnv(t)
	code := e.withVoucher(t, `usage_limit = 3, per_user_limit = 0`)
	e.svc.ReserveVouchers = true
	inputs := make([]Input, 9)
	for i := range inputs {
		inputs[i] = e.input(nil)
		inputs[i].CartID = e.anotherCart(t)
		e.exec(t, `UPDATE carts SET applied_voucher_code = $1 WHERE id = $2`, code, inputs[i].CartID)
	}
	_, errs := e.run(inputs)
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
			continue
		}
		requireAppError(t, err, http.StatusConflict, "VOUCHER_USAGE_EXCEEDED")
	}
	if ok != 3 || e.orders() != 3 || e.d.Int(`SELECT used_count FROM vouchers WHERE code = $1`, code) != 3 {
		t.Fatalf("succeeded = %d, orders = %d; want 3", ok, e.orders())
	}
}

func TestConcurrentReservationsStayWithinThePerUserLimit(t *testing.T) {
	e := newCheckoutEnv(t)
	code := e.withVoucher(t, `per_user_limit = 1`)
	e.svc.ReserveVouchers = true
	inputs := make([]Input, 5)
	for i := range inputs {
		inputs[i] = e.input(nil)
		inputs[i].CartID = e.anotherCart(t)
		e.exec(t, `UPDATE carts SET applied_voucher_code = $1 WHERE id = $2`, code, inputs[i].CartID)
	}
	_, errs := e.run(inputs)
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	if ok != 1 || e.orders() != 1 {
		t.Fatalf("succeeded = %d, orders = %d; want 1", ok, e.orders())
	}
}

func TestReserveTxRefusesAChangedDiscount(t *testing.T) {
	e := newCheckoutEnv(t)
	code := e.withVoucher(t, "")
	in := voucher.EvaluateInput{TenantID: e.tenant, Code: code, UserID: mustUUID(t, e.user), Lines: []voucher.Line{{Subtotal: 20000}}}
	priced, err := e.svc.Vouchers.EvaluateOn(e.ctx, e.d.Q, in)
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE vouchers SET value = 4000 WHERE code = $1`, code)
	if err := e.svc.Vouchers.ReserveTx(e.ctx, e.d.Q, in, priced, mustUUID(t, e.cart)); !errors.Is(err, voucher.ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	if n := e.d.Int(`SELECT used_count FROM vouchers WHERE code = $1`, code); n != 0 {
		t.Fatalf("used_count = %d, want 0", n)
	}
}
