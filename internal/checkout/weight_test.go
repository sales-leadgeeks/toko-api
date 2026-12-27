package checkout

import (
	"context"
	"testing"

	"github.com/noah-isme/backend-toko/internal/shipping"
)

// perKilo charges 10000 for every started kilogram. onQuote runs once, on the
// first quote.
type perKilo struct {
	weights []int
	onQuote func()
}

func (p *perKilo) Rates(_ context.Context, r shipping.RateReq) ([]shipping.Rate, error) {
	p.weights = append(p.weights, r.WeightGram)
	if p.onQuote != nil {
		hook := p.onQuote
		p.onQuote = nil
		hook()
	}
	return []shipping.Rate{{Service: "REG", Price: int64((r.WeightGram+999)/1000) * 10000, ETD: "2-3", Courier: r.Courier}}, nil
}

func (e *checkoutEnv) weigh(t *testing.T, client *perKilo) {
	t.Helper()
	e.svc.Shipping = &shipping.Quoter{Client: client, DefaultWeightGram: 1000, Couriers: []string{"jne"}}
}

func TestShippingIsPricedByCartWeight(t *testing.T) {
	for _, tc := range []struct {
		name, product, variant string
		weight                 int
	}{
		{name: "no weight", product: "NULL", variant: "NULL", weight: 1000},
		{name: "product weight", product: "700", variant: "NULL", weight: 1400},
		{name: "variant beats product", product: "700", variant: "1600", weight: 3200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newCheckoutEnv(t) // 2 units
			client := &perKilo{}
			e.weigh(t, client)
			e.exec(t, `UPDATE products SET weight_gram = `+tc.product+` WHERE tenant_id = $1`, e.tenant)
			e.exec(t, `UPDATE product_variants SET weight_gram = `+tc.variant+` WHERE id = $1`, e.variant)
			draft, err := e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
			if err != nil {
				t.Fatal(err)
			}
			out, err := e.svc.Create(e.ctx, &e.user, e.input(int64Ptr(draft.ShippingOption.Cost)))
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range client.weights {
				if w != tc.weight {
					t.Fatalf("quoted at %v g, want %d", client.weights, tc.weight)
				}
			}
			if draft.ShippingOption.WeightGram != tc.weight || draft.Totals.Total != out.Total {
				t.Fatalf("draft = %+v, order total %d", draft, out.Total)
			}
			if got := e.d.Int(`SELECT (shipping_option->>'weightGram')::int FROM orders WHERE id = $1`, out.OrderID); got != tc.weight {
				t.Fatalf("order weight = %d, want %d", got, tc.weight)
			}
		})
	}
}

// The cart grows after the provider answered: the order is priced again.
func TestShippingIsQuotedAgainWhenTheCartChanges(t *testing.T) {
	e := newCheckoutEnv(t)
	e.exec(t, `UPDATE products SET weight_gram = 500 WHERE tenant_id = $1`, e.tenant)
	client := &perKilo{onQuote: func() { e.exec(t, `UPDATE cart_items SET qty = 5, subtotal = 50000 WHERE cart_id = $1`, e.cart) }}
	e.weigh(t, client)
	out, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := e.d.Int(`SELECT pricing_shipping FROM orders WHERE id = $1`, out.OrderID); got != 30000 {
		t.Fatalf("shipping = %d, want 30000 for 2500 g (quotes %v)", got, client.weights)
	}
	if e.orders() != 1 || e.d.Stock(e.variant) != 5 {
		t.Fatalf("orders = %d, stock = %d; want 1 and 5", e.orders(), e.d.Stock(e.variant))
	}
}
