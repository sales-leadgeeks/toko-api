# Authentication & User Endpoints

> **Last Updated:** 2026-12-27

## 1.1 Register

```http
POST /api/v1/auth/register
Content-Type: application/json
```

**Request:**
```json
{
  "name": "John Doe",
  "email": "john@example.com",
  "password": "SecurePass123!",
  "locale": "id"
}
```

`locale` is optional: the language of the mail to this person, `id` (default) or `en`.
Anything else is `400 VALIDATION_ERROR` with `details.field: "locale"`. Change it later
with `PATCH /users/me`.

`referralCode` is optional: the code of the customer who sent the link
([Loyalty](loyalty.md#7-referrals)). A code that does not work is ignored, and the answer
is the same with and without it.

**Response:** `201 Created`
```json
{
  "data": {
    "id": "uuid-here",
    "name": "John Doe",
    "email": "john@example.com",
    "locale": "id",
    "createdAt": "2025-12-07T10:00:00Z"
  }
}
```

Register returns only the created `<User>`: no access token is issued and no refresh cookie is set. Clients call `POST /api/v1/auth/login` next to sign in (login does not require a verified email).

---

## 1.2 Login

```http
POST /api/v1/auth/login
Content-Type: application/json
```

**Request:**
```json
{
  "email": "john@example.com",
  "password": "SecurePass123!"
}
```

**Response:** `200 OK`
```json
{
  "data": {
    "user": {
      "id": "uuid-here",
      "name": "John Doe",
      "email": "john@example.com"
    },
    "accessToken": "eyJhbGc...",
    "accessTokenExpiresAt": "2026-12-27T08:15:00Z",
    "refreshTokenExpiresAt": "2027-01-26T08:00:00Z"
  }
}
```

**Set-Cookie:** `rt=...; HttpOnly; Path=/api/v1/auth` (the name is
`REFRESH_COOKIE_NAME`).

**Errors:** `401 INVALID_CREDENTIALS`; `401 TWO_FACTOR_REQUIRED` for an account
with two-factor sign-in (see 1.13); `429 RATE_LIMIT_EXCEEDED` after 10 attempts in
5 minutes from one address, or 20 in 15 minutes for one account.

---

## 1.3 Refresh Token

```http
POST /api/v1/auth/refresh
Cookie: rt=...
```

**Response:** `200 OK`
```json
{
  "data": {
    "accessToken": "eyJhbGc..."
  },
  "accessToken": "eyJhbGc..."
}
```

Read `data.accessToken`; the top-level copy is for older clients.

Each refresh replaces the cookie. The previous cookie value still answers for 30
seconds, with the same next cookie, so two tabs or a repeated request are fine.
After that, a previous value ends the session (`401 UNAUTHORIZED`) and every
holder of the session must sign in again.

---

## 1.4 Logout

```http
POST /api/v1/auth/logout
Cookie: rt=...
```

**Response:** `204 No Content`. Ends the session and clears the refresh cookie.

---

## 1.5 Get Current User

```http
GET /api/v1/auth/me
Authorization: Bearer <token>
```

Requires `X-Tenant-ID` (or a tenant subdomain) and an ACTIVE membership in
that tenant (`403 TENANT_FORBIDDEN` otherwise).

**Response:** `200 OK`
```json
{
  "data": {
    "id": "uuid-here",
    "name": "John Doe",
    "email": "john@example.com",
    "phone": "+6281234567890",
    "roles": ["customer"],
    "role": "manager",
    "permissions": ["analytics:read", "catalog:read", "catalog:write", "..."],
    "emailVerified": false,
    "locale": "id",
    "createdAt": "2025-12-07T10:00:00Z",
    "updatedAt": "2025-12-07T10:00:00Z"
  }
}
```

- `locale` — the language of the user's mail, `id` or `en`.
- `role` — the caller's role in the resolved tenant: one of `owner`, `admin`,
  `manager`, `catalog`, `fulfillment`, `support`, `analyst`, or `customer` for
  non-staff. Present on this endpoint only (login/register responses omit it).
- `permissions` — the sorted permissions of `role` (`[]` for `customer`). Gate
  every tenant-scoped admin UI on this list, not on `role` (see 1.12).
- `roles` — legacy global roles (`users.roles`), kept for compatibility. Its
  only remaining gating use: the platform-admin areas (webhooks, webhook
  deliveries, job queue, audit logs, `/analytics/*`) are available iff `roles`
  contains `"admin"`.

---

## 1.6 Forgot Password

```http
POST /api/v1/auth/password/forgot
Content-Type: application/json
```

**Request:**
```json
{
  "email": "john@example.com"
}
```

**Response:** `204 No Content`, whether or not the address has an account.

---

## 1.7 Reset Password

```http
POST /api/v1/auth/password/reset
Content-Type: application/json
```

**Request:**
```json
{
  "token": "reset-token-from-email",
  "newPassword": "NewSecurePass123!"
}
```

**Response:** `204 No Content`. Every session of the account ends and its other
reset links stop working. Two-factor sign-in stays on. The owner of the account gets a
mail about the change.

**Errors:** `400 INVALID_TOKEN` (unknown, used or older than `PASSWORD_RESET_TTL`),
`400 WEAK_PASSWORD` (a password has 8 to 200 characters).

---

## 1.8 Verify Email

```http
POST /api/v1/auth/email/verify
Content-Type: application/json
```

**Request:**
```json
{
  "token": "verification-token-from-email"
}
```

**Response:** `200 OK`
```json
{
  "data": {
    "message": "email verified",
    "user": {
      "id": "uuid-here",
      "name": "John Doe",
      "email": "john@example.com",
      "emailVerified": true,
      "createdAt": "2025-12-07T10:00:00Z",
      "updatedAt": "2025-12-08T09:00:00Z"
    }
  }
}
```

**Errors:** `400 INVALID_TOKEN` — token unknown, already used, or expired. Tokens
are single-use and valid for 72 hours.

---

## 1.9 Resend Verification Email

```http
POST /api/v1/auth/email/resend
Content-Type: application/json
```

**Request:**
```json
{
  "email": "john@example.com"
}
```

**Response:** `200 OK`
```json
{
  "data": {
    "message": "verification email sent"
  }
}
```

Always returns `200` — unknown and already-verified addresses are indistinguishable
from successful sends so the endpoint cannot be used to enumerate accounts.

---

## 1.10 List Sessions

```http
GET /api/v1/auth/sessions
Authorization: Bearer <token>
```

**Response:** `200 OK`
```json
{
  "data": [
    {
      "id": "session-uuid",
      "device": "Chrome on macOS",
      "ipAddress": "203.0.113.9",
      "lastActive": "2026-10-25T08:00:00Z",
      "current": true
    }
  ]
}
```

The signed-in devices, the last active one first. `lastActive` is when the session
last refreshed its access token. `current` marks the caller's own session; it needs
the refresh cookie, so send the request with credentials. `location` is not
populated yet (omitted). **Errors:**
`401 UNAUTHORIZED`, `403 TENANT_FORBIDDEN`.

---

## 1.11 Logout Everywhere

```http
POST /api/v1/auth/logout/all
Authorization: Bearer <token>
```

**Response:** `204 No Content`. Revokes every refresh session of the caller and
clears the refresh cookie. Access tokens already issued stay valid until they
expire. **Errors:** `401 UNAUTHORIZED`, `403 TENANT_FORBIDDEN`.

---

## 1.12 Roles & Permissions

Authorization for admin endpoints comes from the caller's membership role in
the resolved tenant (`tenant_memberships.role`), not from the global
`users.roles`. A role change takes effect on the caller's next request.

**Permissions:** `catalog:read`, `catalog:write`, `inventory:read`,
`inventory:write`, `orders:read`, `orders:write`, `returns:read`,
`returns:write`, `refunds:write`, `customers:read`, `support:read`,
`support:write`, `promotions:read`, `promotions:write`, `analytics:read`,
`settings:read`, `settings:write`, `staff:read`, `staff:manage`.

| Role | Permissions |
|---|---|
| `owner` | all |
| `admin` | all (cannot grant `owner` or change/revoke an owner) |
| `manager` | all except `settings:write`, `staff:manage` |
| `catalog` | `catalog:read`, `catalog:write`, `inventory:read`, `inventory:write`, `promotions:read` |
| `fulfillment` | `orders:read`, `orders:write`, `returns:read`, `returns:write`, `inventory:read`, `customers:read` |
| `support` | `support:read`, `support:write`, `orders:read`, `returns:read`, `returns:write`, `customers:read` |
| `analyst` | `analytics:read`, `orders:read`, `catalog:read`, `promotions:read`, `customers:read` |
| `customer` | none (non-staff; cannot reach `/admin`) |

`GET /api/v1/admin/roles` returns this matrix from the server; render role
pickers from it.

**Platform admin.** Webhooks, webhook deliveries, the job queue, audit logs and
`/api/v1/analytics/*` are platform-global (not tenant-scoped) and are outside
the matrix: they require the global `users.roles` to contain `admin`, exactly
as before, so no tenant role (not even `owner` of a self-created tenant)
grants them. Existing global admins also became `admin` in every tenant they
belong to, so their access is unchanged. `/api/v1/analytics/*` moves to
`analytics:read` once it is tenant-scoped.

**Error precedence on `/api/v1/admin/*`:**

1. `401 UNAUTHORIZED` — no or invalid token.
2. `403 TENANT_FORBIDDEN` — no ACTIVE membership in the tenant.
3. `403 FORBIDDEN`, `details.required = "staff"` — member whose role is `customer`.
4. `403 FORBIDDEN`, `details.required = "platform-admin"` — platform-admin routes only.
5. `403 FORBIDDEN`, `details.required = "<permission>"` — role lacks the route's permission.
6. The handler. Reading, changing or deleting a resource of another tenant
   by id or code returns `404`, never `403`. Voucher codes, product/category
   slugs, brand names/slugs and variant SKUs are unique per tenant, so another
   tenant's values never cause a `409 CONFLICT` (see ADR-011, Consequences).

```json
{ "error": { "code": "FORBIDDEN", "message": "insufficient permissions", "details": { "required": "orders:write" } } }
```

---

## 1.13 Two-factor sign-in (staff)

Optional, per account, with an authenticator app (TOTP). Staff can switch it on
while the server has `STAFF_2FA_ENABLED=true`; otherwise these endpoints answer
`404 FEATURE_DISABLED`, except `disable` and `verify`, which always work.

| Endpoint | Request | Answer |
|---|---|---|
| `GET /auth/2fa` | | `{"data": {"enabled", "available", "recoveryCodesRemaining"}}` |
| `POST /auth/2fa/setup` | `{"password"}` | `{"data": {"secret", "otpauthUrl", "expiresAt"}}` |
| `POST /auth/2fa/enable` | `{"code"}` | `{"data": {"enabled": true, "recoveryCodes": [...]}}` |
| `POST /auth/2fa/recovery-codes` | `{"code"}` | `{"data": {"recoveryCodes": [...]}}` |
| `POST /auth/2fa/disable` | `{"password", "code"}` | `204` |
| `POST /auth/2fa/verify` | `{"challengeToken", "code"}` | as login, with the refresh cookie |

A setup must be confirmed with `enable` within 15 minutes. The ten recovery codes
are shown once; each signs in once. `enable` and `recovery-codes` take the
six-digit code of the app; `disable` and `verify` also take a recovery code.

**Signing in.** `POST /auth/login` with the right password answers `401`:

```json
{ "error": { "code": "TWO_FACTOR_REQUIRED", "message": "two-factor code required",
  "details": { "challengeToken": "eyJ...", "expiresAt": "2026-12-27T08:05:00Z", "methods": ["totp", "recovery_code"] } } }
```

Send the challenge token with a code to `verify` within five minutes.

**Errors:** `400 TWO_FACTOR_CODE_INVALID` (wrong, or used before), `400
PASSWORD_INVALID`, `401 TWO_FACTOR_CHALLENGE_EXPIRED`, `403 FORBIDDEN` (setup by a
customer account), `409 TWO_FACTOR_ALREADY_ENABLED`, `409 TWO_FACTOR_NOT_ENABLED`,
`409 TWO_FACTOR_SETUP_REQUIRED`, `429 RATE_LIMIT_EXCEEDED` (10 wrong codes in 15
minutes for one account, or 10 requests in 5 minutes from one address).
