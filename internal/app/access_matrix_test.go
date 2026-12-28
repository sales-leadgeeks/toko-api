package app

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

// The access matrix states who may call every route and proves it against the
// real router, Postgres and Redis. accessRoutes (access_routes_test.go) has at
// least one entry per route; TestAccessRoutesListEveryRoute fails for a route
// without one.
//
// TestAccessMatrix checks each entry in this order:
//
//  1. without a token, and with one that is not valid;
//  2. as a customer, every staff role and the platform administrator, naming ids
//     that do not exist, so nothing but the permission decides;
//  3. as people who may use the route but not this resource (another store's
//     owner, the same customer in another store, another customer of the store):
//     the answer must be the one an id that does not exist gets, hold nothing of
//     the resource, and leave the database as it was;
//  4. as the person it belongs to, with the same request, which must succeed.
//     Without it the third check could pass on a request that is never accepted.

// access says who may call a route.
type access int

const (
	// public routes need no token.
	public access = iota
	// member routes need a signed-in member of the store.
	member
	// staff routes need the permission listed in expectedAdminRoutes.
	staff
	// signed requests carry their own proof (a refresh cookie, a password, a
	// webhook signature), which the token cannot replace: they are sent without
	// it here, and answer 401 to everyone.
	signed
)

// route is one request of the access matrix. A path value, query or body string
// "$name" stands for an id of the resources newWorld creates.
type route struct {
	op     string
	access access
	path   []string
	query  string
	body   any
	file   func(world) (body []byte, contentType string)
	// want is the status for the person the resource belongs to.
	want int
	// foreign is the status for everybody else; 0 means 404 when the request
	// names a resource and want when it does not.
	foreign int
	// owned: the resource belongs to one customer, not to the store.
	owned bool
	// account: the data belongs to the user's account, which is the same in
	// every store.
	account bool
	// global is why a platform administrator sees the data of every store.
	global string
	// fresh: the request ends the account that sends it.
	fresh bool
	// anyOf lists the permissions of a member route that asks for one of them.
	anyOf []rbac.Permission
	// unchecked: the answer need not be in the document (TestDatabaseFaults).
	unchecked bool
}

// namesResource reports whether the request holds an id of newWorld.
func (r route) namesResource() bool {
	raw, _ := json.Marshal([]any{r.path, r.query, r.body})
	rest := strings.NewReplacer("$newEmail", "", "$new", "", "$myAddress", "").Replace(string(raw))
	return r.file != nil || strings.Contains(rest, "$")
}

// world holds the ids of one set of resources of store A.
type world map[string]string

// expand replaces the "$name" strings of a request value. "$new" and "$newEmail"
// are new values on every call, "$myAddress" is an address of the caller.
func (w world) expand(t *testing.T, v any) any {
	t.Helper()
	switch v := v.(type) {
	case string:
		switch v {
		case "$new":
			return w["run"] + "-" + pgfixture.RandSuffix()
		case "$newEmail":
			return pgfixture.RandSuffix() + "-" + w["run"] + "@example.test"
		}
		if name, ok := strings.CutPrefix(v, "$"); ok {
			value, known := w[name]
			require.True(t, known, "newWorld has no %q", v)
			return value
		}
		return v
	case obj:
		out := obj{}
		for k, e := range v {
			out[k] = w.expand(t, e)
		}
		return out
	case list:
		out := make(list, len(v))
		for i, e := range v {
			out[i] = w.expand(t, e)
		}
		return out
	default:
		return v
	}
}

// unknown is a world of ids that do not exist.
func (w world) unknown() world {
	out := world{}
	for name, id := range w {
		switch {
		case strings.HasSuffix(name, "Email"):
			out[name] = "nobody@example.test"
		case len(id) == len(unknownID) && strings.Count(id, "-") == 4:
			out[name] = unknownID
		default:
			out[name] = "NO-SUCH-NAME"
		}
	}
	return out
}

type matrix struct {
	*contract
	storeB string
	// roles are staff of store A by role.
	roles map[rbac.Role]account
	// neighbour is another customer of store A.
	neighbour account
	// rival owns store B, and rivalPlatform also is a platform administrator.
	// customer is a customer of both stores.
	rival, rivalPlatform account
	// addresses holds one address of each account by account id.
	addresses map[string]string
	// fingerprint is the query snapshot runs.
	fingerprint string
}

func newMatrix(c *contract) *matrix {
	m := &matrix{contract: c, storeB: pgfixture.UUIDString(c.db.Tenant()), roles: map[rbac.Role]account{}, addresses: map[string]string{}}
	c.t.Cleanup(func() { c.deleteStore(m.storeB) })
	m.neighbour = c.register("neighbour")
	for _, role := range rbac.AllRoles() {
		m.roles[role] = m.staffAccount("staff-"+string(role), role)
	}
	b := m.in(c.t, m.storeB)
	m.rival, m.rivalPlatform = b.register("rival"), b.register("rival-platform")
	c.exec(`UPDATE tenant_memberships SET role = 'OWNER' WHERE tenant_id = $1`, m.storeB)
	c.exec(`UPDATE users SET roles = '{customer,admin}' WHERE id = $1`, m.rivalPlatform.id)
	c.exec(`INSERT INTO tenant_memberships(tenant_id, user_id, role, status) VALUES ($1, $2, 'CUSTOMER', 'ACTIVE')`, m.storeB, c.customer.id)
	for _, a := range append(slices.Collect(maps.Values(m.roles)), c.customer, c.platform, m.neighbour, m.rival, m.rivalPlatform) {
		m.addresses[a.id] = c.db.Str(`INSERT INTO addresses(user_id, label, receiver_name, phone, country, province, city, postal_code, address_line1, address_line2)
			VALUES ($1, 'Home', 'Own', '0800', 'ID', 'DKI', 'Jakarta', '10110', 'Jl. 1', 'Lt. 2') RETURNING id::text`, a.id)
	}
	c.exec(`UPDATE users SET email_verified_at = now() WHERE id = ANY($1::uuid[])`, append(slices.Collect(maps.Keys(m.addresses)), c.owner.id))
	m.fingerprint = m.fingerprintQuery()
	return m
}

func (m *matrix) staffAccount(name string, role rbac.Role) account {
	a := m.register(name)
	m.exec(`UPDATE tenant_memberships SET role = $2 WHERE user_id = $1`, a.id, role.DB())
	return a
}

// in returns m sending its requests to store, reporting to t.
func (m *matrix) in(t *testing.T, store string) *matrix {
	sub := *m
	sub.contract = m.with(t)
	sub.tenant = store
	return &sub
}

// send sends r with the ids of w and requires one of the wanted statuses.
func (m *matrix) send(r route, w world, as account) response {
	m.t.Helper()
	w = maps.Clone(w)
	w["myAddress"], w["run"] = m.addresses[as.id], m.run
	path := make([]string, len(r.path))
	for i, p := range r.path {
		path[i] = w.expand(m.t, p).(string)
	}
	req := request{op: r.op, path: path, as: as, unchecked: r.unchecked}
	if key, value, ok := strings.Cut(r.query, "="); ok {
		req.query = key + "=" + w.expand(m.t, value).(string)
	}
	if r.file != nil {
		req.raw, req.contentType = r.file(w)
	} else if r.body != nil {
		req.body = w.expand(m.t, r.body)
	}
	return m.call(req)
}

func (r response) code() string {
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.raw, &body)
	return body.Error.Code
}

// refusals are the error codes of a request that is refused for who sends it.
var refusals = []string{"UNAUTHORIZED", "FORBIDDEN", "TENANT_FORBIDDEN"}

func TestAccessMatrix(t *testing.T) {
	m := newMatrix(newContract(t))
	for i, r := range accessRoutes() {
		t.Run(fmt.Sprintf("%s#%d", r.op, i), func(t *testing.T) {
			s := m.in(t, m.tenant)
			s.checkSignIn(r)
			s.checkRoles(r)
			s.checkOwnership(r)
		})
	}
}

func (m *matrix) checkSignIn(r route) {
	m.t.Helper()
	nothing := m.emptyWorld()
	for name, as := range map[string]account{"no token": {}, "invalid token": {token: "x.y.z"}} {
		res := m.send(r, nothing, as)
		switch r.access {
		case member, staff:
			assert.Equal(m.t, http.StatusUnauthorized, res.status, "%s: %s", name, res.raw)
		case signed:
			assert.Equal(m.t, http.StatusUnauthorized, res.status, "%s: %s", name, res.raw)
		case public:
			assert.NotContains(m.t, refusals, res.code(), "%s: %s", name, res.raw)
		}
	}
}

func (m *matrix) checkRoles(r route) {
	m.t.Helper()
	nothing := m.emptyWorld()
	people := map[rbac.Role]account{rbac.RoleCustomer: m.neighbour, "platform-admin": m.platform}
	maps.Copy(people, m.roles)
	for role, as := range people {
		if r.fresh {
			as = m.register("fresh-" + pgfixture.RandSuffix())
		}
		res := m.send(r, nothing, as)
		switch {
		case r.access == signed:
			assert.Equal(m.t, http.StatusUnauthorized, res.status, "%s: %s", role, res.raw)
		case m.allows(r, role):
			assert.NotContains(m.t, refusals, res.code(), "%s: %s", role, res.raw)
		default:
			assert.Equal(m.t, http.StatusForbidden, res.status, "%s: %s", role, res.raw)
			assert.Equal(m.t, "FORBIDDEN", res.code(), "%s: %s", role, res.raw)
		}
	}
	if r.access != member && r.access != staff {
		return
	}
	// Staff of store A have no say in store B.
	res := m.in(m.t, m.storeB).send(r, nothing, m.roles[rbac.RoleOwner])
	assert.Equal(m.t, http.StatusForbidden, res.status, "not a member: %s", res.raw)
	assert.Equal(m.t, "TENANT_FORBIDDEN", res.code(), "not a member: %s", res.raw)
}

func (m *matrix) allows(r route, role rbac.Role) bool {
	if role == "platform-admin" {
		return true // also the owner of store A
	}
	if len(r.anyOf) > 0 {
		return slices.ContainsFunc(r.anyOf, role.Has)
	}
	if r.access != staff {
		return true
	}
	guard := expectedAdminRoutes[r.op]
	return guard != platformGuard && !slices.ContainsFunc(strings.Split(guard, "+"), func(p string) bool {
		return !role.Has(rbac.Permission(p))
	})
}

type stranger struct {
	name  string
	store string
	as    account
	// self: the stranger is the owner of the resource, in another store.
	self bool
}

func (m *matrix) strangers(r route) []stranger {
	out := []stranger{{name: "owner of another store", store: m.storeB, as: m.rival}}
	if expectedAdminRoutes[r.op] == platformGuard {
		out[0].as = m.rivalPlatform
	}
	if r.access != staff && !r.account && len(r.anyOf) == 0 {
		out = append(out, stranger{name: "same customer in another store", store: m.storeB, as: m.customer, self: true})
	}
	if r.owned {
		out = append(out, stranger{name: "another customer", store: m.tenant, as: m.neighbour})
		out = append(out, stranger{name: "staff of the store", store: m.tenant, as: m.roles[rbac.RoleOwner]})
	}
	return out
}

func (m *matrix) checkOwnership(r route) {
	m.t.Helper()
	if r.access == signed {
		return
	}
	w := m.newWorld()
	defer m.deleteStore(m.tenant) // keeps the next snapshots small
	want := r.foreign
	if want == 0 {
		if want = r.want; r.namesResource() {
			want = http.StatusNotFound
		}
	}
	strangers := m.strangers(r)
	if r.global != "" {
		strangers = nil
	}
	before := m.snapshot()
	for _, who := range strangers {
		if r.fresh {
			who.as = m.in(m.t, who.store).register("fresh-" + pgfixture.RandSuffix())
		}
		there := m.in(m.t, who.store)
		var baseline response
		if r.namesResource() {
			baseline = there.send(r, w.unknown(), who.as)
		}
		res := there.send(r, w, who.as)
		assert.Equal(m.t, want, res.status, "%s: %s", who.name, res.raw)
		if r.namesResource() {
			assert.Equal(m.t, answer(baseline, w), answer(res, w), "%s: the answer must be the one for an unknown id", who.name)
		}
		for name, id := range w {
			// An error may repeat an id of the request; the comparison above
			// covers those answers.
			if !strings.Contains(res.request, id) {
				assert.NotContains(m.t, string(res.raw), id, "%s: the answer holds %s", who.name, name)
			}
		}
		assert.NotContains(m.t, string(res.raw), m.tenant, "%s: the answer holds the store id", who.name)
		if !who.self {
			assert.NotContains(m.t, string(res.raw), m.customer.email, "%s: the answer holds the customer's email", who.name)
		}
		after := m.snapshot()
		for table, rows := range after {
			assert.Equal(m.t, before[table], rows, "%s: rows of %s changed", who.name, table)
		}
		before = after
	}

	res := m.send(r, w, m.rightful(r))
	assert.Equal(m.t, r.want, res.status, "the person it belongs to: %s", res.raw)
}

// rightful is the person whose request succeeds.
func (m *matrix) rightful(r route) account {
	switch {
	case r.fresh:
		return m.register("fresh-" + pgfixture.RandSuffix())
	case r.access == staff && expectedAdminRoutes[r.op] == platformGuard:
		return m.platform
	case r.access == staff, len(r.anyOf) > 0:
		return m.owner
	}
	return m.customer
}

// answer is a response without the ids the request named.
func answer(r response, w world) string {
	text := string(r.raw)
	for _, ids := range []world{w, w.unknown()} {
		for _, id := range ids {
			if strings.Contains(r.request, id) {
				text = strings.ReplaceAll(text, id, "$")
			}
		}
	}
	return fmt.Sprintf("%d %s", r.status, text)
}

// childTables are the tables without tenant_id that hold rows of a store, with
// the condition that selects them.
var childTables = map[string]string{
	"bundle_items":           `bundle_id IN (SELECT id FROM bundles WHERE tenant_id = $1)`,
	"cart_bundles":           `cart_id IN (SELECT id FROM carts WHERE tenant_id = $1)`,
	"cart_items":             `cart_id IN (SELECT id FROM carts WHERE tenant_id = $1)`,
	"order_bundles":          `order_id IN (SELECT id FROM orders WHERE tenant_id = $1)`,
	"flash_sale_items":       `campaign_id IN (SELECT id FROM flash_sale_campaigns WHERE tenant_id = $1)`,
	"flash_sale_order_items": `order_id IN (SELECT id FROM orders WHERE tenant_id = $1)`,
	"order_items":            `order_id IN (SELECT id FROM orders WHERE tenant_id = $1)`,
	"payment_events":         `payment_id IN (SELECT id FROM payments WHERE tenant_id = $1)`,
	"payment_proofs":         `order_id IN (SELECT id FROM orders WHERE tenant_id = $1)`,
	"product_images":         `product_id IN (SELECT id FROM products WHERE tenant_id = $1)`,
	"product_specs":          `product_id IN (SELECT id FROM products WHERE tenant_id = $1)`,
	"question_votes":         `question_id IN (SELECT id FROM product_questions WHERE tenant_id = $1)`,
	"review_photos":          `review_id IN (SELECT id FROM reviews WHERE tenant_id = $1)`,
	"review_votes":           `review_id IN (SELECT id FROM reviews WHERE tenant_id = $1)`,
	"session_used_tokens":    `session_id IN (SELECT id FROM sessions WHERE user_id = $2)`,
	"shipment_events":        `shipment_id IN (SELECT id FROM shipments WHERE tenant_id = $1)`,
	"support_messages":       `ticket_id IN (SELECT id FROM support_tickets WHERE tenant_id = $1)`,
	"tenants":                `id = $1`,
	"voucher_usages":         `order_id IN (SELECT id FROM orders WHERE tenant_id = $1)`,
	"webhook_dlq":            `delivery_id IN (SELECT d.id FROM webhook_deliveries d JOIN webhook_endpoints e ON e.id = d.endpoint_id WHERE e.tenant_id = $1)`,
}

// accountTables hold rows of a user's account.
var accountTables = map[string]string{
	"addresses":                  "user_id",
	"email_verifications":        "user_id",
	"loyalty_profiles":           "user_id",
	"loyalty_transactions":       "user_id",
	"password_resets":            "user_id",
	"privacy_preference_changes": "user_id",
	"push_preferences":           "user_id",
	"push_subscriptions":         "user_id",
	"sessions":                   "user_id",
	"user_privacy_preferences":   "user_id",
	"user_recovery_codes":        "user_id",
	"user_two_factor":            "user_id",
	"users":                      "id",
}

// sharedTables hold no rows of a store or a user, or only logs of requests.
var sharedTables = []string{"audit_logs", "loyalty_rewards", "media_deletions", "order_number_counters", "plans", "queue_dlq", "schema_migrations"}

// fingerprintQuery builds a query for one checksum per table over the rows of
// store A ($1) and of its customer's account ($2). A new table has to be added to
// one of the lists above unless it has a tenant_id.
func (m *matrix) fingerprintQuery() string {
	m.t.Helper()
	rows, err := m.db.Pool.Query(context.Background(), `
		SELECT t.table_name, EXISTS (
			SELECT 1 FROM information_schema.columns c
			WHERE c.table_schema = t.table_schema AND c.table_name = t.table_name AND c.column_name = 'tenant_id')
		FROM information_schema.tables t
		WHERE t.table_schema = 'public' AND t.table_type = 'BASE TABLE' ORDER BY 1`)
	require.NoError(m.t, err)
	defer rows.Close() // or the pool never closes after a failure below
	var parts []string
	for rows.Next() {
		var table string
		var tenantOwned bool
		require.NoError(m.t, rows.Scan(&table, &tenantOwned))
		where, child := childTables[table]
		column, ofAccount := accountTables[table]
		switch {
		case tenantOwned:
			where = `tenant_id = $1`
		case child:
		case ofAccount:
			where = column + ` = $2`
		case slices.Contains(sharedTables, table):
			continue
		default:
			m.t.Fatalf("table %s is new: say in access_matrix_test.go whose rows it holds", table)
		}
		parts = append(parts, fmt.Sprintf(`SELECT '%s', COALESCE(md5(string_agg(r::text, '|' ORDER BY r::text)), '') FROM %s r WHERE %s`, table, table, where))
	}
	require.NoError(m.t, rows.Err())
	return strings.Join(parts, " UNION ALL ") + ` UNION ALL SELECT '', md5($1::uuid::text || $2::uuid::text)`
}

func (m *matrix) snapshot() map[string]string {
	m.t.Helper()
	sums, err := m.db.Pool.Query(context.Background(), m.fingerprint, m.tenant, m.customer.id)
	require.NoError(m.t, err)
	defer sums.Close()
	out := map[string]string{}
	for sums.Next() {
		var table, sum string
		require.NoError(m.t, sums.Scan(&table, &sum))
		out[table] = sum
	}
	require.NoError(m.t, sums.Err())
	return out
}

// worldNames are the names newWorld fills in.
var worldNames = world{
	"address": unknownID, "alert": unknownID, "approvedReturn": unknownID, "brand": unknownID, "bundle": unknownID, "variant2": unknownID, "campaign": unknownID,
	"captured": unknownID, "cart": unknownID, "category": unknownID, "colleague": unknownID, "delivery": unknownID,
	"guestCart": unknownID, "image": unknownID, "proof": unknownID, "savedSearch": unknownID, "item": unknownID, "memberEmail": "nobody@example.test", "notification": unknownID,
	"experiment": "NO-SUCH-NAME", "flag": "NO-SUCH-NAME", "order": unknownID, "paid": unknownID, "pending": unknownID, "product": unknownID, "question": unknownID,
	"return": unknownID, "review": unknownID, "reviewed": unknownID, "sku": "NO-SUCH-NAME", "slug": "NO-SUCH-NAME",
	"spareBrand": unknownID, "spareCategory": unknownID, "spareProduct": unknownID, "ticket": unknownID,
	"variant": unknownID, "voucher": "NO-SUCH-NAME", "webhook": unknownID,
}

func (m *matrix) emptyWorld() world { return maps.Clone(worldNames) }

// newWorld creates one resource of every kind in store A, for its customer
// where it belongs to one.
func (m *matrix) newWorld() world {
	m.t.Helper()
	uid := func(id string) (out pgtype.UUID) {
		require.NoError(m.t, out.Scan(id))
		return out
	}
	db, store, user := m.db, uid(m.tenant), uid(m.customer.id)
	str := pgfixture.UUIDString
	insert := func(sql string, args ...any) string { return db.Str(sql+` RETURNING id::text`, args...) }
	suffix := pgfixture.RandSuffix()
	w := world{"sku": "SKU-" + suffix, "slug": "item-" + suffix, "voucher": "V" + strings.ToUpper(suffix), "memberEmail": "member-" + suffix + "-" + m.run + "@example.test"}

	w["category"] = insert(`INSERT INTO categories(name, slug, tenant_id) VALUES ('Shirts', $1, $2)`, "cat-"+suffix, store)
	w["spareCategory"] = insert(`INSERT INTO categories(name, slug, tenant_id) VALUES ('Spare', $1, $2)`, "spare-"+suffix, store)
	w["brand"] = insert(`INSERT INTO brands(name, slug, tenant_id) VALUES ($1, $1, $2)`, "brand-"+suffix, store)
	w["spareBrand"] = insert(`INSERT INTO brands(name, slug, tenant_id) VALUES ($1, $1, $2)`, "spare-"+suffix, store)
	product, variant := db.Variant(store, 50)
	w["product"], w["variant"] = str(product), str(variant)
	m.exec(`UPDATE products SET slug = $2, category_id = $3, brand_id = $4 WHERE id = $1`, product, w["slug"], w["category"], w["brand"])
	m.exec(`UPDATE product_variants SET sku = $2 WHERE id = $1`, variant, w["sku"])
	reviewed, reviewedVariant := db.Variant(store, 5)
	spare, _ := db.Variant(store, 5)
	w["reviewed"], w["spareProduct"] = str(reviewed), str(spare)

	cart, address := db.Cart(store, user, pgfixture.CartLine{ProductID: product, VariantID: variant, Title: "Item", Qty: 1})
	w["cart"], w["address"] = str(cart), str(address)
	m.exec(`UPDATE addresses SET label = 'Home', address_line2 = 'Lt. 2' WHERE id = $1`, address)
	w["item"] = db.Str(`SELECT id::text FROM cart_items WHERE cart_id = $1`, cart)
	w["guestCart"] = insert(`INSERT INTO carts(anon_id, tenant_id) VALUES ($1, $2)`, "guest-"+suffix, store)
	m.exec(`INSERT INTO cart_items(cart_id, product_id, variant_id, title, slug, qty, unit_price, subtotal) VALUES ($1, $2, $3, 'Item', 'item', 1, 10000, 10000)`, w["guestCart"], product, variant)

	order := func(status dbgen.OrderStatus, paid dbgen.PaymentStatus) pgfixture.Order {
		return db.Order(pgfixture.OrderOpts{
			TenantID: store, UserID: user, Status: status, PaymentStatus: paid, PaymentExpiresAt: time.Now().Add(time.Hour),
			ReservationExpiresAt: time.Now().Add(time.Hour), Lines: []pgfixture.Line{{ProductID: product, VariantID: variant, Qty: 1}},
		})
	}
	delivered := order(dbgen.OrderStatusDELIVERED, dbgen.PaymentStatusPAID)
	refundable := order(dbgen.OrderStatusDELIVERED, dbgen.PaymentStatusPAID)
	m.exec(`UPDATE orders SET shipping_address = '{"receiverName":"IT","phone":"0800","country":"ID","province":"DKI","city":"Jakarta","postalCode":"10110","addressLine1":"Jl. 1","addressLine2":""}' WHERE tenant_id = $1`, store)
	w["order"] = str(delivered.ID)
	w["pending"] = str(order(dbgen.OrderStatusPENDINGPAYMENT, dbgen.PaymentStatusPENDING).ID)
	w["paid"] = str(order(dbgen.OrderStatusPAID, dbgen.PaymentStatusPAID).ID)
	w["captured"] = str(order(dbgen.OrderStatusCANCELLED, dbgen.PaymentStatusPAID).PaymentID)
	m.exec(`INSERT INTO shipments(order_id, tenant_id, status, courier, tracking_number, last_event_at) VALUES ($1, $2, 'DELIVERED', 'jne', $3, now())`, delivered.ID, store, "JNE"+suffix)
	w["return"] = insert(`INSERT INTO returns(tenant_id, order_id, user_id, reason) VALUES ($1, $2, $3, 'Damaged')`, store, delivered.ID, user)
	w["approvedReturn"] = insert(`INSERT INTO returns(tenant_id, order_id, user_id, reason, status) VALUES ($1, $2, $3, 'Damaged', 'APPROVED')`, store, refundable.ID, user)

	w["proof"] = insert(`INSERT INTO payment_proofs(order_id, user_id, filename, content_type, content) VALUES ($1, $2, 'proof.png', 'image/png', '\x89504e470d0a1a0a')`, w["pending"], user)
	w["image"] = insert(`INSERT INTO product_images(product_id, url) VALUES ($1, 'https://img.example.test/a.jpg')`, product)
	w["savedSearch"] = insert(`INSERT INTO saved_searches(tenant_id, user_id, name, filters) VALUES ($1, $2, 'Shirts', '{"query": "shirt"}')`, store, user)
	w["ticket"] = insert(`INSERT INTO support_tickets(tenant_id, user_id, subject) VALUES ($1, $2, 'Question')`, store, user)
	m.exec(`INSERT INTO support_messages(ticket_id, author_id, body) VALUES ($1, $2, 'Hello')`, w["ticket"], user)
	w["notification"] = insert(`INSERT INTO notifications(user_id, tenant_id, type, title) VALUES ($1, $2, 'order_paid', 'Paid')`, user, store)
	w["alert"] = insert(`INSERT INTO product_alert_subscriptions(tenant_id, user_id, product_id, alert_type, price_at_subscribe) VALUES ($1, $2, $3, 'PRICE_DROP', 1)`, store, user, reviewed)
	m.exec(`INSERT INTO favorites(user_id, product_id, tenant_id) VALUES ($1, $2, $3)`, user, reviewed, store)
	m.exec(`INSERT INTO reviews(product_id, user_id, rating, comment, tenant_id) VALUES ($1, $2, 5, 'Good', $3)`, reviewed, user, store)
	w["review"] = insert(`INSERT INTO reviews(product_id, user_id, rating, comment, tenant_id) VALUES ($1, $2, 4, 'Fine', $3)`, product, m.owner.id, store)
	w["question"] = insert(`INSERT INTO product_questions(product_id, user_id, question, tenant_id) VALUES ($1, $2, 'Does it shrink?', $3)`, product, user, store)
	m.exec(`INSERT INTO newsletter_subscribers(tenant_id, email) VALUES ($1, $2)`, store, w["memberEmail"])

	m.exec(`INSERT INTO vouchers(code, value, kind, tenant_id) VALUES ($1, 1000, 'fixed_amount', $2)`, w["voucher"], store)
	w["campaign"] = insert(`INSERT INTO flash_sale_campaigns(tenant_id, name, slug, status, starts_at, ends_at) VALUES ($1, 'Sale', $2, 'ACTIVE', now() - interval '1 hour', now() + interval '1 hour')`, store, "sale-"+suffix)
	m.exec(`INSERT INTO flash_sale_items(campaign_id, product_id, sale_price, stock_limit) VALUES ($1, $2, 5000, 10)`, w["campaign"], product)

	w["variant2"] = str(reviewedVariant)
	w["bundle"] = insert(`INSERT INTO bundles(tenant_id, name, price) VALUES ($1, 'Set', 15000)`, store)
	m.exec(`INSERT INTO bundle_items(bundle_id, variant_id, qty) VALUES ($1, $2, 1), ($1, $3, 1)`, w["bundle"], variant, reviewedVariant)
	m.exec(`INSERT INTO product_price_tiers(product_id, tenant_id, min_qty, unit_price) VALUES ($1, $2, 5, 9000)`, product, store)
	m.exec(`INSERT INTO loyalty_programs(tenant_id, enabled, config) VALUES ($1, true, '{
		"earning": {"pointsPerAmount": 1, "amount": 1000}, "tiers": [{"name": "bronze", "minLifetimePoints": 0, "multiplierBps": 10000}],
		"referral": {"enabled": true, "rewardPoints": 250, "minOrderAmount": 50000, "holdDays": 14, "limit": 20}}')
		ON CONFLICT (tenant_id) DO UPDATE SET enabled = true, config = EXCLUDED.config`, store)
	m.exec(`INSERT INTO referral_codes(tenant_id, user_id, code) VALUES ($1, $2, $3) ON CONFLICT (tenant_id, user_id) DO NOTHING`, store, user, strings.ToUpper(suffix[:8]))

	w["flag"], w["experiment"] = "flag-"+suffix, "experiment-"+suffix
	m.exec(`INSERT INTO feature_flags(tenant_id, key, enabled) VALUES ($1, $2, true)`, store, w["flag"])
	m.exec(`INSERT INTO experiments(tenant_id, key, status, variants) VALUES ($1, $2, 'running', '[{"key":"a","weight":1},{"key":"b","weight":0}]')`, store, w["experiment"])

	w["webhook"] = insert(`INSERT INTO webhook_endpoints(name, url, secret, topics, tenant_id) VALUES ('ERP', 'https://erp.example.test/hook', 's', '{}', $1)`, store)
	event := insert(`INSERT INTO domain_events(topic, aggregate_id, payload, tenant_id) VALUES ('order.paid', $1, '{}', $2)`, delivered.ID, store)
	w["delivery"] = insert(`INSERT INTO webhook_deliveries(endpoint_id, event_id, status) VALUES ($1, $2, 'FAILED')`, w["webhook"], event)

	w["colleague"] = insert(`INSERT INTO users(name, email, password_hash) VALUES ('Colleague', $1, 'x')`, "colleague-"+suffix+"-"+m.run+"@example.test")
	invited := insert(`INSERT INTO users(name, email, password_hash) VALUES ('Member', $1, 'x')`, w["memberEmail"])
	m.exec(`INSERT INTO tenant_memberships(tenant_id, user_id, role, status) VALUES ($1, $2, 'SUPPORT', 'ACTIVE'), ($1, $3, 'CUSTOMER', 'ACTIVE')`, store, w["colleague"], invited)

	require.ElementsMatch(m.t, slices.Collect(maps.Keys(worldNames)), slices.Collect(maps.Keys(w)), "worldNames must list what newWorld creates")
	return w
}

func TestAccessRoutesListEveryRoute(t *testing.T) {
	served := routerOperations(t, offlineRouter(t))
	listed := map[string]bool{}
	for _, r := range accessRoutes() {
		listed[r.op] = true
		_, guarded := expectedAdminRoutes[r.op]
		assert.Equal(t, guarded, r.access == staff, "%s: staff routes are the ones in expectedAdminRoutes", r.op)
	}
	for _, op := range served {
		assert.True(t, listed[op], "%s has no entry in accessRoutes: say who may call it", op)
	}
	ops := slices.Collect(maps.Keys(listed))
	sort.Strings(ops)
	for _, op := range ops {
		assert.True(t, slices.Contains(served, op), "%s is in accessRoutes but not served", op)
	}
}
