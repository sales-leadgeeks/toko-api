package checkout

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/payment"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

func (e *checkoutEnv) keyed(key string) Input {
	in := e.input(nil)
	in.IdempotencyKey = key
	return in
}

func (e *checkoutEnv) orders() int {
	return e.d.Int(`SELECT count(*) FROM orders WHERE tenant_id = $1`, e.tenant)
}

// anotherCart gives the shopper a second cart of 1 x 10000.
func (e *checkoutEnv) anotherCart(t *testing.T) string {
	t.Helper()
	var user pgtype.UUID
	if err := user.Scan(e.user); err != nil {
		t.Fatal(err)
	}
	product, variant := e.d.Variant(e.tenant, 10)
	id, _ := e.d.Cart(e.tenant, user, fx.CartLine{ProductID: product, VariantID: variant, Title: "Hat", Qty: 1})
	return fx.UUIDString(id)
}

func TestRepeatedAttemptReturnsTheSameOrder(t *testing.T) {
	e := newCheckoutEnv(t)
	first, err := e.svc.Create(e.ctx, &e.user, e.keyed("attempt-1"))
	if err != nil || first.Replayed {
		t.Fatalf("first: %+v, %v", first, err)
	}
	// The order exists, so nothing the first attempt depended on matters now.
	e.exec(t, `DELETE FROM addresses WHERE id = $1`, e.address)
	e.client.err = errors.New("provider down")
	e.exec(t, `UPDATE orders SET status = 'PAID' WHERE id = $1`, first.OrderID)

	again, err := e.svc.Create(e.ctx, &e.user, e.keyed("attempt-1"))
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !again.Replayed || again.OrderID != first.OrderID || again.OrderNumber != first.OrderNumber || again.Total != first.Total ||
		again.PaymentMethod != first.PaymentMethod || !again.CreatedAt.Equal(first.CreatedAt) || again.Currency != first.Currency {
		t.Fatalf("replay = %+v, want %+v", again, first)
	}
	if again.Status != "paid" {
		t.Fatalf("status = %q, want the order's current status", again.Status)
	}
	if e.orders() != 1 || e.d.Stock(e.variant) != 8 {
		t.Fatalf("orders = %d, stock = %d; want 1 and 8", e.orders(), e.d.Stock(e.variant))
	}
}

func TestReusedKeyWithAnotherRequestIsRefused(t *testing.T) {
	e := newCheckoutEnv(t)
	if _, err := e.svc.Create(e.ctx, &e.user, e.keyed("attempt-1")); err != nil {
		t.Fatal(err)
	}
	note := "gift"
	for name, change := range map[string]func(*Input){
		"cart":     func(in *Input) { in.CartID = e.anotherCart(t) },
		"shipping": func(in *Input) { in.ShippingService = "jne-yes" },
		"cost":     func(in *Input) { in.ShippingCost = int64Ptr(15000) },
		"payment":  func(in *Input) { in.PaymentMethod = "credit_card" },
		"notes":    func(in *Input) { in.Notes = &note },
	} {
		in := e.keyed("attempt-1")
		change(&in)
		_, err := e.svc.Create(e.ctx, &e.user, in)
		var app *common.AppError
		if !errors.As(err, &app) || app.HTTPStatus != http.StatusUnprocessableEntity || app.Code != "IDEMPOTENCY_KEY_REUSED" {
			t.Fatalf("%s: err = %v, want 422 IDEMPOTENCY_KEY_REUSED", name, err)
		}
	}
	if e.orders() != 1 {
		t.Fatalf("orders = %d, want 1", e.orders())
	}
}

func TestKeyBelongsToOneCustomer(t *testing.T) {
	e := newCheckoutEnv(t)
	first, err := e.svc.Create(e.ctx, &e.user, e.keyed("same"))
	if err != nil {
		t.Fatal(err)
	}
	user, _ := e.d.User()
	product, variant := e.d.Variant(e.tenant, 10)
	cartID, addrID := e.d.Cart(e.tenant, user, fx.CartLine{ProductID: product, VariantID: variant, Title: "Hat", Qty: 1})
	other := fx.UUIDString(user)
	in := e.keyed("same")
	in.CartID, in.ShippingAddressID = fx.UUIDString(cartID), fx.UUIDString(addrID)
	out, err := e.svc.Create(e.ctx, &other, in)
	if err != nil || out.Replayed || out.OrderID == first.OrderID {
		t.Fatalf("out = %+v, err = %v; want a new order", out, err)
	}
}

// run calls Create for every input at the same time.
func (e *checkoutEnv) run(inputs []Input) ([]Output, []error) {
	outs, errs := make([]Output, len(inputs)), make([]error, len(inputs))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range inputs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			outs[i], errs[i] = e.svc.Create(e.ctx, &e.user, inputs[i])
		}()
	}
	close(start)
	wg.Wait()
	return outs, errs
}

func TestConcurrentAttemptsWithOneKeyCreateOneOrder(t *testing.T) {
	e := newCheckoutEnv(t)
	inputs := make([]Input, 8)
	for i := range inputs {
		inputs[i] = e.keyed("race")
	}
	outs, errs := e.run(inputs)
	created := 0
	for i := range outs {
		if errs[i] != nil {
			t.Fatalf("attempt %d: %v", i, errs[i])
		}
		if outs[i].OrderID != outs[0].OrderID {
			t.Fatalf("attempts returned different orders: %+v", outs)
		}
		if !outs[i].Replayed {
			created++
		}
	}
	if created != 1 || e.orders() != 1 || e.d.Stock(e.variant) != 8 {
		t.Fatalf("created = %d, orders = %d, stock = %d; want 1, 1, 8", created, e.orders(), e.d.Stock(e.variant))
	}
}

func TestConcurrentCheckoutsOfOneCartCreateOneOrder(t *testing.T) {
	e := newCheckoutEnv(t)
	inputs := []Input{e.input(nil), e.input(nil), e.keyed("a"), e.keyed("b")}
	_, errs := e.run(inputs)
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	if ok != 1 || e.orders() != 1 || e.d.Stock(e.variant) != 8 {
		t.Fatalf("succeeded = %d, orders = %d, stock = %d; want 1, 1, 8", ok, e.orders(), e.d.Stock(e.variant))
	}
}

func TestConcurrentCartsWithOneKeyCreateOneOrder(t *testing.T) {
	e := newCheckoutEnv(t)
	a, b := e.keyed("race"), e.keyed("race")
	b.CartID = e.anotherCart(t)
	_, errs := e.run([]Input{a, b})
	refused := errs[0]
	if refused == nil {
		refused = errs[1]
	} else if errs[1] != nil {
		t.Fatalf("both failed: %v, %v", errs[0], errs[1])
	}
	var app *common.AppError
	if !errors.As(refused, &app) || app.Code != "IDEMPOTENCY_KEY_REUSED" {
		t.Fatalf("err = %v, want IDEMPOTENCY_KEY_REUSED", refused)
	}
	if e.orders() != 1 {
		t.Fatalf("orders = %d, want 1", e.orders())
	}
}

func TestConcurrentCheckoutsGetDistinctOrderNumbers(t *testing.T) {
	e := newCheckoutEnv(t)
	inputs := make([]Input, 12)
	for i := range inputs {
		inputs[i] = e.input(nil)
		inputs[i].CartID = e.anotherCart(t)
	}
	outs, errs := e.run(inputs)
	seen := map[string]bool{}
	for i, out := range outs {
		if errs[i] != nil {
			t.Fatalf("checkout %d: %v", i, errs[i])
		}
		if seen[out.OrderNumber] || !strings.HasPrefix(out.OrderNumber, "ORD-"+time.Now().UTC().Format("20060102")+"-") {
			t.Fatalf("order number %q is repeated or malformed", out.OrderNumber)
		}
		seen[out.OrderNumber] = true
	}
}

func TestCheckoutRetriesATakenOrderNumber(t *testing.T) {
	e := newCheckoutEnv(t)
	now := time.Now().UTC()
	number, err := nextOrderNumber(e.ctx, e.d.Q, now)
	if err != nil {
		t.Fatal(err)
	}
	var last int64
	day := pgtype.Date{Time: time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC), Valid: true}
	if err := e.d.Pool.QueryRow(e.ctx, `SELECT last_value FROM order_number_counters WHERE day = $1`, day).Scan(&last); err != nil {
		t.Fatal(err)
	}
	// The next number is already on an order.
	taken := formatOrderNumber(day.Time, last)
	if taken == number {
		t.Fatal("counter did not advance")
	}
	e.exec(t, `INSERT INTO orders(status, pricing_subtotal, pricing_total, tenant_id, order_number) VALUES ('PAID', 1, 1, $1, $2)`, e.tenant, taken)
	out, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	if err != nil || out.OrderNumber == taken {
		t.Fatalf("order number = %q, err = %v", out.OrderNumber, err)
	}
}

func TestOrderNumbersStartAfterTheDaysHighest(t *testing.T) {
	e := newCheckoutEnv(t)
	// Days no other test uses.
	for day, tc := range map[time.Time]struct{ used, want []string }{
		time.Date(2001, 2, 3, 0, 0, 0, 0, time.UTC): {
			[]string{"ORD-20010203-007", "ORD-20010203-10012", "IT-imported"}, []string{"ORD-20010203-10013", "ORD-20010203-10014"},
		},
		// Above what a release that counts the orders of the day gives out: after a
		// rollback it goes on with 003, whatever gaps are above.
		time.Date(2001, 2, 4, 0, 0, 0, 0, time.UTC): {
			[]string{"ORD-20010204-001", "ORD-20010204-002"}, []string{"ORD-20010204-10000", "ORD-20010204-10001"},
		},
	} {
		clean := func() { e.exec(t, `DELETE FROM order_number_counters WHERE day = $1`, day) }
		clean()
		t.Cleanup(clean)
		for _, n := range tc.used {
			e.exec(t, `INSERT INTO orders(status, pricing_subtotal, pricing_total, tenant_id, order_number, created_at) VALUES ('PAID', 1, 1, $1, $2, $3)`, e.tenant, n, day.Add(time.Hour))
		}
		for _, want := range tc.want {
			got, err := nextOrderNumber(e.ctx, e.d.Q, day.Add(5*time.Hour))
			if err != nil || got != want {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
		}
	}
}

func TestCheckoutTakesOnlyTheOrderedLinesOutOfTheCart(t *testing.T) {
	e := newCheckoutEnv(t)
	e.withVoucher(t, "")
	items, err := e.d.Q.ListCartItems(e.ctx, mustUUID(t, e.cart))
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %v, %v", items, err)
	}
	// A line that arrives while the checkout runs is not part of the order.
	e.exec(t, `INSERT INTO cart_items(cart_id, product_id, title, slug, qty, unit_price, subtotal) SELECT cart_id, product_id, 'Late', 'late', 1, 1, 1 FROM cart_items WHERE cart_id = $1`, e.cart)
	if err := clearOrderedLines(e.ctx, e.d.Q, mustUUID(t, e.cart), items); err != nil {
		t.Fatal(err)
	}
	if left := e.d.Str(`SELECT string_agg(title, ',') FROM cart_items WHERE cart_id = $1`, e.cart); left != "Late" {
		t.Fatalf("cart holds %q, want Late", left)
	}
	if n := e.d.Int(`SELECT count(*) FROM carts WHERE id = $1 AND applied_voucher_code IS NULL`, e.cart); n != 1 {
		t.Fatal("the cart still has its voucher")
	}
}

func TestCheckoutEmptiesTheCart(t *testing.T) {
	e := newCheckoutEnv(t)
	e.withVoucher(t, "")
	if _, err := e.svc.Create(e.ctx, &e.user, e.input(nil)); err != nil {
		t.Fatal(err)
	}
	if n := e.d.Int(`SELECT count(*) FROM cart_items WHERE cart_id = $1`, e.cart); n != 0 {
		t.Fatalf("cart lines = %d, want 0", n)
	}
	// A refused checkout leaves the cart alone.
	e2 := newCheckoutEnv(t)
	e2.withVoucher(t, `min_spend = 999999`)
	if _, err := e2.svc.Create(e2.ctx, &e2.user, e2.input(nil)); err == nil {
		t.Fatal("want a refusal")
	}
	if n := e2.d.Int(`SELECT count(*) FROM cart_items i JOIN carts c ON c.id = i.cart_id WHERE c.id = $1 AND c.applied_voucher_code IS NOT NULL`, e2.cart); n != 1 {
		t.Fatalf("refused checkout changed the cart (%d lines with voucher)", n)
	}
}

func TestReplayCreatesAMissingPaymentIntent(t *testing.T) {
	e := newCheckoutEnv(t)
	first, err := e.svc.Create(e.ctx, &e.user, e.keyed("pay")) // no payment service: as if the first attempt ended here
	if err != nil || first.PaymentURL != "" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	e.svc.PaymentSvc = &payment.Service{Q: e.d.Q, Pool: e.d.Pool, Provider: payment.Midtrans{Stub: true, Sandbox: true}, IntentTTL: 15 * time.Minute}
	var urls []string
	for range 2 {
		again, err := e.svc.Create(e.ctx, &e.user, e.keyed("pay"))
		if err != nil || !again.Replayed || again.PaymentURL == "" || again.PaymentExpiry == nil {
			t.Fatalf("replay = %+v, %v; want a payment link", again, err)
		}
		urls = append(urls, again.PaymentURL)
	}
	if urls[0] != urls[1] || e.d.Int(`SELECT count(*) FROM payments WHERE order_id = $1`, first.OrderID) != 1 {
		t.Fatalf("payment links %v, want one payment reused", urls)
	}
}

func TestIdempotencyKeyRules(t *testing.T) {
	e := newCheckoutEnv(t)
	e.svc.RequireIdempotencyKey = true
	for key, code := range map[string]string{
		"":                       "IDEMPOTENCY_KEY_REQUIRED",
		"has space":              "IDEMPOTENCY_KEY_INVALID",
		"kunci-é":                "IDEMPOTENCY_KEY_INVALID",
		strings.Repeat("k", 201): "IDEMPOTENCY_KEY_INVALID",
	} {
		_, err := e.svc.Create(e.ctx, &e.user, e.keyed(key))
		var app *common.AppError
		if !errors.As(err, &app) || app.HTTPStatus != http.StatusBadRequest || app.Code != code {
			t.Fatalf("key %q: err = %v, want 400 %s", key, err, code)
		}
	}
	e.requireNoOrder(t)
	if _, err := e.svc.Create(e.ctx, &e.user, e.keyed(strings.Repeat("k", 200))); err != nil {
		t.Fatalf("200 characters: %v", err)
	}
}

func TestCheckoutHandlerAnswersAReplayWith200(t *testing.T) {
	e := newCheckoutEnv(t)
	h := &Handler{Svc: e.svc}
	body, _ := json.Marshal(e.input(nil))
	var ids []string
	for i, want := range []int{http.StatusCreated, http.StatusOK} {
		req := httptest.NewRequest(http.MethodPost, "/checkout", strings.NewReader(string(body)))
		req.Header.Set("Idempotency-Key", "http-1")
		req = req.WithContext(common.WithUserID(e.ctx, e.user))
		rec := httptest.NewRecorder()
		h.Checkout(rec, req)
		if rec.Code != want {
			t.Fatalf("request %d: status %d, want %d: %s", i, rec.Code, want, rec.Body)
		}
		if got := rec.Header().Get("Idempotent-Replayed"); (got == "true") != (want == http.StatusOK) {
			t.Fatalf("request %d: Idempotent-Replayed = %q", i, got)
		}
		var res struct{ Data Output }
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.Data.OrderID)
	}
	if ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("order ids = %v", ids)
	}
}

func mustUUID(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	var id pgtype.UUID
	if err := id.Scan(s); err != nil {
		t.Fatal(err)
	}
	return id
}
