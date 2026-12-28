package privacy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/mail"
	"github.com/noah-isme/backend-toko/internal/rbac"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

type env struct {
	*testing.T
	d      *fx.DB
	svc    *Service
	h      http.Handler
	tenant pgtype.UUID
	mail   *common.InMemoryEmail
}

func newEnv(t *testing.T) env {
	d := fx.Open(t)
	outbox := &common.InMemoryEmail{}
	store := d.Tenant()
	svc := &Service{Pool: d.Pool, Q: d.Q, Mail: &mail.Mailer{Sender: outbox, Stores: d.Q, Home: store}}
	h, r := &Handler{Svc: svc}, chi.NewRouter()
	r.Get("/privacy", h.Get)
	r.Put("/privacy", h.Update)
	r.Get("/export", h.Export)
	r.Delete("/me", h.Delete)
	return env{T: t, d: d, svc: svc, h: r, tenant: store, mail: outbox}
}

func (e env) exec(sql string, args ...any) {
	e.Helper()
	_, err := e.d.Pool.Exec(context.Background(), sql, args...)
	require.NoError(e, err, sql)
}

func (e env) member(role string) pgtype.UUID {
	e.Helper()
	user, _ := e.d.User()
	e.exec(`INSERT INTO tenant_memberships(tenant_id, user_id, role, status) VALUES ($1, $2, $3, 'ACTIVE')
	        ON CONFLICT (tenant_id, user_id) DO UPDATE SET role = EXCLUDED.role`, e.tenant, user, role)
	return user
}

func (e env) do(user pgtype.UUID, method, path, body string) web.Response {
	e.Helper()
	return web.Do(e, e.h, web.Caller{Tenant: e.tenant, User: user, Role: rbac.RoleCustomer}, method, path, body)
}

func TestPreferences(t *testing.T) {
	e := newEnv(t)
	user := e.member("CUSTOMER")
	defaults := e.do(user, http.MethodGet, "/privacy", "")
	require.Equal(t, false, defaults.Get(t, "data", "marketingEmails"), "marketing needs consent")
	require.Equal(t, false, defaults.Get(t, "data", "analyticsTracking"), "tracking needs consent")
	allowed, err := e.svc.AllowsAnalytics(context.Background(), user)
	require.NoError(t, err)
	require.False(t, allowed)

	choice := `{"marketingEmails":true,"orderUpdates":true,"securityAlerts":true,"profileVisibility":"private","dataProcessing":true,"analyticsTracking":true}`
	saved := e.do(user, http.MethodPut, "/privacy", choice)
	require.Equal(t, http.StatusOK, saved.Status)
	require.JSONEq(t, `{"data":`+strings.Replace(choice, "}", `,"cartReminders":false}`, 1)+`}`, saved.Raw)
	require.JSONEq(t, saved.Raw, e.do(user, http.MethodGet, "/privacy", "").Raw)
	withReminders := e.do(user, http.MethodPut, "/privacy", strings.Replace(choice, "}", `,"cartReminders":true}`, 1))
	require.Equal(t, true, withReminders.Get(t, "data", "cartReminders"))
	older := e.do(user, http.MethodPut, "/privacy", choice)
	require.Equal(t, true, older.Get(t, "data", "cartReminders"), "a client that does not know the choice keeps it")
	allowed, err = e.svc.AllowsAnalytics(context.Background(), user)
	require.NoError(t, err)
	require.True(t, allowed)

	product, _ := e.d.Variant(e.tenant, 1)
	views := func() int { return e.d.Int(`SELECT count(*) FROM user_product_views WHERE user_id = $1`, user) }
	e.exec(`INSERT INTO user_product_views(tenant_id, user_id, product_id) VALUES ($1, $2, $3)`, e.tenant, user, product)
	require.Equal(t, http.StatusOK, e.do(user, http.MethodPut, "/privacy", choice).Status)
	require.Equal(t, 1, views())
	require.Equal(t, http.StatusOK, e.do(user, http.MethodPut, "/privacy", strings.Replace(choice, `"analyticsTracking":true`, `"analyticsTracking":false`, 1)).Status)
	require.Zero(t, views(), "views are forgotten with the consent")
	require.Equal(t, http.StatusBadRequest, e.do(user, http.MethodPut, "/privacy", `{"profileVisibility":"everyone"}`).Status)
	require.Equal(t, http.StatusBadRequest, e.do(user, http.MethodPut, "/privacy", `[`).Status)
	require.Equal(t, "true,true,true,true,false", e.d.Str(
		`SELECT string_agg(preferences->>'analyticsTracking', ',' ORDER BY changed_at) FROM privacy_preference_changes WHERE user_id = $1`, user),
		"every choice is kept")
}

// fill gives a customer data in every part of the shop.
func (e env) fill(user pgtype.UUID) (order fx.Order, returnID string) {
	e.Helper()
	e.exec(`UPDATE users SET email_verified_at = now() WHERE id = $1`, user)
	product, variant := e.d.Variant(e.tenant, 5)
	order = e.d.Order(fx.OrderOpts{
		TenantID: e.tenant, UserID: user, Status: dbgen.OrderStatusDELIVERED,
		PaymentStatus: dbgen.PaymentStatusPAID, PaymentExpiresAt: time.Now(),
	})
	e.exec(`UPDATE orders SET shipping_address = '{"receiverName":"Budi","phone":"0812"}', notes = 'Titip satpam', order_number = 'ORD-1' WHERE id = $1`, order.ID)
	e.d.Proof(order.ID, user, time.Now())
	returnID = e.d.Str(`INSERT INTO returns(tenant_id, order_id, user_id, status, reason, notes) VALUES ($1, $2, $3, 'REFUNDED', 'DAMAGED', 'Kardus penyok') RETURNING id::text`, e.tenant, order.ID, user)
	e.exec(`INSERT INTO refunds(tenant_id, return_id, order_id, provider, provider_ref, amount, status, settled_at) VALUES ($1, $2, $3, 'manual', 'r-1', 1000, 'SUCCEEDED', now())`, e.tenant, returnID, order.ID)
	e.exec(`INSERT INTO domain_events(tenant_id, topic, aggregate_id, payload) VALUES ($1, 'cart.reminder', gen_random_uuid(), jsonb_build_object('email', 'budi@example.test', 'userId', $2::uuid))`, e.tenant, user)
	e.exec(`INSERT INTO domain_events(tenant_id, topic, aggregate_id, payload) VALUES ($1, 'order.paid', $2, '{"email":"budi@example.test","orderNumber":"ORD-1"}')`, e.tenant, order.ID)
	voucher := e.d.Str(`INSERT INTO vouchers(tenant_id, code, kind, value, valid_from, valid_to) VALUES ($1, 'P-' || left(gen_random_uuid()::text, 8), 'fixed_amount', 1000, now() - interval '1 day', now() + interval '1 day') RETURNING id::text`, e.tenant)
	e.exec(`INSERT INTO voucher_usages(voucher_id, user_id, order_id, amount) VALUES ($1, $2, $3, 1000)`, voucher, user, order.ID)
	cart := e.d.Str(`INSERT INTO carts(tenant_id, user_id) VALUES ($1, $2) RETURNING id::text`, e.tenant, user)
	e.exec(`INSERT INTO cart_items(cart_id, product_id, variant_id, title, slug, qty, unit_price, subtotal) VALUES ($1, $2, $3, 'Kopi', 'kopi', 1, 1000, 1000)`, cart, product, variant)
	e.exec(`INSERT INTO addresses(user_id, receiver_name, phone, city) VALUES ($1, 'Budi', '0812', 'Kediri')`, user)
	e.exec(`INSERT INTO favorites(tenant_id, user_id, product_id) VALUES ($1, $2, $3)`, e.tenant, user, product)
	review := e.d.Str(`INSERT INTO reviews(tenant_id, user_id, product_id, rating, comment) VALUES ($1, $2, $3, 5, 'Enak') RETURNING id::text`, e.tenant, user, product)
	e.exec(`INSERT INTO review_votes(review_id, user_id) VALUES ($1, $2)`, review, user)
	question := e.d.Str(`INSERT INTO product_questions(tenant_id, product_id, user_id, question) VALUES ($1, $2, $3, 'Arabika?') RETURNING id::text`, e.tenant, product, user)
	e.exec(`INSERT INTO question_votes(question_id, user_id) VALUES ($1, $2)`, question, user)
	ticket := e.d.Str(`INSERT INTO support_tickets(tenant_id, user_id, subject, status, priority) VALUES ($1, $2, 'Resi', 'OPEN', 'NORMAL') RETURNING id::text`, e.tenant, user)
	e.exec(`INSERT INTO support_messages(ticket_id, author_id, body) VALUES ($1, $2, 'Sudah dikirim?')`, ticket, user)
	e.exec(`INSERT INTO loyalty_profiles(user_id, points, tier) VALUES ($1, 10, 'bronze')`, user)
	e.exec(`INSERT INTO loyalty_transactions(user_id, type, points, balance, description) VALUES ($1, 'earned', 10, 10, 'Belanja')`, user)
	e.exec(`INSERT INTO notifications(tenant_id, user_id, type, title, body) VALUES ($1, $2, 'order_paid', 'Lunas', 'Terima kasih')`, e.tenant, user)
	e.exec(`INSERT INTO product_alert_subscriptions(tenant_id, user_id, product_id, alert_type) VALUES ($1, $2, $3, 'BACK_IN_STOCK')`, e.tenant, user, product)
	e.exec(`INSERT INTO saved_searches(tenant_id, user_id, name, filters) VALUES ($1, $2, 'Kopi', '{}')`, e.tenant, user)
	e.exec(`INSERT INTO search_history(tenant_id, user_id, query) VALUES ($1, $2, 'kopi')`, e.tenant, user)
	e.exec(`INSERT INTO referral_codes(tenant_id, user_id, code) VALUES ($1, $2, 'BUDI7K2')`, e.tenant, user)
	e.exec(`INSERT INTO referrals(tenant_id, referrer_id, referee_id) VALUES ($1, $2, $3)`, e.tenant, user, e.member("CUSTOMER"))
	e.exec(`INSERT INTO referrals(tenant_id, referrer_id, referee_id) VALUES ($1, $2, $3)`, e.tenant, e.member("CUSTOMER"), user)
	e.exec(`INSERT INTO loyalty_order_points(order_id, tenant_id, user_id, earned) VALUES ($1, $2, $3, 10)`, order.ID, e.tenant, user)
	e.exec(`INSERT INTO marketing_messages(tenant_id, user_id, kind) VALUES ($1, $2, 'cart.reminder')`, e.tenant, user)
	e.exec(`INSERT INTO user_product_views(tenant_id, user_id, product_id) VALUES ($1, $2, $3)`, e.tenant, user, product)
	e.exec(`INSERT INTO user_recommendation_cache(tenant_id, user_id, recommendation_type, product_ids, expires_at) VALUES ($1, $2, 'personalized', '{}', now())`, e.tenant, user)
	e.exec(`INSERT INTO newsletter_subscribers(tenant_id, email, status) SELECT $1, email, 'SUBSCRIBED' FROM users WHERE id = $2`, e.tenant, user)
	e.exec(`INSERT INTO push_preferences(user_id) VALUES ($1)`, user)
	e.exec(`INSERT INTO push_subscriptions(user_id, endpoint, p256dh, auth) VALUES ($1::uuid, 'https://push.example/' || $1::text, 'k', 'a')`, user)
	e.exec(`INSERT INTO sessions(user_id, refresh_token, ip, expires_at) VALUES ($1::uuid, 'h-' || $1::text, '203.0.113.9', now() + interval '1 day')`, user)
	e.exec(`INSERT INTO audit_logs(actor_kind, actor_user_id, action, resource_type, method, path, status) VALUES ('user', $1, 'x', 'auth', 'GET', '/x', 200)`, user)
	e.Cleanup(func() {
		_, _ = e.d.Pool.Exec(context.Background(), `DELETE FROM audit_logs WHERE actor_user_id = $1`, user)
	})
	choice := Defaults()
	choice.AnalyticsTracking = true // or the viewed products are deleted
	require.NoError(e, e.svc.Save(context.Background(), user, choice))
	return order, returnID
}

func TestExport(t *testing.T) {
	e := newEnv(t)
	user := e.member("CUSTOMER")
	order, _ := e.fill(user)
	other := e.member("CUSTOMER")
	e.exec(`INSERT INTO addresses(user_id, receiver_name) VALUES ($1, 'Somebody else')`, other)

	res := e.do(user, http.MethodGet, "/export", "")
	require.Equal(t, http.StatusOK, res.Status, res.Raw)
	data := res.Get(t, "data").(map[string]any)
	for _, section := range exportSections {
		switch section.key {
		case "answers", "supportAnswers": // written by staff
			require.Equal(t, []any{}, data[section.key], section.key)
		default:
			require.NotEmpty(t, data[section.key], section.key)
		}
	}
	require.Equal(t, fx.UUIDString(order.ID), res.Get(t, "data", "orders", 0, "id"))
	require.Equal(t, "Budi", res.Get(t, "data", "orders", 0, "shippingAddress", "receiverName"))
	require.Equal(t, "proof.png", res.Get(t, "data", "orders", 0, "paymentProofs", 0, "filename"))
	require.NotContains(t, res.Raw, "Somebody else")
	require.NotContains(t, res.Raw, "password")
	require.NotContains(t, res.Raw, "h-"+fx.UUIDString(user), "tokens are not data about the person")

	empty := e.do(other, http.MethodGet, "/export", "")
	require.Equal(t, []any{}, empty.Get(t, "data", "orders"))
}

// Nobody can fill the memory of the server with an export.
func TestExportOfVeryMuchIsCut(t *testing.T) {
	e := newEnv(t)
	user := e.member("CUSTOMER")
	e.fill(user)
	require.Equal(t, []any{}, e.do(user, http.MethodGet, "/export", "").Get(t, "data", "incomplete"))
	e.exec(`WITH s AS (INSERT INTO support_tickets(tenant_id, user_id, subject) VALUES ($1, $2, 'long') RETURNING id)
	        INSERT INTO support_messages(ticket_id, author_id, body) SELECT s.id, $2, repeat('x', 10000) FROM s, generate_series(1, 1000)`, e.tenant, user)
	e.exec(`INSERT INTO search_history(tenant_id, user_id, query) SELECT $1, $2, 'shoes ' || n FROM generate_series(1, 20005) n`, e.tenant, user)
	res := e.do(user, http.MethodGet, "/export", "")
	require.Equal(t, []any{"supportTickets", "searchHistory"}, res.Get(t, "data", "incomplete"))
	require.Less(t, len(res.Raw), maxExportSize)
	require.Greater(t, len(res.Raw), 3_000_000, "as much as fits is there")
	require.Len(t, res.Get(t, "data", "searchHistory"), maxExportRows)
	require.NotEmpty(t, res.Get(t, "data", "reviews"))

	// Many tickets with a little each, which together are too much.
	e.exec(`WITH s AS (INSERT INTO support_tickets(tenant_id, user_id, subject) SELECT $1, $2, 'many' FROM generate_series(1, 300) RETURNING id)
	        INSERT INTO support_messages(ticket_id, author_id, body) SELECT s.id, $2, repeat('x', 10000) FROM s, generate_series(1, 2)`, e.tenant, user)
	require.Contains(t, e.do(user, http.MethodGet, "/export", "").Get(t, "data", "incomplete"), "supportTickets")
}

// TestExportCoversEveryTable fails when a new table refers to a user and nobody
// has decided whether it belongs in the export.
func TestExportCoversEveryTable(t *testing.T) {
	e := newEnv(t)
	notExported := map[string]string{
		"password_resets":           "short-lived token",
		"email_verifications":       "short-lived token",
		"user_two_factor":           "secret; the profile tells that it is on",
		"user_recovery_codes":       "secret",
		"user_recommendation_cache": "copy, derived from other tables",
	}
	var sql strings.Builder
	for _, section := range exportSections {
		sql.WriteString(section.sql)
	}
	rows, err := e.d.Pool.Query(context.Background(), `
		SELECT DISTINCT table_name::text FROM information_schema.columns
		WHERE table_schema = 'public' AND column_name IN ('user_id', 'actor_user_id', 'author_id', 'answered_by', 'referrer_id', 'referee_id')`)
	require.NoError(t, err)
	defer rows.Close()
	var missing []string
	for rows.Next() {
		var table string
		require.NoError(t, rows.Scan(&table))
		if notExported[table] == "" && !strings.Contains(sql.String(), " "+table+" ") {
			missing = append(missing, table)
		}
	}
	sort.Strings(missing)
	require.Empty(t, missing, "add these tables to exportSections, and to Delete when the user has no foreign key there")
}

func TestDelete(t *testing.T) {
	e := newEnv(t)
	user := e.member("CUSTOMER")
	email := e.d.Str(`SELECT email::text FROM users WHERE id = $1`, user)
	order, returnID := e.fill(user)
	e.exec(`UPDATE users SET locale = 'en' WHERE id = $1`, user)
	e.exec(`UPDATE tenants SET name = 'Toko Kopi' WHERE id = $1`, e.tenant)

	// Events about a parcel and an alert carry the address too. Those of others stay.
	other := e.member("CUSTOMER")
	otherOrder := e.d.Order(fx.OrderOpts{TenantID: e.tenant, UserID: other, Status: dbgen.OrderStatusDELIVERED})
	shipment := func(order fx.Order) string {
		return e.d.Str(`INSERT INTO shipments(order_id, tenant_id, status) VALUES ($1, $2, 'DELIVERED') RETURNING id::text`, order.ID, e.tenant)
	}
	alert := e.d.Str(`SELECT id::text FROM product_alert_subscriptions WHERE user_id = $1`, user)
	for _, aggregate := range []string{shipment(order), alert, shipment(otherOrder)} {
		e.exec(`INSERT INTO domain_events(tenant_id, topic, aggregate_id, payload) VALUES ($1, 'test', $2, '{"email":"budi@example.test"}')`, e.tenant, aggregate)
	}
	e.Cleanup(func() { e.exec(`DELETE FROM domain_events WHERE tenant_id = $1 AND topic = 'test'`, e.tenant) })

	for _, sql := range []string{
		`UPDATE payments SET provider_payload = '{"payer_email":"budi@example.test","transaction_id":"t-1"}' WHERE order_id = $1`,
		`INSERT INTO payment_events(payment_id, status, payload) SELECT id, 'PAID', '{"customer_details":{"email":"budi@example.test"},"transaction_id":"t-1"}' FROM payments WHERE order_id = $1`,
	} {
		e.exec(sql, order.ID)
	}

	require.Equal(t, http.StatusNoContent, e.do(user, http.MethodDelete, "/me", "").Status)
	require.Equal(t, `{"transaction_id": "t-1"}`, e.d.Str(`SELECT provider_payload::text FROM payments WHERE order_id = $1`, order.ID))
	require.Zero(t, e.d.Int(`SELECT count(*) FROM payment_events e JOIN payments p ON p.id = e.payment_id WHERE p.order_id = $1 AND e.payload::text LIKE '%budi@%'`, order.ID))
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM domain_events WHERE tenant_id = $1 AND topic = 'test' AND payload ? 'email'`, e.tenant))
	require.Len(t, e.mail.Outbox, 1)
	require.Equal(t, email, e.mail.Outbox[0].To)
	require.Equal(t, "Your account was deleted", e.mail.Outbox[0].Subject)
	require.Contains(t, e.mail.Outbox[0].Text, "Toko Kopi")

	// The books are complete, without the person.
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM orders WHERE id = $1 AND user_id IS NULL AND shipping_address IS NULL AND notes IS NULL`, order.ID))
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM payments WHERE order_id = $1`, order.ID))
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM payment_proofs WHERE order_id = $1 AND user_id IS NULL`, order.ID))
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM returns WHERE id = $1 AND user_id IS NULL AND notes IS NULL`, returnID))
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM refunds WHERE return_id = $1`, returnID))
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM voucher_usages WHERE order_id = $1 AND user_id IS NULL`, order.ID))
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM domain_events WHERE aggregate_id = $1 AND NOT payload ? 'email' AND payload ? 'orderNumber'`, order.ID))
	require.Zero(t, e.d.Int(`SELECT count(*) FROM newsletter_subscribers WHERE email = $1`, email))

	// Nothing else still names the user. The audit log stays for security.
	rows, err := e.d.Pool.Query(context.Background(), `
		SELECT table_name::text, column_name::text FROM information_schema.columns
		WHERE table_schema = 'public' AND udt_name = 'uuid' AND column_name IN ('user_id', 'author_id', 'answered_by', 'referrer_id', 'referee_id')`)
	require.NoError(t, err)
	var columns [][2]string
	for rows.Next() {
		var c [2]string
		require.NoError(t, rows.Scan(&c[0], &c[1]))
		columns = append(columns, c)
	}
	require.NoError(t, rows.Err())
	for _, c := range columns {
		require.Zero(t, e.d.Int(`SELECT count(*) FROM `+c[0]+` WHERE `+c[1]+` = $1`, user), "%s.%s", c[0], c[1])
	}
	require.Equal(t, http.StatusUnauthorized, e.do(user, http.MethodDelete, "/me", "").Status)
	require.Len(t, e.mail.Outbox, 1, "no second mail")
	require.Equal(t, http.StatusNotFound, e.do(user, http.MethodGet, "/export", "").Status)
}

// Anybody can register an address. Until its owner confirms it, what the address did
// without an account is not the account's.
func TestUnconfirmedAddressKeepsItsNewsletter(t *testing.T) {
	e := newEnv(t)
	user := e.member("CUSTOMER")
	e.exec(`UPDATE users SET email_verified_at = NULL WHERE id = $1`, user)
	email := e.d.Str(`SELECT email::text FROM users WHERE id = $1`, user)
	e.exec(`INSERT INTO newsletter_subscribers(tenant_id, email) VALUES ($1, $2)`, e.tenant, email)
	require.Equal(t, []any{}, e.do(user, http.MethodGet, "/export", "").Get(t, "data", "newsletter"))
	require.Equal(t, http.StatusNoContent, e.do(user, http.MethodDelete, "/me", "").Status)
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM newsletter_subscribers WHERE email = $1`, email))
	e.exec(`DELETE FROM newsletter_subscribers WHERE email = $1`, email)
}

func TestDeleteWaitsForOpenOrders(t *testing.T) {
	e := newEnv(t)
	for _, status := range []dbgen.OrderStatus{
		dbgen.OrderStatusPENDINGPAYMENT, dbgen.OrderStatusPAID, dbgen.OrderStatusPACKED, dbgen.OrderStatusSHIPPED, dbgen.OrderStatusOUTFORDELIVERY,
	} {
		user := e.member("CUSTOMER")
		order := e.d.Order(fx.OrderOpts{TenantID: e.tenant, UserID: user, Status: status})
		res := e.do(user, http.MethodDelete, "/me", "")
		require.Equal(t, http.StatusConflict, res.Status, status)
		require.Equal(t, "ACCOUNT_HAS_OPEN_ORDERS", res.Code(t))
		require.Equal(t, 1.0, res.Get(t, "error", "details", "orders"))
		require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM orders WHERE id = $1 AND user_id = $2`, order.ID, user))
	}
	user := e.member("CUSTOMER")
	order := e.d.Order(fx.OrderOpts{TenantID: e.tenant, UserID: user, Status: dbgen.OrderStatusDELIVERED})
	e.exec(`INSERT INTO returns(tenant_id, order_id, user_id, status, reason) VALUES ($1, $2, $3, 'REQUESTED', 'DAMAGED')`, e.tenant, order.ID, user)
	require.Equal(t, 1.0, e.do(user, http.MethodDelete, "/me", "").Get(t, "error", "details", "returns"))
	e.exec(`UPDATE returns SET status = 'REJECTED' WHERE order_id = $1`, order.ID)
	require.Equal(t, http.StatusNoContent, e.do(user, http.MethodDelete, "/me", "").Status)
}

func TestDeleteOfStaff(t *testing.T) {
	e := newEnv(t)
	customer, staff := e.member("CUSTOMER"), e.member("SUPPORT")
	product, _ := e.d.Variant(e.tenant, 1)
	question := e.d.Str(`INSERT INTO product_questions(tenant_id, product_id, user_id, question, answer, answered_by, answered_at) VALUES ($1, $2, $3, 'Arabika?', 'Ya', $4, now()) RETURNING id::text`, e.tenant, product, customer, staff)
	ticket := e.d.Str(`INSERT INTO support_tickets(tenant_id, user_id, subject, status, priority) VALUES ($1, $2, 'Resi', 'OPEN', 'NORMAL') RETURNING id::text`, e.tenant, customer)
	e.exec(`INSERT INTO support_messages(ticket_id, author_id, body) VALUES ($1, $2, 'Halo'), ($1, $3, 'Sudah dikirim')`, ticket, customer, staff)

	require.Equal(t, http.StatusNoContent, e.do(staff, http.MethodDelete, "/me", "").Status)
	require.Equal(t, "Ya", e.d.Str(`SELECT answer FROM product_questions WHERE id = $1`, question))
	require.Equal(t, 2, e.d.Int(`SELECT count(*) FROM support_messages WHERE ticket_id = $1`, ticket), "the customer keeps the answers")
}

func TestDeleteKeepsOneOwner(t *testing.T) {
	e := newEnv(t)
	owners := []pgtype.UUID{e.member("OWNER"), e.member("OWNER")}
	errs := make([]error, len(owners))
	var wg sync.WaitGroup
	for i := range owners {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = e.svc.Delete(context.Background(), owners[i]) }()
	}
	wg.Wait()
	refused := 0
	for _, err := range errs {
		if err == nil {
			continue
		}
		var app *common.AppError
		require.True(t, errors.As(err, &app), "%v", err)
		require.Equal(t, "LAST_OWNER", app.Code)
		refused++
	}
	require.Equal(t, 1, refused, "both owners left at the same moment")
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM tenant_memberships WHERE tenant_id = $1 AND role = 'OWNER'`, e.tenant))
}

func TestDefaultsMatchTheirJSON(t *testing.T) {
	raw, err := json.Marshal(Defaults())
	require.NoError(t, err)
	require.JSONEq(t, `{"marketingEmails":false,"orderUpdates":true,"securityAlerts":true,"profileVisibility":"private","dataProcessing":true,"analyticsTracking":false,"cartReminders":false}`, string(raw))
}
