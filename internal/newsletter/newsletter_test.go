package newsletter

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/mail"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

var tokenIn = regexp.MustCompile(`/newsletter/(confirm|unsubscribe)\?token=([A-Za-z0-9_-]+)`)

// fixture is the newsletter behind its routes.
type fixture struct {
	*testing.T
	svc    *Service
	h      http.Handler
	store  pgtype.UUID
	outbox *common.InMemoryEmail
}

func newFixture(t *testing.T, q Store, stores mail.StoreQuery, store pgtype.UUID) *fixture {
	outbox := &common.InMemoryEmail{}
	svc := &Service{
		Q: q, Key: UnsubscribeKey("secret"), APIBaseURL: "https://api.shop.example",
		Mail: &mail.Mailer{Sender: outbox, Stores: stores, BaseURL: "https://shop.example"},
	}
	h, r := &Handler{Svc: svc}, chi.NewRouter()
	r.Post("/subscribe", h.Subscribe)
	r.Post("/confirm", h.Confirm)
	r.Post("/unsubscribe", h.Unsubscribe)
	r.Get("/subscribers", h.AdminList)
	return &fixture{T: t, svc: svc, h: r, store: store, outbox: outbox}
}

func (f *fixture) post(path, body string) web.Response {
	f.Helper()
	return web.Do(f, f.h, web.Caller{Tenant: f.store}, http.MethodPost, path, body)
}

// refused requires a 400 with this code and field.
func (f *fixture) refused(res web.Response, code string, field any) {
	f.Helper()
	require.Equal(f, http.StatusBadRequest, res.Status, res.Raw)
	require.Equal(f, code, res.Get(f, "error", "code"))
	if field != nil {
		require.Equal(f, field, res.Get(f, "error", "details", "field"))
	}
}

// lastMail returns the last mail and its tokens by page.
func (f *fixture) lastMail() (common.EmailMessage, map[string]string) {
	f.Helper()
	require.NotEmpty(f, f.outbox.Outbox)
	msg, tokens := f.outbox.Outbox[len(f.outbox.Outbox)-1], map[string]string{}
	for _, m := range tokenIn.FindAllStringSubmatch(msg.Text, -1) {
		tokens[m[1]] = m[2]
	}
	if f.svc.DoubleOptIn {
		require.Contains(f, msg.HTML, "/newsletter/unsubscribe?token="+tokens["unsubscribe"])
	} else {
		require.NotContains(f, msg.HTML+msg.Text, "/newsletter/", "the storefront's pages may not be live")
		_, tokens["unsubscribe"], _ = strings.Cut(strings.TrimSuffix(msg.Headers["List-Unsubscribe"], ">"), "token=")
	}
	require.NotEmpty(f, tokens["unsubscribe"], "every newsletter mail has the way out")
	require.Equal(f, "<https://api.shop.example/api/v1/newsletter/unsubscribe?token="+tokens["unsubscribe"]+">", msg.Headers["List-Unsubscribe"])
	require.Equal(f, "List-Unsubscribe=One-Click", msg.Headers["List-Unsubscribe-Post"])
	return msg, tokens
}

// memoryStore stores nothing. It answers like an address nobody knows.
type memoryStore struct {
	Store
	id  pgtype.UUID
	err error
}

func (m memoryStore) SubscribeNewsletter(context.Context, dbgen.SubscribeNewsletterParams) (dbgen.SubscribeNewsletterRow, error) {
	return dbgen.SubscribeNewsletterRow{ID: m.id, Status: StatusSubscribed, Locale: "id"}, m.err
}

func (m memoryStore) GetVoucherByTenant(context.Context, dbgen.GetVoucherByTenantParams) (dbgen.GetVoucherByTenantRow, error) {
	return dbgen.GetVoucherByTenantRow{}, pgx.ErrNoRows
}

func newMemoryFixture(t *testing.T) *fixture {
	id := func() pgtype.UUID { return pgtype.UUID{Bytes: uuid.New(), Valid: true} }
	return newFixture(t, memoryStore{id: id()}, nil, id())
}

func TestSubscribeValidEmail(t *testing.T) {
	f := newMemoryFixture(t)
	res := f.post("/subscribe", `{"email":" Test@Example.com "}`)
	require.Equal(t, http.StatusOK, res.Status)
	require.Equal(t, "test@example.com", res.Get(t, "data", "email"))
	require.Equal(t, StatusSubscribed, res.Get(t, "data", "status"))
	require.Contains(t, res.Get(t, "data", "message"), "Thank you")
	msg, _ := f.lastMail()
	require.Equal(t, "test@example.com", msg.To)
}

func TestSubscribeRefusals(t *testing.T) {
	f := newMemoryFixture(t)
	f.refused(f.post("/subscribe", `{"email":"not-an-email"}`), "VALIDATION_ERROR", "email")
	f.refused(f.post("/subscribe", `{}`), "VALIDATION_ERROR", "email")
	f.refused(f.post("/subscribe", `{"email":"a@example.com","locale":"fr"}`), "VALIDATION_ERROR", "locale")
	f.refused(f.post("/subscribe", `[`), "INVALID_BODY", nil)
	f.refused(f.post("/confirm", `{"token":""}`), "VALIDATION_ERROR", "token")
	f.refused(f.post("/unsubscribe", `{}`), "VALIDATION_ERROR", "token")
	require.Empty(t, f.outbox.Outbox)

	f.store = pgtype.UUID{}
	f.refused(f.post("/subscribe", `{"email":"a@example.com"}`), "MISSING_TENANT", nil)
}

func TestSubscribeHidesFailures(t *testing.T) {
	f := newMemoryFixture(t)
	f.svc.Q = memoryStore{err: errors.New("relation is broken")}
	res := f.post("/subscribe", `{"email":"a@example.com"}`)
	require.Equal(t, http.StatusInternalServerError, res.Status)
	require.NotContains(t, res.Raw, "relation")
	require.Empty(t, f.outbox.Outbox)
}

func TestAddressAttemptsAreLimited(t *testing.T) {
	f := newMemoryFixture(t)
	var asked []string
	h := &Handler{Svc: f.svc, AddressAttempts: func(w http.ResponseWriter, _ *http.Request, email string) bool {
		asked = append(asked, email)
		w.WriteHeader(http.StatusTooManyRequests)
		return false
	}}
	res := web.Do(t, http.HandlerFunc(h.Subscribe), web.Caller{Tenant: f.store}, http.MethodPost, "/", `{"email":"a@example.com"}`)
	require.Equal(t, http.StatusTooManyRequests, res.Status)
	require.Equal(t, []string{"a@example.com"}, asked)
	require.Empty(t, f.outbox.Outbox)
}

func TestUnsubscribeToken(t *testing.T) {
	f := newMemoryFixture(t)
	id := pgtype.UUID{Bytes: uuid.New(), Valid: true}
	token := f.svc.unsubscribeToken(f.store, id)
	tenantID, subscriberID, ok := f.svc.readUnsubscribeToken(token)
	require.True(t, ok)
	require.Equal(t, f.store, tenantID)
	require.Equal(t, id, subscriberID)

	changed := []byte(token)
	changed[3] ^= 1
	other := &Service{Key: UnsubscribeKey("another secret")}
	for _, bad := range []string{"", "x", token[:40], token + "AAAA", string(changed), other.unsubscribeToken(f.store, id)} {
		_, _, ok := f.svc.readUnsubscribeToken(bad)
		require.False(t, ok, bad)
	}
}

func newPostgresFixture(t *testing.T, doubleOptIn bool) (*fixture, *fx.DB) {
	d := fx.Open(t)
	f := newFixture(t, d.Q, d.Q, d.Tenant())
	f.svc.DoubleOptIn = doubleOptIn
	return f, d
}

func TestDoubleOptInIntegration(t *testing.T) {
	f, d := newPostgresFixture(t, true)
	status := func(email string) string {
		return d.Str(`SELECT status FROM newsletter_subscribers WHERE tenant_id = $1 AND email = $2`, f.store, email)
	}
	subscribers := func() float64 {
		return web.Do(t, f.h, web.Caller{Tenant: f.store}, http.MethodGet, "/subscribers", "").Get(t, "meta", "total").(float64)
	}

	unknown := f.post("/subscribe", `{"email":"budi@example.test","locale":"en"}`)
	require.Equal(t, http.StatusOK, unknown.Status, unknown.Raw)
	require.Equal(t, StatusPending, unknown.Get(t, "data", "status"))
	msg, first := f.lastMail()
	require.Equal(t, "Confirm your subscription to the IT tenant newsletter", msg.Subject)
	require.Equal(t, StatusPending, status("budi@example.test"))
	require.Zero(t, subscribers(), "nobody has confirmed yet")
	list := web.Do(t, f.h, web.Caller{Tenant: f.store}, http.MethodGet, "/subscribers", "")
	require.Contains(t, list.Raw, `"status":"PENDING"`)
	require.NotContains(t, list.Raw, "oken")
	require.Zero(t, d.Int(`SELECT count(*) FROM newsletter_subscribers WHERE confirm_token_hash = $1`, first["confirm"]), "only the hash is stored")

	// Asking again replaces the link and keeps the language.
	require.Equal(t, unknown.Raw, f.post("/subscribe", `{"email":"budi@example.test"}`).Raw)
	msg, second := f.lastMail()
	require.Contains(t, msg.Subject, "Confirm")
	f.refused(f.post("/confirm", `{"token":"`+first["confirm"]+`"}`), "TOKEN_INVALID", nil)

	// Another store does not know the token.
	elsewhere := *f
	elsewhere.store = d.Tenant()
	f.refused(elsewhere.post("/confirm", `{"token":"`+second["confirm"]+`"}`), "TOKEN_INVALID", nil)

	// However often the button is pressed, the address is confirmed and welcomed once.
	sent := len(f.outbox.Outbox)
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := f.post("/confirm", `{"token":"`+second["confirm"]+`"}`)
			assert.JSONEq(t, `{"data":{"status":"SUBSCRIBED"}}`, res.Raw)
		}()
	}
	wg.Wait()
	require.Len(t, f.outbox.Outbox, sent+1)
	msg, _ = f.lastMail()
	require.Equal(t, "Welcome to the IT tenant newsletter", msg.Subject)
	require.NotContains(t, msg.Text, "voucher", "the store has none")
	require.EqualValues(t, 1, subscribers())

	// The answer does not tell that the address is known. Its owner is told.
	require.Equal(t, unknown.Raw, f.post("/subscribe", `{"email":"budi@example.test","locale":"id"}`).Raw)
	msg, known := f.lastMail()
	require.Equal(t, "You already receive the IT tenant newsletter", msg.Subject)
	require.Empty(t, known["confirm"])
	require.Equal(t, StatusSubscribed, status("budi@example.test"))

	// Unsubscribing works again and again, and ends the confirmation link.
	for range 2 {
		require.JSONEq(t, `{"data":{"status":"UNSUBSCRIBED"}}`, f.post("/unsubscribe", `{"token":"`+known["unsubscribe"]+`"}`).Raw)
	}
	require.Equal(t, StatusUnsubscribed, status("budi@example.test"))
	require.Zero(t, subscribers())
	f.refused(f.post("/confirm", `{"token":"`+second["confirm"]+`"}`), "TOKEN_INVALID", nil)
	f.refused(f.post("/unsubscribe", `{"token":"unknown"}`), "TOKEN_INVALID", nil)

	// Coming back needs a new confirmation. An old mail still unsubscribes.
	require.Equal(t, unknown.Raw, f.post("/subscribe", `{"email":"budi@example.test"}`).Raw)
	_, third := f.lastMail()
	require.Equal(t, StatusPending, status("budi@example.test"))
	require.Equal(t, http.StatusOK, f.post("/unsubscribe", `{"token":"`+first["unsubscribe"]+`"}`).Status)
	f.refused(f.post("/confirm", `{"token":"`+third["confirm"]+`"}`), "TOKEN_INVALID", nil)

	// A link works for seven days.
	f.post("/subscribe", `{"email":"siti@example.test"}`)
	_, late := f.lastMail()
	require.Equal(t, 1, d.Int(`SELECT count(*) FROM newsletter_subscribers WHERE email = 'siti@example.test' AND confirm_expires_at BETWEEN now() + interval '167 hours' AND now() + interval '168 hours'`))
	_, err := d.Pool.Exec(context.Background(), `UPDATE newsletter_subscribers SET confirm_expires_at = now() - interval '1 second' WHERE tenant_id = $1`, f.store)
	require.NoError(t, err)
	f.refused(f.post("/confirm", `{"token":"`+late["confirm"]+`"}`), "TOKEN_INVALID", nil)

	// The address may be gone by the time an old link is used.
	_, err = d.Pool.Exec(context.Background(), `DELETE FROM newsletter_subscribers WHERE tenant_id = $1`, f.store)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, f.post("/unsubscribe", `{"token":"`+late["unsubscribe"]+`"}`).Status)
}

func TestSingleOptInIntegration(t *testing.T) {
	f, d := newPostgresFixture(t, false)
	_, err := d.Pool.Exec(context.Background(), `INSERT INTO vouchers(tenant_id, code, kind, value) VALUES ($1, $2, 'fixed_amount', 50000) ON CONFLICT DO NOTHING`, f.store, welcomeVoucher)
	require.NoError(t, err)

	res := f.post("/subscribe", `{"email":"budi@example.test"}`)
	require.Equal(t, StatusSubscribed, res.Get(t, "data", "status"))
	msg, tokens := f.lastMail()
	require.Equal(t, "Selamat datang di buletin IT tenant", msg.Subject)
	require.Contains(t, msg.Text, "WELCOME50K untuk potongan Rp50.000")
	require.Empty(t, tokens["confirm"])

	// What a mail program sends (RFC 8058): a form, no tenant, the token in the query.
	oneClick := web.Do(t, f.h, web.Caller{}, http.MethodPost, "/unsubscribe?token="+tokens["unsubscribe"], "List-Unsubscribe=One-Click")
	require.Equal(t, http.StatusOK, oneClick.Status, oneClick.Raw)
	require.Equal(t, StatusUnsubscribed, d.Str(`SELECT status FROM newsletter_subscribers WHERE tenant_id = $1`, f.store))

	require.Equal(t, StatusSubscribed, f.post("/subscribe", `{"email":"budi@example.test","locale":"en"}`).Get(t, "data", "status"))
	msg, _ = f.lastMail()
	require.Equal(t, "Welcome to the IT tenant newsletter", msg.Subject)
	require.Equal(t, 1, d.Int(`SELECT count(*) FROM newsletter_subscribers WHERE tenant_id = $1 AND status = 'SUBSCRIBED' AND unsubscribed_at IS NULL`, f.store))
}
