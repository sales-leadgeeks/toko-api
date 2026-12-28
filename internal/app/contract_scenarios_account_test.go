package app

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // RFC 6238
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"regexp"
	"time"

	"github.com/stretchr/testify/require"
)

// operations covers the endpoints outside /api/v1.
func (c *contract) operations() {
	c.call(request{op: "GET /health/live", want: 200})
	c.call(request{op: "GET /health/ready", want: 200})
	c.call(request{op: "GET /metrics", want: 200})
}

var tokenInMail = regexp.MustCompile(`token=([A-Za-z0-9_\-]+)`)

// mailedToken waits for a mail to a that links to page and returns its token. The API
// sends account mail after it has answered.
func (c *contract) mailedToken(a account, page string) string {
	c.t.Helper()
	var body string
	require.Eventually(c.t, func() bool {
		body = c.mail.take(a.email, page)
		return body != ""
	}, 5*time.Second, 5*time.Millisecond, "no mail to %s", a.email)
	m := tokenInMail.FindStringSubmatch(body)
	require.Len(c.t, m, 2, "no token in %q", body)
	return m[1]
}

// accounts covers registration, sessions, the profile, addresses, privacy and
// account deletion. It uses its own account, which it deletes at the end.
func (c *contract) accounts() {
	a := c.register("account")
	c.call(request{op: "POST /api/v1/auth/register", want: 409, body: obj{"name": "Again", "email": a.email, "password": a.password}})
	c.call(request{op: "POST /api/v1/auth/register", want: 400, body: obj{"name": "", "email": "x", "password": "y"}})
	c.call(request{op: "POST /api/v1/auth/login", want: 401, body: obj{"email": a.email, "password": "wrong"}})

	// Guessing one account's password stops, wherever the attempts come from.
	guess := obj{"email": "Nobody-" + c.run + "@example.test", "password": "wrong"}
	for range 50 {
		c.call(request{op: "POST /api/v1/auth/login", want: 401, body: guess})
	}
	guess["email"] = "nobody-" + c.run + "@example.test "
	c.call(request{op: "POST /api/v1/auth/login", want: 429, body: guess})

	c.call(request{op: "POST /api/v1/auth/email/resend", want: 200, body: obj{"email": a.email}})
	confirm := request{op: "POST /api/v1/auth/email/verify", want: 200, body: obj{"token": c.mailedToken(a, "/verify-email")}}
	c.call(confirm)
	c.call(confirm) // the page of the storefront sends it more than once
	confirm.cookies = c.call(request{op: "POST /api/v1/auth/login", want: 200, body: obj{"email": a.email, "password": a.password}}).cookies
	confirm.want = 409 // and without end for somebody who is signed in, unless it is told to stop
	c.call(confirm)
	c.call(request{op: "POST /api/v1/auth/email/verify", want: 400, body: obj{"token": "unknown"}})

	c.call(request{op: "GET /api/v1/auth/me", as: a, want: 200})
	c.call(request{op: "GET /api/v1/auth/me", as: c.owner, want: 200})
	c.call(request{op: "PATCH /api/v1/users/me", as: a, want: 200, body: obj{"name": "Renamed", "phone": "081234567890"}})
	c.call(request{op: "PATCH /api/v1/users/me", as: a, want: 400, body: obj{}})
	require.Equal(c.t, "id", c.call(request{op: "GET /api/v1/auth/me", as: a, want: 200}).str("data.locale"))
	c.call(request{op: "PATCH /api/v1/users/me", as: a, want: 200, body: obj{"locale": "en"}})
	c.call(request{op: "PATCH /api/v1/users/me", as: a, want: 400, body: obj{"locale": "fr"}})
	require.Equal(c.t, "en", c.call(request{op: "GET /api/v1/auth/me", as: a, want: 200}).str("data.locale"))
	c.call(request{op: "POST /api/v1/auth/register", want: 201, body: obj{"name": "English", "email": "english-" + c.run + "@example.test", "password": a.password, "locale": "en"}})
	c.call(request{op: "GET /api/v1/auth/me", as: a, want: 200})
	c.call(request{op: "GET /api/v1/auth/sessions", as: a, want: 200})

	login := c.call(request{op: "POST /api/v1/auth/login", want: 200, body: obj{"email": a.email, "password": a.password}})
	refreshed := c.call(request{op: "POST /api/v1/auth/refresh", cookies: login.cookies, want: 200})
	c.call(request{op: "POST /api/v1/auth/refresh", want: 401})
	c.call(request{op: "POST /api/v1/auth/logout", cookies: refreshed.cookies, want: 204})
	c.call(request{op: "POST /api/v1/auth/logout/all", as: a, want: 204})

	c.call(request{op: "POST /api/v1/auth/password/forgot", want: 204, body: obj{"email": a.email}})
	a.password = "Contract-pass-2"
	c.call(request{op: "POST /api/v1/auth/password/reset", want: 204, body: obj{"token": c.mailedToken(a, "/reset-password"), "newPassword": a.password}})
	c.call(request{op: "POST /api/v1/auth/password/reset", want: 400, body: obj{"token": "unknown", "newPassword": a.password}})
	a = c.signIn(a)

	address := c.call(request{op: "POST /api/v1/users/me/addresses", as: a, want: 201, body: addressBody()}).str("data.id")
	c.call(request{op: "POST /api/v1/users/me/addresses", as: a, want: 400, body: obj{"receiverName": ""}})
	c.call(request{op: "GET /api/v1/users/me/addresses", as: a, want: 200})
	c.call(request{op: "PATCH /api/v1/users/me/addresses/{addressID}", path: []string{address}, as: a, want: 200, body: obj{"label": "Kantor"}})
	c.call(request{op: "PATCH /api/v1/users/me/addresses/{addressID}", path: []string{address}, as: a, want: 400, body: obj{"city": ""}})
	c.call(request{op: "DELETE /api/v1/users/me/addresses/{addressID}", path: []string{address}, as: a, want: 204})
	c.call(request{op: "DELETE /api/v1/users/me/addresses/{addressID}", path: []string{address}, as: a, want: 404})

	c.call(request{op: "GET /api/v1/users/me/privacy", as: a, want: 200})
	c.call(request{op: "PUT /api/v1/users/me/privacy", as: a, want: 200, body: obj{
		"marketingEmails": false, "orderUpdates": true, "securityAlerts": true,
		"profileVisibility": "private", "dataProcessing": true, "analyticsTracking": false,
	}})
	c.call(request{op: "PUT /api/v1/users/me/privacy", as: a, want: 400, body: obj{"profileVisibility": "x"}})
	c.call(request{op: "GET /api/v1/users/me/data-export", as: a, want: 200})
	c.exec(`INSERT INTO orders(tenant_id, user_id, status, pricing_subtotal, pricing_total) VALUES ($1, $2, 'SHIPPED', 1000, 1000)`, c.tenant, a.id)
	c.call(request{op: "GET /api/v1/users/me/data-export", as: a, want: 200})
	c.call(request{op: "DELETE /api/v1/users/me", as: a, want: 409})
	c.exec(`UPDATE orders SET status = 'DELIVERED' WHERE user_id = $1`, a.id)
	c.call(request{op: "DELETE /api/v1/users/me", as: a, want: 204})
	require.Equal(c.t, 1, c.db.Int(`SELECT count(*) FROM audit_logs WHERE actor_user_id = $1 AND method = 'DELETE' AND path = '/api/v1/users/me' AND status = 204`, a.id),
		"a deleted account is on record")
}

// twoFactor covers two-factor sign-in, with a staff account of its own.
func (c *contract) twoFactor() {
	a := c.register("two-factor")
	c.call(request{op: "GET /api/v1/auth/2fa", as: a, want: 200})
	c.call(request{op: "GET /api/v1/auth/2fa", want: 401})
	c.call(request{op: "POST /api/v1/auth/2fa/setup", as: a, want: 403, body: obj{"password": a.password}})
	c.exec(`UPDATE tenant_memberships SET role = 'SUPPORT' WHERE user_id = $1`, a.id)

	c.call(request{op: "POST /api/v1/auth/2fa/setup", as: a, want: 409, body: obj{"password": a.password}})
	c.exec(`UPDATE users SET email_verified_at = now() WHERE id = $1`, a.id)
	c.call(request{op: "POST /api/v1/auth/2fa/enable", as: a, want: 409, body: obj{"code": "000000"}})
	c.call(request{op: "POST /api/v1/auth/2fa/setup", as: a, want: 400, body: obj{"password": "wrong"}})
	secret, err := base32.StdEncoding.DecodeString(
		c.call(request{op: "POST /api/v1/auth/2fa/setup", as: a, want: 200, body: obj{"password": a.password}}).str("data.secret"))
	require.NoError(c.t, err)
	// A code works once, so each use takes the next of the three accepted steps.
	step := time.Now().Unix()/30 - 1
	next := func() string { code := authenticatorCode(secret, step); step++; return code }

	c.call(request{op: "POST /api/v1/auth/2fa/enable", as: a, want: 400, body: obj{"code": "12"}})
	c.call(request{op: "POST /api/v1/auth/2fa/enable", as: a, want: 200, body: obj{"code": next()}})
	c.call(request{op: "POST /api/v1/auth/2fa/setup", as: a, want: 409, body: obj{"password": a.password}})
	recovery := c.call(request{op: "POST /api/v1/auth/2fa/recovery-codes", as: a, want: 200, body: obj{"code": next()}}).str("data.recoveryCodes.0")
	c.call(request{op: "GET /api/v1/auth/2fa", as: a, want: 200})

	challenge := c.call(request{op: "POST /api/v1/auth/login", want: 401, body: obj{"email": a.email, "password": a.password}}).str("error.details.challengeToken")
	c.call(request{op: "POST /api/v1/auth/2fa/verify", want: 400, body: obj{"challengeToken": challenge, "code": "wrong"}})
	c.call(request{op: "POST /api/v1/auth/2fa/verify", want: 401, body: obj{"challengeToken": "expired", "code": recovery}})
	c.call(request{op: "POST /api/v1/auth/2fa/verify", want: 200, body: obj{"challengeToken": challenge, "code": recovery}})

	c.call(request{op: "POST /api/v1/auth/2fa/disable", as: a, want: 400, body: obj{"password": "wrong", "code": "wrong"}})
	c.call(request{op: "POST /api/v1/auth/2fa/disable", as: a, want: 204, body: obj{"password": a.password, "code": next()}})
	c.call(request{op: "POST /api/v1/auth/2fa/disable", as: a, want: 409, body: obj{"password": a.password, "code": "000000"}})
	c.signIn(a)
}

// authenticatorCode is what an authenticator app shows (RFC 6238), computed here
// apart from the code under test.
func authenticatorCode(secret []byte, step int64) string {
	mac := hmac.New(sha1.New, secret)
	_ = binary.Write(mac, binary.BigEndian, step)
	sum := mac.Sum(nil)
	offset := sum[19] & 15
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[offset:])&0x7fffffff%1000000)
}

func addressBody() obj {
	return obj{
		"label": "Rumah", "receiverName": "Budi", "phone": "081234567890", "country": "ID",
		"province": "DKI Jakarta", "city": "Jakarta Pusat", "postalCode": "10110",
		"addressLine1": "Jl. Merdeka 1", "addressLine2": "Lantai 2", "isDefault": true,
	}
}
