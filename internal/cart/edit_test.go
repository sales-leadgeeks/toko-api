package cart

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/tenant"
	"github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

type cartEnv struct {
	d    *pgfixture.DB
	svc  *Service
	ctx  context.Context
	user string
}

func newCartEnv(t *testing.T) *cartEnv {
	d := pgfixture.Open(t)
	store := d.Tenant()
	user, _ := d.User()
	ctx := common.WithUserID(tenant.WithTenant(context.Background(), store.String()), user.String())
	return &cartEnv{d: d, svc: &Service{Q: d.Q, Pool: d.Pool}, ctx: ctx, user: user.String()}
}

// atOnce runs f n times at the same moment.
func atOnce(t *testing.T, n int, f func() error) {
	t.Helper()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range n {
		wg.Go(func() {
			<-start
			assert.NoError(t, f())
		})
	}
	close(start)
	wg.Wait()
}

func TestAddingAtOnceAddsUp(t *testing.T) {
	e := newCartEnv(t)
	cart, err := e.svc.EnsureCart(e.ctx, &e.user, nil)
	require.NoError(t, err)
	product, variant := e.d.Variant(cart.TenantID, 50)
	id := variant.String()
	atOnce(t, 8, func() error { return e.svc.AddItem(e.ctx, cart.ID.String(), product.String(), &id, 2) })
	require.Equal(t, "1 16", e.d.Str(`SELECT count(*) || ' ' || sum(qty) FROM cart_items WHERE cart_id = $1`, cart.ID))
}

func TestMergingAtOnceMovesTheLinesOnce(t *testing.T) {
	e := newCartEnv(t)
	anon := "guest-1"
	guest, err := e.svc.EnsureCart(e.ctx, nil, &anon)
	require.NoError(t, err)
	product, variant := e.d.Variant(guest.TenantID, 50)
	id := variant.String()
	require.NoError(t, e.svc.AddItem(e.ctx, guest.ID.String(), product.String(), &id, 3))
	own, err := e.svc.EnsureCart(e.ctx, &e.user, nil)
	require.NoError(t, err)

	atOnce(t, 6, func() error {
		merged, err := e.svc.Merge(e.ctx, guest.ID.String(), e.user)
		assert.Equal(t, own.ID.String(), merged)
		return err
	})
	require.Equal(t, "1 3", e.d.Str(`SELECT count(*) || ' ' || sum(qty) FROM cart_items WHERE cart_id = $1`, own.ID))
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM carts WHERE id = $1 AND user_id::text = $2 AND expires_at <= now()`, guest.ID, e.user))
}

// At the first sign-in the customer has no cart yet.
func TestMergingAtOnceForANewCustomer(t *testing.T) {
	e := newCartEnv(t)
	anon := "guest-3"
	guest, err := e.svc.EnsureCart(e.ctx, nil, &anon)
	require.NoError(t, err)
	product, variant := e.d.Variant(guest.TenantID, 50)
	id := variant.String()
	require.NoError(t, e.svc.AddItem(e.ctx, guest.ID.String(), product.String(), &id, 2))
	// After a sale the same goods can be on two lines.
	e.d.Str(`INSERT INTO cart_items(cart_id, product_id, variant_id, title, slug, qty, unit_price, subtotal)
		SELECT cart_id, product_id, variant_id, title, slug, 3, unit_price, 3 * unit_price FROM cart_items WHERE cart_id = $1 RETURNING 'ok'`, guest.ID)
	var mu sync.Mutex
	carts := map[string]bool{}
	atOnce(t, 6, func() error {
		merged, err := e.svc.Merge(e.ctx, guest.ID.String(), e.user)
		if err != nil {
			return err
		}
		seen, err := e.svc.EnsureCart(e.ctx, &e.user, nil)
		mu.Lock()
		defer mu.Unlock()
		carts[merged], carts[seen.ID.String()] = true, true
		return err
	})
	require.Len(t, carts, 1)
	for own := range carts {
		require.Equal(t, "1 5", e.d.Str(`SELECT count(*) || ' ' || sum(qty) FROM cart_items WHERE cart_id::text = $1`, own))
	}

	// The customer's cart can have two lines of them as well.
	for own := range carts {
		e.d.Str(`INSERT INTO cart_items(cart_id, product_id, variant_id, title, slug, qty, unit_price, subtotal)
			SELECT cart_id, product_id, variant_id, title, slug, 2, unit_price, 2 * unit_price FROM cart_items WHERE cart_id::text = $1 RETURNING 'ok'`, own)
		anon := "guest-4"
		second, err := e.svc.EnsureCart(e.ctx, nil, &anon)
		require.NoError(t, err)
		require.NoError(t, e.svc.AddItem(e.ctx, second.ID.String(), product.String(), &id, 8))
		_, err = e.svc.Merge(e.ctx, second.ID.String(), e.user)
		require.NoError(t, err)
		require.Equal(t, "8", e.d.Str(`SELECT sum(qty)::text FROM cart_items WHERE cart_id::text = $1`, own), "the larger quantity stays")
	}
}

// A request that began before a merge must not take the ended guest cart for the customer's.
func TestAMergedCartIsNotActiveForAnOlderTransaction(t *testing.T) {
	e := newCartEnv(t)
	own, err := e.svc.EnsureCart(e.ctx, &e.user, nil)
	require.NoError(t, err)
	anon := "guest-2"
	guest, err := e.svc.EnsureCart(e.ctx, nil, &anon)
	require.NoError(t, err)
	tx, err := e.d.Pool.Begin(e.ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(e.ctx) }()
	_, err = tx.Exec(e.ctx, `SELECT 1`)
	require.NoError(t, err)
	_, err = e.svc.Merge(e.ctx, guest.ID.String(), e.user)
	require.NoError(t, err)
	e.d.Str(`UPDATE carts SET updated_at = updated_at - interval '1 minute' WHERE id = $1 RETURNING 'ok'`, own.ID) // both have the time of the merge
	user, ok := common.ParseUUID(e.user)
	require.True(t, ok)
	found, err := e.d.Q.WithTx(tx).GetActiveCartByUser(e.ctx, dbgen.GetActiveCartByUserParams{UserID: user, TenantID: own.TenantID})
	require.NoError(t, err)
	require.Equal(t, own.ID, found.ID)
}

// A reminder counts from the last change. Opening the shop must not look like one.
func TestLookingAtACartIsNotAChange(t *testing.T) {
	e := newCartEnv(t)
	cart, err := e.svc.EnsureCart(e.ctx, &e.user, nil)
	require.NoError(t, err)
	e.d.Str(`UPDATE carts SET updated_at = now() - interval '2 days', reminded_at = now() - interval '1 day', expires_at = now() + interval '1 hour'
		WHERE id = $1 RETURNING 'ok'`, cart.ID)
	seen, err := e.svc.EnsureCart(e.ctx, &e.user, nil)
	require.NoError(t, err)
	require.Equal(t, cart.ID, seen.ID)
	state := `SELECT (updated_at < now() - interval '1 day') || ' ' || (reminded_at IS NOT NULL) || ' ' || (expires_at > now() + interval '6 days') FROM carts WHERE id = $1`
	require.Equal(t, "true true true", e.d.Str(state, cart.ID), "it is kept, but has not changed")

	product, variant := e.d.Variant(cart.TenantID, 5)
	id := variant.String()
	require.NoError(t, e.svc.AddItem(e.ctx, cart.ID.String(), product.String(), &id, 1))
	require.Equal(t, "false false true", e.d.Str(state, cart.ID))
}

func TestAFailedChangeLeavesTheCartAlone(t *testing.T) {
	e := newCartEnv(t)
	cart, err := e.svc.EnsureCart(e.ctx, &e.user, nil)
	require.NoError(t, err)
	product, variant := e.d.Variant(cart.TenantID, 5)
	id := variant.String()
	before := e.d.Str(`SELECT updated_at::text FROM carts WHERE id = $1`, cart.ID)
	time.Sleep(time.Millisecond)
	err = e.svc.InTx(e.ctx, func(svc *Service) error {
		require.NoError(t, svc.AddItem(e.ctx, cart.ID.String(), product.String(), &id, 1))
		return context.Canceled // the answer could not be put together
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, e.d.Int(`SELECT count(*) FROM cart_items WHERE cart_id = $1`, cart.ID))
	require.Equal(t, before, e.d.Str(`SELECT updated_at::text FROM carts WHERE id = $1`, cart.ID))
}

// Every line changes its price while the cart is looked at and changed at once.
func TestViewAndChangeDoNotBlockEachOther(t *testing.T) {
	e := newCartEnv(t)
	cart, err := e.svc.EnsureCart(e.ctx, &e.user, nil)
	require.NoError(t, err)
	var products, variants []string
	for range 6 {
		product, variant := e.d.Variant(cart.TenantID, 500)
		id := variant.String()
		require.NoError(t, e.svc.AddItem(e.ctx, cart.ID.String(), product.String(), &id, 1))
		products, variants = append(products, product.String()), append(variants, id)
	}
	router := chi.NewRouter()
	h := &Handler{Svc: e.svc, Currency: "IDR"}
	router.Get("/{id}", h.Get)
	router.Post("/{id}/items", h.AddItem)
	send := func(method, path, body string) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, "/"+cart.ID.String()+path, strings.NewReader(body)).WithContext(e.ctx))
		assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	for round := range 5 {
		_, err := e.d.Pool.Exec(e.ctx, `UPDATE product_variants SET price = $1 WHERE id = ANY($2::uuid[])`, 1000+round, variants)
		require.NoError(t, err)
		var wg sync.WaitGroup
		for i := range products {
			wg.Go(func() { send(http.MethodGet, "", "") })
			wg.Go(func() {
				send(http.MethodPost, "/items", `{"productId":"`+products[i]+`","variantId":"`+variants[i]+`","qty":1}`)
			})
		}
		wg.Wait()
	}
	require.Equal(t, "6 36", e.d.Str(`SELECT count(*) || ' ' || sum(qty) FROM cart_items WHERE cart_id = $1`, cart.ID))
}
