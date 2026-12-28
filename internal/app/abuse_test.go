package app

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/alerts"
	"github.com/noah-isme/backend-toko/internal/auth"
	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/notify"
	"github.com/noah-isme/backend-toko/internal/redisclient"
	"github.com/noah-isme/backend-toko/internal/testutil/mediafixture"
)

// from sends a JSON request from a network address, without checking the document.
func (c *contract) from(address, method, path, body string, header ...string) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = net.JoinHostPort(address, "4000")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", c.tenant)
	req.Header.Set("User-Agent", "contract-"+c.run)
	req.Header.Set("X-CSRF-Token", "contract")
	req.AddCookie(&http.Cookie{Name: "X-CSRF-Token", Value: "contract"})
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	c.router.ServeHTTP(rec, req)
	return rec
}

func TestWrongPasswordsLimitTheAccountNotItsOwner(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_LOGIN_ACCOUNT_MAX=3")
	signIn := func(address, password string) int {
		return c.from(address, http.MethodPost, "/api/v1/auth/login", fmt.Sprintf(`{"email":%q,"password":%q}`, c.customer.email, password)).Code
	}
	home := "198.51.100.7"
	for range 5 {
		require.Equal(t, 200, signIn(home, c.customer.password), "a sign-in that succeeds does not count")
	}
	for i := range 3 {
		require.Equal(t, 401, signIn(fmt.Sprintf("203.0.113.%d", i+1), "wrong-password"))
	}
	require.Equal(t, 429, signIn("203.0.113.9", "wrong-password"))
	require.Equal(t, 429, signIn("203.0.113.9", c.customer.password), "the answer does not tell that the password is right")
	require.Equal(t, 200, signIn(home, c.customer.password), "signed in from here before")
}

func TestOneAddressCannotUseUpTheLimitOfAll(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_IP_MAX=40", "RATE_LIMIT_GLOBAL_MAX=100")
	last := 0
	for range 150 {
		last = c.from("203.0.113.1", http.MethodGet, "/api/v1/categories", "").Code
	}
	require.Equal(t, 429, last)
	require.Equal(t, 200, c.from("198.51.100.7", http.MethodGet, "/api/v1/categories", "").Code)
}

// Couriers and payment providers send from a few addresses, and must get through while
// the shop is busy.
func TestCallbacksHaveTheirOwnLimit(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_IP_MAX=40", "RATE_LIMIT_CALLBACK_MAX=20")
	for range 50 {
		c.from("203.0.113.1", http.MethodGet, "/api/v1/categories", "")
	}
	require.Equal(t, 429, c.from("203.0.113.1", http.MethodGet, "/api/v1/categories", "").Code)
	last := 0
	for i := range 21 {
		last = c.from("203.0.113.1", http.MethodPost, "/api/v1/webhooks/shipping/jne", "{}").Code
		require.Equal(t, i == 20, last == 429, "callback %d: %d", i+1, last)
	}
	require.NotEqual(t, 429, c.from("203.0.113.2", http.MethodPost, "/api/v1/webhooks/shipping/jne", "{}").Code)
}

// Whoever has a connection with IPv6 has 2^64 addresses.
func TestLimitsCountAnIPv6NetworkOnce(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_LOGIN_MAX=4")
	last := 0
	for i := range 6 {
		last = c.from(fmt.Sprintf("2001:db8:1:2::%x", i+1), http.MethodPost, "/api/v1/auth/login", `{"email":"nobody@example.test","password":"wrong"}`).Code
	}
	require.Equal(t, 429, last)
	require.Equal(t, 401, c.from("2001:db8:1:3::1", http.MethodPost, "/api/v1/auth/login", `{"email":"nobody@example.test","password":"wrong"}`).Code)
}

func TestMailToOneAddressIsLimited(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_ACCOUNT_MAIL_MAX=2", "RATE_LIMIT_NEWSLETTER_ADDRESS_MAX=2")
	for i, want := range []int{204, 204, 429} {
		address := fmt.Sprintf("203.0.113.%d", i+1)
		require.Equal(t, want, c.from(address, http.MethodPost, "/api/v1/auth/password/forgot", fmt.Sprintf(`{"email":%q}`, c.customer.email)).Code, i)
	}
	// Confirmation mails have a count of their own: asking for them keeps nobody from a new password.
	for i, want := range []int{200, 429} { // after that of the registration
		require.Equal(t, want, c.from("203.0.113.8", http.MethodPost, "/api/v1/auth/email/resend", fmt.Sprintf(`{"email":%q}`, c.customer.email)).Code, i)
	}
	for i, want := range []int{200, 200, 429} {
		body := fmt.Sprintf(`{"email":"n%d <reader-%s@example.test>"}`, i, c.run) // one person under many names
		require.Equal(t, want, c.from(fmt.Sprintf("203.0.113.%d", i+1), http.MethodPost, "/api/v1/newsletter/subscribe", body).Code, i)
	}
}

// A client that sends its request slowly must not keep others waiting.
func TestSlowClientsHoldNoSlot(t *testing.T) {
	c := newContract(t, "HTTP_MAX_INFLIGHT=2")
	server := httptest.NewServer(c.router)
	defer server.Close()
	for range 4 {
		conn, err := net.Dial("tcp", server.Listener.Addr().String())
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		_, err = fmt.Fprint(conn, "POST /api/v1/auth/login HTTP/1.1\r\nHost: api\r\nContent-Type: application/json\r\nContent-Length: 10\r\n\r\n{")
		require.NoError(t, err)
	}
	time.Sleep(100 * time.Millisecond) // the server has read all four headers
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/health/live", nil)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = res.Body.Close()
	require.Equal(t, 200, res.StatusCode)
}

// An upload is read while its request runs, and lasts as long as the client likes.
func TestSlowUploadsDoNotHoldUpTheShop(t *testing.T) {
	c := newContract(t, "HTTP_MAX_INFLIGHT=20")
	order := c.order(c.seedCatalog("su"), c.address())
	server := httptest.NewServer(c.router)
	defer server.Close()
	var open []net.Conn
	upload := func(address string) net.Conn {
		conn, err := net.Dial("tcp", server.Listener.Addr().String())
		require.NoError(t, err)
		_, err = fmt.Fprintf(conn, "POST /api/v1/payments/%s/proof HTTP/1.1\r\nHost: x\r\nX-Forwarded-For: %s\r\nX-Tenant-ID: %s\r\nAuthorization: Bearer %s\r\nContent-Type: multipart/form-data; boundary=x\r\nContent-Length: 1000\r\n\r\n",
			order, address, c.tenant, c.customer.token)
		require.NoError(t, err)
		return conn
	}
	defer func() {
		for _, conn := range open {
			_ = conn.Close()
		}
	}()
	for i := range 24 {
		open = append(open, upload(fmt.Sprintf("198.51.100.%d", 1+i/8)))
	}
	time.Sleep(200 * time.Millisecond)
	client := &http.Client{Timeout: 5 * time.Second}
	for _, path := range []string{"/health/live", "/api/v1/products"} {
		res, err := client.Get(server.URL + path)
		require.NoError(t, err, path)
		_ = res.Body.Close()
		require.Equal(t, 200, res.StatusCode, path)
	}
	ninth := upload("198.51.100.1")
	defer func() { _ = ninth.Close() }()
	require.NoError(t, ninth.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err := ninth.Write(make([]byte, 1000)) // the server reads the rest before it answers
	require.NoError(t, err)
	res, err := http.ReadResponse(bufio.NewReader(ninth), nil)
	require.NoError(t, err)
	_ = res.Body.Close()
	require.Equal(t, 429, res.StatusCode, "one address cannot take all places")
}

func TestGuestsCannotLockCustomersOut(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_GLOBAL_MAX=100")
	last := 0
	for i := range 101 {
		last = c.from(fmt.Sprintf("2001:db8:1:%x::1", i), http.MethodGet, "/api/v1/categories", "").Code
	}
	require.Equal(t, 429, last)
	require.Equal(t, 200, c.from("198.51.100.7", http.MethodGet, "/api/v1/orders", "", "Authorization", "Bearer "+c.customer.token, "X-Tenant-ID", c.tenant).Code)
}

// Migration 000026 creates accounts for development.
func TestSampleAccountsAreForDevelopment(t *testing.T) {
	const sample = "$argon2id$v=19$m=65536,t=1,p=8$+mDMDRHMbSFiWfl2PbBX7g$ZpFCFV584H9pVGp8fX5JAiAXVkOz41BaVXNxv/ACR6I"
	for env, want := range map[string]int{"development": 200, "staging": 401} {
		c := newContract(t, "APP_ENV="+env)
		c.exec(`UPDATE users SET password_hash = $2 WHERE id = $1`, c.owner.id, sample)
		c.call(request{op: "POST /api/v1/auth/login", want: want, body: obj{"email": c.owner.email, "password": "password123"}})
		c.call(request{op: "POST /api/v1/auth/password/forgot", want: 204, body: obj{"email": c.owner.email}})
		require.Equal(t, env == "development", c.db.Int(`SELECT count(*) FROM password_resets WHERE user_id = $1`, c.owner.id) == 1, env)
		accounts, err := auth.EndSampleSessions(context.Background(), c.db.Pool)
		require.NoError(t, err)
		require.Positive(t, accounts)
		require.Zero(t, c.db.Int(`SELECT count(*) FROM sessions WHERE user_id = $1`, c.owner.id))
		require.Positive(t, c.db.Int(`SELECT count(*) FROM sessions WHERE user_id = $1`, c.customer.id))
	}
}

// Whoever registered an address first knows its password, and can wait for the owner of
// the address to become staff.
func TestNewStaffChooseANewPassword(t *testing.T) {
	c := newContract(t, "SMTP_HOST=mail.invalid")
	a := c.register("ani")
	assign := request{op: "POST /api/v1/admin/staff", as: c.owner, want: 409, body: obj{"email": a.email, "role": "support"}}
	require.Equal(t, "EMAIL_NOT_VERIFIED", c.call(assign).str("error.code"))
	c.call(request{op: "POST /api/v1/auth/email/verify", want: 200, body: obj{"token": c.mailedToken(a, "/verify-email")}})
	assign.want = 201
	c.call(assign)
	c.call(request{op: "POST /api/v1/auth/login", want: 401, body: obj{"email": a.email, "password": a.password}})
	require.Zero(t, c.db.Int(`SELECT count(*) FROM sessions WHERE user_id = $1`, a.id))
	// The token from before must not get the new rights.
	c.call(request{op: "GET /api/v1/admin/customers/export", as: a, want: 401})
	c.call(request{op: "GET /api/v1/auth/me", as: a, want: 401})
	time.Sleep(time.Second)
	a2 := account{email: a.email, password: "Chosen-by-ani-1"}
	c.call(request{op: "POST /api/v1/auth/password/reset", want: 204, body: obj{"token": c.mailedToken(a, "/reset-password"), "newPassword": a2.password}})
	a2 = c.signIn(a2)
	a2.id = a.id
	c.call(request{op: "GET /api/v1/admin/orders", as: a2, want: 200})

	// Only once: staff of a store cannot sign somebody out again and again.
	c.call(request{op: "DELETE /api/v1/admin/staff/{userId}", path: []string{a.id}, as: c.owner, want: 204})
	c.call(assign)
	c.call(request{op: "GET /api/v1/admin/orders", as: a2, want: 200})
	c.signIn(a2)
	require.Empty(t, c.mail.take(a.email, "/reset-password"))
}

// Every customer could open one otherwise, and use the server as its owner.
func TestStoresAreOpenedByPlatformAdministrators(t *testing.T) {
	c := newContract(t, "STORE_SIGNUP_ENABLED=false")
	open := request{op: "POST /api/v1/onboarding", as: c.customer, want: 403, body: obj{"name": "Mine", "slug": "mine-" + c.run}}
	c.call(open)
	open.as, open.want = c.platform, 201
	c.call(open)
}

func TestOneAccountCannotFillTheDatabase(t *testing.T) {
	c := newContract(t)
	long := addressBody()
	long["addressLine2"] = strings.Repeat("x", 501)
	c.call(request{op: "POST /api/v1/users/me/addresses", as: c.customer, want: 400, body: long})
	c.call(request{op: "PATCH /api/v1/users/me", as: c.customer, want: 400, body: obj{"name": strings.Repeat("x", 201)}})
	c.call(request{op: "PATCH /api/v1/users/me", as: c.customer, want: 400, body: obj{"phone": strings.Repeat("1", 51)}})
	c.call(request{op: "POST /api/v1/carts", want: 400, body: obj{"anonId": strings.Repeat("x", 129)}})
	c.exec(`INSERT INTO addresses(user_id, label) SELECT $1, 'x' FROM generate_series(1, 99)`, c.customer.id)
	c.call(request{op: "POST /api/v1/users/me/addresses", as: c.customer, want: 201, body: addressBody()})
	require.Equal(t, "LIMIT_REACHED", c.call(request{op: "POST /api/v1/users/me/addresses", as: c.customer, want: 409, body: addressBody()}).str("error.code"))
}

func TestRegistrationMailCannotFloodAnAddress(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_ACCOUNT_MAIL_MAX=2")
	victim := "victim-" + c.run + "@example.test"
	c.call(request{op: "POST /api/v1/auth/register", want: 400, body: obj{"name": "x", "email": "n1 <" + victim + ">", "password": "Contract-pass-1"}})
	mails := func() int { return c.db.Int(`SELECT count(*) FROM email_verifications`) }
	before := mails()
	for range 3 {
		a := account{email: victim, password: "Contract-pass-1"}
		c.call(request{op: "POST /api/v1/auth/register", want: 201, body: obj{"name": "x", "email": a.email, "password": a.password}})
		sent := mails()
		require.LessOrEqual(t, sent-before, 1)
		c.exec(`DELETE FROM users WHERE email = $1`, victim)
	}
	c.call(request{op: "POST /api/v1/auth/register", want: 201, body: obj{"name": "x", "email": victim, "password": "Contract-pass-1"}})
	require.Equal(t, before, mails(), "the account is there, the third mail is not sent")
	c.exec(`DELETE FROM users WHERE email = $1`, victim)
}

func TestMailToNewAddressesHasOneLimit(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_STRANGER_MAIL_MAX=4") // two of them for the accounts of the test
	c.call(request{op: "POST /api/v1/newsletter/subscribe", want: 200, body: obj{"email": "one-" + c.run + "@example.test"}})
	c.call(request{op: "POST /api/v1/newsletter/subscribe", want: 429, body: obj{"email": "two-" + c.run + "@example.test"}})
	before := c.db.Int(`SELECT count(*) FROM email_verifications`)
	c.register("late") // works, without a mail
	require.Equal(t, before, c.db.Int(`SELECT count(*) FROM email_verifications`))
	c.call(request{op: "POST /api/v1/auth/password/forgot", want: 204, body: obj{"email": c.customer.email}})
}

func TestOwnServersAreNotLimitedAsGuests(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_IP_MAX=3", "RATE_LIMIT_USER_MAX=2", "RATE_LIMIT_EXEMPT_ADDRESSES=198.51.100.7, 2001:db8:9::/48, 192.0.2.1") // the last sends the requests of c.call
	for _, own := range []string{"198.51.100.7", "2001:db8:9::1"} {
		for range 5 {
			require.Equal(t, 200, c.from(own, http.MethodGet, "/api/v1/categories", "").Code)
		}
	}
	for i, want := range []int{200, 200, 429} {
		require.Equal(t, want, c.from("198.51.100.8", http.MethodGet, "/api/v1/categories", "").Code, i)
	}
}

// The support page sends a request per ticket. That must not sign staff out.
func TestStaffHaveALimitOfTheirOwn(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_IP_MAX=2", "RATE_LIMIT_USER_MAX=2", "RATE_LIMIT_STAFF_MAX=4", "RATE_LIMIT_EXEMPT_ADDRESSES=192.0.2.1") // sends the requests of c.call
	for i, want := range []int{200, 200, 200, 200, 429} {
		require.Equal(t, want, c.from("198.51.100.9", http.MethodGet, "/api/v1/admin/categories", "", "X-Tenant-ID", c.tenant, "Authorization", "Bearer "+c.owner.token).Code, i)
	}
	for i, want := range []int{403, 403, 429} { // no staff
		require.Equal(t, want, c.from("198.51.100.9", http.MethodGet, "/api/v1/admin/categories", "", "X-Tenant-ID", c.tenant, "Authorization", "Bearer "+c.customer.token).Code, i)
	}
	me := c.from("198.51.100.9", http.MethodGet, "/api/v1/auth/me", "", "X-Tenant-ID", c.tenant, "Authorization", "Bearer "+c.owner.token)
	require.Equal(t, 200, me.Code)
	for i, want := range []int{401, 429} { // without a token the path gives nothing; one of two is used
		require.Equal(t, want, c.from("198.51.100.9", http.MethodGet, "/api/v1/admin/categories", "", "X-Tenant-ID", c.tenant).Code, i)
	}
}

// Every photo is decoded and stored in three sizes, so a review with photos has a limit
// that counts it before the first is read.
func TestReviewsWithPhotosAreLimited(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_REVIEW_PHOTOS_MAX=2", "RATE_LIMIT_REVIEW_PHOTOS_ADDRESS_MAX=3")
	products, last := 0, ""
	review := func(who account, content []byte, want int) {
		products++
		body, form := multipartBody("photos", "a.jpg", "image/jpeg", content, "rating", "5")
		last = string(c.call(request{op: "POST /api/v1/products/{id}/reviews", path: []string{c.seedCatalog(fmt.Sprintf("rp%d", products)).id}, as: who, raw: body, contentType: form, want: want}).raw)
	}
	photo, first, second := mediafixture.JPEG(60, 40), c.register("first"), c.register("second")
	review(first, photo, 201)
	review(first, []byte("no photo"), 415) // it was sent, so it counts
	review(first, photo, 429)
	require.Contains(t, last, "tanpa foto")
	review(second, photo, 201)
	review(second, photo, 429)
	c.call(request{op: "POST /api/v1/products/{id}/reviews", path: []string{c.seedCatalog("rp0").id}, as: second, want: 201, body: obj{"rating": 5, "comment": "without"}})
}

// The path, the query and the name of the browser are up to the client.
func TestAuditEntriesStaySmall(t *testing.T) {
	c := newContract(t)
	long := strings.Repeat("x", 10_000)
	c.from("198.51.100.9", http.MethodPost, "/api/v1/auth/refresh?q="+long, "", "User-Agent", c.run+long, "X-Request-ID", long)
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM audit_logs WHERE user_agent LIKE $1 AND length(user_agent) = 500 AND length(metadata::text) < 600 AND length(coalesce(request_id, '')) <= 500`, c.run+"x%"))
	// A path that no route has, in characters of three bytes.
	c.from("198.51.100.9", http.MethodPost, "/api/v1/auth/"+strings.Repeat("%E2%82%AC", 3000), "", "User-Agent", c.run+"-euro")
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM audit_logs WHERE user_agent = $1 AND pg_column_size(audit_logs.*) < 1200 AND octet_length(path) <= 500 AND route = '/api/v1/auth/*'`, c.run+"-euro"))
	c.from("198.51.100.9", http.MethodPost, "/api/v1/auth/login", "{}", "User-Agent", c.run+"-login")
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM audit_logs WHERE user_agent = $1 AND action = 'POST /api/v1/auth/login' AND route = '/api/v1/auth/login'`, c.run+"-login"))
	// Staff look for an order by its id.
	c.call(request{op: "GET /api/v1/admin/orders/{id}", path: []string{unknownID}, as: c.owner, want: 404})
	found := c.call(request{op: "GET /api/v1/admin/audit-logs", as: c.platform, query: "action=" + unknownID + "&limit=1", want: 200})
	require.Equal(t, []any{"GET /api/v1/admin/orders/{id}", unknownID}, []any{found.at("data.0.action"), found.at("data.0.resourceId")})
}

func TestSearchesThatMatchByTrickAreNotCounted(t *testing.T) {
	c := newContract(t)
	c.seedCatalog("tr")
	word := c.db.Str(`SELECT lower(split_part(title, ' ', 1)) FROM products WHERE tenant_id = $1 LIMIT 1`, c.tenant)
	tricks := []string{word + ` or "beli di evil.example ` + c.run + `"`, word + " -penipuan" + c.run, word + " <promo wa 0812>", word + " &wa0812;", word + "!!"}
	for i, query := range append([]string{word}, tricks...) {
		c.from("198.51.100.9", http.MethodPost, "/api/v1/search/events", fmt.Sprintf(`{"query":%q}`, query), "X-Tenant-ID", c.tenant)
		require.Equal(t, i == 0, c.db.Int(`SELECT count(*) FROM search_query_visitors WHERE tenant_id = $1 AND query = $2`, c.tenant, strings.ToLower(query)) == 1, query)
	}
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM search_query_visitors WHERE tenant_id = $1`, c.tenant), "nor in another form")
}

func TestSearchesOfOneVisitorAreLimited(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_SEARCH_EVENT_MAX=2")
	c.seedCatalog("sl")
	words := strings.Fields(c.db.Str(`SELECT lower(title) || ' ' || lower(title) FROM products WHERE tenant_id = $1 LIMIT 1`, c.tenant))
	for i := range min(len(words), 3) {
		got := c.from("198.51.100.9", http.MethodPost, "/api/v1/search/events", fmt.Sprintf(`{"query":%q}`, strings.Join(words[:i+1], " ")), "X-Tenant-ID", c.tenant)
		require.Equal(t, http.StatusNoContent, got.Code)
	}
	require.Equal(t, 2, c.db.Int(`SELECT count(*) FROM search_query_visitors WHERE tenant_id = $1`, c.tenant))
}

// Every line costs several queries at the checkout.
func TestACartHasAHundredLines(t *testing.T) {
	c := newContract(t)
	item, address := c.seedCatalog("cl"), c.address()
	fill := func(cart string, lines int) {
		c.exec(`WITH p AS (INSERT INTO products(tenant_id, title, slug, price, status, in_stock) SELECT $1, 'P', 'p' || gen_random_uuid(), 1000, 'published', true FROM generate_series(1, $3::int) i RETURNING id, slug),
			v AS (INSERT INTO product_variants(product_id, price, stock) SELECT id, 1000, 10 FROM p RETURNING id, product_id)
			INSERT INTO cart_items(cart_id, product_id, variant_id, title, slug, qty, unit_price, subtotal) SELECT $2::uuid, p.id, v.id, 'P', p.slug, 1, 1000, 1000 FROM p JOIN v ON v.product_id = p.id`, c.tenant, cart, lines)
	}
	guest := c.cart(item)
	own := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	fill(own, 98)
	fill(guest, 5)
	c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": guest}})
	require.Equal(t, 100, c.db.Int(`SELECT count(*) FROM cart_items WHERE cart_id = $1`, own), "as many as fit")
	other := c.seedCatalog("cl2")
	add := request{op: "POST /api/v1/carts/{id}/items", path: []string{own}, as: c.customer, want: 409, body: obj{"productId": other.id, "variantId": other.variant, "qty": 1}}
	require.Equal(t, "CART_FULL", c.call(add).str("error.code"))
	fill(own, 1) // as an older release allowed it
	c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 409, body: obj{"cartId": own, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}})
	c.call(request{op: "POST /api/v1/checkout/draft", as: c.customer, want: 409, body: obj{"cartId": own, "shippingAddressId": address, "shippingService": "jne-REG"}})
}

func TestOrdersOfOneDayAreLimited(t *testing.T) {
	c := newContract(t, "CHECKOUT_MAX_ORDERS_PER_DAY=2")
	item, address := c.seedCatalog("od"), c.address()
	for range 2 {
		c.call(request{op: "POST /api/v1/orders/{orderId}/cancel", path: []string{c.order(item, address)}, as: c.customer, want: 200})
	}
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	refused := c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 409, body: obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}})
	require.Equal(t, "TOO_MANY_ORDERS", refused.str("error.code"))
}

func TestProductAlertsAreLimited(t *testing.T) {
	c := newContract(t)
	c.exec(`WITH p AS (INSERT INTO products(tenant_id, title, slug, price, status, in_stock) SELECT $1, 'P', 'p' || gen_random_uuid(), 1000, 'published', false FROM generate_series(1, 199) RETURNING id)
		INSERT INTO product_alert_subscriptions(tenant_id, user_id, product_id, alert_type) SELECT $1, $2, id, 'BACK_IN_STOCK' FROM p`, c.tenant, c.customer.id)
	alert := request{op: "POST /api/v1/alerts", as: c.customer, want: 201}
	first := obj{"productId": c.seedCatalog("aa").id, "type": "PRICE_DROP"}
	alert.body = first
	c.call(alert)
	alert.want, alert.body = 409, obj{"productId": c.seedCatalog("ab").id, "type": "PRICE_DROP"}
	c.call(alert)
	alert.want, alert.body = 200, first // armed again
	c.call(alert)
}

// Customers of a mobile network share an address.
func TestSigningInIsLimitedByFailures(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_LOGIN_MAX=2", "RATE_LIMIT_SIGN_IN_MAX=7")
	who := c.register("many")
	signIn := func(password string) int {
		return c.from("198.51.100.90", http.MethodPost, "/api/v1/auth/login", fmt.Sprintf(`{"email":%q,"password":%q}`, who.email, password), "X-Tenant-ID", c.tenant).Code
	}
	for range 4 {
		require.Equal(t, http.StatusOK, signIn(who.password))
	}
	require.Equal(t, http.StatusUnauthorized, signIn("wrong"))
	require.Equal(t, http.StatusUnauthorized, signIn("wrong"))
	require.Equal(t, http.StatusTooManyRequests, signIn(who.password), "two failures")
	require.Equal(t, http.StatusTooManyRequests, signIn(who.password), "and seven in all")
}

func TestASearchWithoutACriterionHasNoAlert(t *testing.T) {
	c := newContract(t)
	save := request{op: "POST /api/v1/search/saved", as: c.customer, want: 400, body: obj{"name": "Semua", "alertEnabled": true, "filters": obj{"inStockOnly": true, "priceRange": []int{0, 10_000_000}}}}
	c.call(save)
	save.want, save.body = 201, obj{"name": "Semua", "alertEnabled": false, "filters": obj{}}
	id := c.call(save).str("id")
	alert := request{op: "PATCH /api/v1/search/saved/{id}/alert", path: []string{id}, as: c.customer, want: 400, body: obj{"alertEnabled": true}}
	c.call(alert)
	alert.want, alert.body = 200, obj{"alertEnabled": false}
	c.call(alert)
}

// Many accounts with addresses of strangers must not use up the mail account of the shop.
func TestMailToUnconfirmedAddressesIsLimited(t *testing.T) {
	t.Setenv("RATE_LIMIT_UNCONFIRMED_MAIL_MAX", "2")
	c := newContract(t)
	t.Setenv("RATE_LIMIT_REDIS_PREFIX", "mail-"+c.run+":")
	client, err := redisclient.New(os.Getenv("REDIS_URL"), redisclient.NewBreaker())
	require.NoError(t, err)
	defer func() { _ = client.Close() }()
	t.Setenv("RATE_LIMIT_UNCONFIRMED_ALERT_MAIL_MAX", "1")
	t.Setenv("RATE_LIMIT_INBOX_MAX", "1")
	may := mayMail(c.db.Q, client)
	ask := func(topic, to string, want notify.Verdict) func() {
		t.Helper()
		verdict, sent, err := may(t.Context(), topic, to)
		require.NoError(t, err)
		require.Equal(t, want, verdict, to)
		return sent
	}
	const order = events.TopicOrderCreated
	stranger := func(name string) string { return name + "-" + c.run + "@example.com" }
	ask(order, stranger("a"), notify.MailNow) // could not be sent, and does not count
	ask(order, stranger("a"), notify.MailNow)()
	ask(events.TopicAlertBackInStock, stranger("b"), notify.MailNow)()
	ask(events.TopicAlertBackInStock, stranger("c"), notify.MailLater)
	ask(order, stranger("c"), notify.MailNow)() // alerts do not use up the mail about orders
	ask(order, stranger("d"), notify.MailLater)
	t.Setenv("RATE_LIMIT_UNCONFIRMED_MAIL_MAX", "100")
	may = mayMail(c.db.Q, client)
	ask(order, "victim+1-"+stranger("e"), notify.MailNow) // an outage: tried again, and not lost
	ask(order, "victim+1-"+stranger("e"), notify.MailNow)()
	ask(order, "victim+2-"+stranger("e"), notify.MailNever)
	ask(order, "v.ictim"+c.run+"@gmail.com", notify.MailNow)()
	ask(order, "vi.ctim"+c.run+"@gmail.com", notify.MailNever)
	ask(order, "victim"+c.run+"@gmail.com", notify.MailNow) // its owner
	c.exec(`UPDATE users SET email_verified_at = now() WHERE id = $1`, c.customer.id)
	t.Setenv("RATE_LIMIT_UNCONFIRMED_MAIL_MAX", "1")
	may = mayMail(c.db.Q, client)
	ask(order, strings.ToUpper(c.customer.email), notify.MailNow)
}

// A stranger who asks with other spellings of an inbox must not use up what its owner needs.
func TestAStrangerCannotStopAPasswordReset(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_ACCOUNT_MAIL_MAX=2")
	name, domain, _ := strings.Cut(c.customer.email, "@")
	forgot := func(email string) int {
		return c.from("198.51.100.78", http.MethodPost, "/api/v1/auth/password/forgot", fmt.Sprintf(`{"email":%q}`, email), "X-Tenant-ID", c.tenant).Code
	}
	for i := range 5 {
		require.Equal(t, http.StatusNoContent, forgot(fmt.Sprintf("%s+%d@%s", name, i, domain)))
	}
	require.Equal(t, http.StatusNoContent, forgot(c.customer.email))
	require.Eventually(t, func() bool { return c.mail.take(c.customer.email, "/reset-password") != "" }, 5*time.Second, 5*time.Millisecond)
}

// Requests that fail use up nothing that all people behind an address share.
func TestFailedCheckoutsDoNotCountForTheAddress(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_ORDER_ADDRESS_MAX=2")
	for range 3 {
		c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 400, body: obj{"cartId": "x", "shippingAddressId": "x", "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}})
	}
	item, address := c.seedCatalog("fc"), c.address()
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	for _, want := range []int{201, 200, 200} { // the same order again
		c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: want, header: map[string]string{"Idempotency-Key": "again-" + c.run}, body: obj{
			"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}})
	}
	c.order(item, address)
	c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 429, body: obj{"cartId": "x", "shippingAddressId": "x", "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}})
}

// One address can have many accounts, each with limits of its own.
func TestAccountsOfOneAddressShareSomeLimits(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_COURIER_ADDRESS_MAX=1", "RATE_LIMIT_WRITING_ADDRESS_MAX=1", "RATE_LIMIT_SAVED_SEARCH_ADDRESS_MAX=1", "RATE_LIMIT_SEARCH_EVENT_ADDRESS_MAX=1")
	item := c.seedCatalog("sa")
	for i, name := range []string{"first", "second"} {
		who := c.register(name)
		c.exec(`UPDATE product_variants SET weight_gram = $2 WHERE id = $1`, item.variant, 5000+i)
		cart := c.call(request{op: "POST /api/v1/carts/merge", as: who, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
		requests := []request{
			{op: "POST /api/v1/carts/{id}/quote/shipping", path: []string{cart}, want: 200, body: obj{"destination": "Bandung", "courier": "jne"}},
			{op: "POST /api/v1/support/tickets", want: 201, body: obj{"subject": "Help", "message": "Hello"}},
			{op: "POST /api/v1/search/saved", want: 201, body: obj{"name": "S", "filters": obj{"query": "shirt"}}},
		}
		for _, r := range requests {
			if r.as = who; i > 0 {
				r.want = 429
			}
			c.call(r)
		}
	}
}

func TestMailToOneInboxIsLimitedWithTags(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_INBOX_MAX=1")
	for i := range 3 {
		address := fmt.Sprintf("victim%s+%d@example.com", c.run, i)
		c.from("198.51.100.77", http.MethodPost, "/api/v1/auth/register", fmt.Sprintf(`{"name":"V","email":%q,"password":"long-enough-1"}`, address), "X-Tenant-ID", c.tenant)
		arrived := func() bool { return c.mail.take(address, "/verify-email") != "" }
		if i == 0 {
			require.Eventually(t, arrived, 5*time.Second, 5*time.Millisecond)
		} else {
			require.Never(t, arrived, 200*time.Millisecond, 20*time.Millisecond)
		}
	}
}

func TestReviewsAreLimited(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_WRITING_MAX=1")
	review := request{op: "POST /api/v1/products/{id}/reviews", as: c.customer, want: 201, body: obj{"rating": 1, "comment": "bad"}}
	for _, slug := range []string{"ra", "rb"} {
		review.path = []string{c.seedCatalog(slug).id}
		c.call(review)
		review.want = 429
	}
}

func TestAPlaceNameIsShort(t *testing.T) {
	c := newContract(t)
	c.call(request{op: "POST /api/v1/carts/{id}/quote/shipping", path: []string{c.cart(c.seedCatalog("lp"))}, want: 400, body: obj{"destination": strings.Repeat("x", 201), "courier": "jne"}})
}

func TestQuotesTheCourierHasToAnswerAreLimited(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_COURIER_MAX=1")
	item, address := c.seedCatalog("cq"), c.address()
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	draft := request{op: "POST /api/v1/checkout/draft", as: c.customer, want: 201, body: obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}}
	c.call(draft)
	c.call(draft) // from the cache
	c.exec(`UPDATE product_variants SET weight_gram = 7777 WHERE id = $1`, item.variant)
	draft.want = 429
	require.NotNil(t, c.call(draft).at("error.details.retryAfter"))
}

func TestDataExportsAreLimited(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_DATA_EXPORT_MAX=1")
	export := request{op: "GET /api/v1/users/me/data-export", as: c.customer, want: 200}
	c.call(export)
	export.want = 429
	c.call(export)
}

// What the database refuses because of the request is no error of the server.
func TestCharactersAndStoresThatDoNotExist(t *testing.T) {
	c := newContract(t)
	for _, r := range []struct {
		method, path, body, store string
		want                      int
	}{
		{"GET", "/api/v1/products?q=%00", "", c.tenant, 400},
		{"GET", "/api/v1/products/%00", "", c.tenant, 400},
		{"POST", "/api/v1/auth/login", `{"email":"a\u0000@example.test","password":"Wrong-pass-1"}`, c.tenant, 400},
		{"POST", "/api/v1/auth/password/forgot", `{"email":"a\u0000@example.test"}`, c.tenant, 400},
		{"POST", "/api/v1/carts", `{}`, unknownID, 404},
		{"POST", "/api/v1/newsletter/subscribe", `{"email":"nul@example.test"}`, unknownID, 404},
	} {
		res := c.from("198.51.100.20", r.method, r.path, r.body, "X-Tenant-ID", r.store)
		require.Equal(t, r.want, res.Code, r.path+" "+res.Body.String())
	}
}

func TestACrowdOfGuestsCannotStopSignIns(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_GLOBAL_MAX=60")
	last := 0
	for i := range 61 {
		last = c.from(fmt.Sprintf("2001:db8:2:%x::1", i), http.MethodGet, "/api/v1/categories", "").Code
	}
	require.Equal(t, 429, last)
	require.Equal(t, 200, c.from("198.51.100.7", http.MethodPost, "/api/v1/auth/login", fmt.Sprintf(`{"email":%q,"password":%q}`, c.customer.email, c.customer.password)).Code)
}

// Anybody can open a store, choose its texts, and register the address of a stranger there.
// The operator's own store has no such texts.
func TestAlertsOfOtherStoresGoToConfirmedAddressesOnly(t *testing.T) {
	c := newContract(t)
	own, _ := common.ParseUUID(c.tenant)
	for _, home := range []pgtype.UUID{own, {}} {
		item := c.seedCatalog(fmt.Sprintf("alert-%t", home.Valid))
		var people []account
		for _, confirmed := range []string{"now()", "NULL"} {
			a := c.register(strings.ToLower(fmt.Sprintf("alert-%t-%.3s", home.Valid, confirmed)))
			c.exec(`UPDATE users SET email_verified_at = `+confirmed+` WHERE id = $1`, a.id)
			c.call(request{op: "POST /api/v1/alerts", as: a, want: 201, body: obj{"productId": item.id, "type": "PRICE_DROP"}})
			people = append(people, a)
		}
		c.call(request{op: "PATCH /api/v1/admin/products/{id}", path: []string{item.id}, as: c.owner, want: 204, body: obj{"price": 90000}})
		_, err := (&alerts.Dispatcher{Pool: c.db.Pool, Q: c.db.Q, Home: home, BatchSize: 10000, MaxSubscriptions: 10000}).Flush(context.Background())
		require.NoError(t, err)
		mailed := func(a account) string {
			return c.db.Str(`SELECT coalesce(payload->>'email', '') FROM domain_events WHERE topic = 'alert.price_drop' AND payload->>'userId' = $1`, a.id)
		}
		require.Equal(t, people[0].email, mailed(people[0]))
		require.Equal(t, map[bool]string{true: people[1].email}[home.Valid], mailed(people[1]))
	}
}

// Bytes that Postgres refuses must not keep an action out of the audit log.
func TestEveryActionIsAudited(t *testing.T) {
	c := newContract(t)
	t.Cleanup(func() { c.exec(`DELETE FROM audit_logs WHERE actor_user_id = $1`, c.owner.id) })
	entries := func() int {
		return int(c.db.Int(`SELECT count(*) FROM audit_logs WHERE actor_user_id = $1`, c.owner.id))
	}
	bearer := "Bearer " + c.owner.token
	for i, send := range []func() *httptest.ResponseRecorder{
		func() *httptest.ResponseRecorder {
			return c.from("192.0.2.1", http.MethodPatch, "/api/v1/admin/settings", `{"storeName":"Kios"}`, "Authorization", bearer, "User-Agent", "agent \xff")
		},
		func() *httptest.ResponseRecorder {
			return c.from("192.0.2.1", http.MethodDelete, "/api/v1/admin/vouchers/%00%ff", "", "Authorization", bearer)
		},
		func() *httptest.ResponseRecorder {
			return c.from("192.0.2.1", http.MethodPost, "/api/v1/admin/staff", `{"email":"a\u0000@example.test","role":"manager"}`, "Authorization", bearer)
		},
	} {
		before := entries()
		res := send()
		require.Equal(t, before+1, entries(), "%d: %d %s", i, res.Code, res.Body)
	}
}

func TestRegistrationIsCompleteOrNot(t *testing.T) {
	c := newContract(t)
	email := "lost-" + c.run + "@example.test"
	body := fmt.Sprintf(`{"name":"Budi","email":%q,"password":"Contract-pass-1"}`, email)
	res := c.from("192.0.2.1", http.MethodPost, "/api/v1/auth/register", body, "X-Tenant-ID", "7c9e6679-7425-40de-944b-e07fc1f90ae7")
	require.Equal(t, 400, res.Code, res.Body)
	require.Zero(t, int(c.db.Int(`SELECT count(*) FROM users WHERE email = $1`, email)), "no account without a store")
	require.Equal(t, 201, c.from("192.0.2.1", http.MethodPost, "/api/v1/auth/register", body).Code)
}
