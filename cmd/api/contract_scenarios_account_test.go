package main

import (
	"regexp"

	"github.com/stretchr/testify/require"
)

// operations covers the endpoints outside /api/v1.
func (c *contract) operations() {
	c.call(request{op: "GET /health/live", want: 200})
	c.call(request{op: "GET /health/ready", want: 200})
	c.call(request{op: "GET /metrics", want: 200})
}

var tokenInMail = regexp.MustCompile(`token=([A-Za-z0-9_\-]+)`)

// mailedToken returns the token of the last mail sent to a.
func (c *contract) mailedToken(a account) string {
	c.t.Helper()
	m := tokenInMail.FindStringSubmatch(c.mail.sent[a.email])
	require.Len(c.t, m, 2, "no token was mailed to %s: %q", a.email, c.mail.sent[a.email])
	return m[1]
}

// accounts covers registration, sessions, the profile, addresses, privacy and
// account deletion. It uses its own account, which it deletes at the end.
func (c *contract) accounts() {
	a := c.register("account")
	c.call(request{op: "POST /api/v1/auth/register", want: 409, body: obj{"name": "Again", "email": a.email, "password": a.password}})
	c.call(request{op: "POST /api/v1/auth/register", want: 400, body: obj{"name": "", "email": "x", "password": "y"}})
	c.call(request{op: "POST /api/v1/auth/login", want: 401, body: obj{"email": a.email, "password": "wrong"}})

	c.call(request{op: "POST /api/v1/auth/email/resend", want: 200, body: obj{"email": a.email}})
	c.call(request{op: "POST /api/v1/auth/email/verify", want: 200, body: obj{"token": c.mailedToken(a)}})
	c.call(request{op: "POST /api/v1/auth/email/verify", want: 400, body: obj{"token": "unknown"}})

	c.call(request{op: "GET /api/v1/auth/me", as: a, want: 200})
	c.call(request{op: "GET /api/v1/auth/me", as: c.owner, want: 200})
	c.call(request{op: "PATCH /api/v1/users/me", as: a, want: 200, body: obj{"name": "Renamed", "phone": "081234567890"}})
	c.call(request{op: "PATCH /api/v1/users/me", as: a, want: 400, body: obj{}})
	c.call(request{op: "GET /api/v1/auth/me", as: a, want: 200})
	c.call(request{op: "GET /api/v1/auth/sessions", as: a, want: 200})

	login := c.call(request{op: "POST /api/v1/auth/login", want: 200, body: obj{"email": a.email, "password": a.password}})
	refreshed := c.call(request{op: "POST /api/v1/auth/refresh", cookies: login.cookies, want: 200})
	c.call(request{op: "POST /api/v1/auth/refresh", want: 401})
	c.call(request{op: "POST /api/v1/auth/logout", cookies: refreshed.cookies, want: 204})
	c.call(request{op: "POST /api/v1/auth/logout/all", as: a, want: 204})

	c.call(request{op: "POST /api/v1/auth/password/forgot", want: 204, body: obj{"email": a.email}})
	a.password = "Contract-pass-2"
	c.call(request{op: "POST /api/v1/auth/password/reset", want: 204, body: obj{"token": c.mailedToken(a), "newPassword": a.password}})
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
	c.call(request{op: "DELETE /api/v1/users/me", as: a, want: 204})
}

func addressBody() obj {
	return obj{
		"label": "Rumah", "receiverName": "Budi", "phone": "081234567890", "country": "ID",
		"province": "DKI Jakarta", "city": "Jakarta Pusat", "postalCode": "10110",
		"addressLine1": "Jl. Merdeka 1", "addressLine2": "Lantai 2", "isDefault": true,
	}
}
