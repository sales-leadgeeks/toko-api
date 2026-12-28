# Authentication & User Endpoints

> **Last Updated:** 2026-12-27

`POST /auth/password/forgot`, `/password/reset`, `/email/resend`, the `POST` requests under `/2fa` and wrong
passwords share one rate limit: 10 in 5 minutes from one address, then `429 RATE_LIMIT_EXCEEDED`. `POST /auth/login`
itself may be sent 60 times in 5 minutes. Requests without a bearer token need a
[CSRF token](README.md#csrf-token). A malformed body is `400 BAD_REQUEST` (`INVALID_BODY` under `/2fa`).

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

`name`, `email` and `password` (8 to 200 characters) are required. The email address is stored in
lower case.

`locale` is optional: the language of the mail to this person, `id` (default) or `en`. Change it
later with `PATCH /users/me`.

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
    "roles": ["customer"],
    "emailVerified": false,
    "locale": "id",
    "createdAt": "2025-12-07T10:00:00Z",
    "updatedAt": "2025-12-07T10:00:00Z"
  }
}
```

The new user becomes a customer of the store in `X-Tenant-ID`. The answer has no access token and sets
no refresh cookie: call login next. A mail with the link that confirms the address is sent; `POST /auth/email/resend` sends another
one. Login does not need a verified address.

**Errors:** `400 VALIDATION_ERROR` (a missing name, something that is not an address, the length of the password, or an unknown
`locale` with `details.field: "locale"`), `409 EMAIL_ALREADY_USED`.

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
      "email": "john@example.com",
      "roles": ["customer"],
      "emailVerified": true,
      "locale": "id",
      "createdAt": "2025-12-07T10:00:00Z",
      "updatedAt": "2025-12-07T10:00:00Z"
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
with two-factor sign-in (see 1.13); `429 RATE_LIMIT_EXCEEDED` (60 attempts or 10 wrong passwords in
5 minutes from one address, or 50 wrong passwords in 15 minutes for one account;
an address where the account is signed in already is not stopped by the second).

Login checks only the account, not the store: a user who is not a member of the store can sign in, and
then gets `403 TENANT_FORBIDDEN` from the endpoints of the store.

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
When a third request has already replaced that next cookie, the answer has only an
access token and no cookie. After 30 seconds, a previous value ends the session
(`401 UNAUTHORIZED`) and every holder of the session must sign in again.

A missing, unknown or expired cookie is also `401 UNAUTHORIZED`.

---

## 1.4 Logout

```http
POST /api/v1/auth/logout
Cookie: rt=...
```

**Response:** `204 No Content`, also without a cookie. Ends the session and clears the
refresh cookie. The access token stays valid until it expires.

---

## 1.5 Get Current User

```http
GET /api/v1/auth/me
Authorization: Bearer <token>
```

The user must be an ACTIVE member of the store in `X-Tenant-ID`
(`403 TENANT_FORBIDDEN` otherwise). `401 UNAUTHORIZED` means that the token is not valid or
the account no longer exists. A database failure is a `500`, not a `401`, so do not sign the user out
on a `5xx`.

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

- `locale`: the language of the user's mail, `id` or `en`.
- `role`: the caller's role in the resolved tenant: one of `owner`, `admin`,
  `manager`, `catalog`, `fulfillment`, `support`, `analyst`, or `customer` for
  non-staff. Present on this endpoint only (login/register responses omit it).
- `permissions`: the sorted permissions of `role` (`[]` for `customer`). Gate
  every tenant-scoped admin UI on this list, not on `role` (see 1.12).
- `roles`: global roles of the account (`users.roles`). Use them for one thing only: the platform-admin
  areas (webhooks, webhook deliveries, job queue, audit logs) are for users whose `roles`
  contain `"admin"`.
- `phone` is left out when the user has none.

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

**Response:** `204 No Content`, whether or not the address has an account. The link in the mail works
once, for one hour (`PASSWORD_RESET_TTL`).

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

**Response:** `200 OK`, also when a browser without a session sends the same token again.
```json
{
  "data": {
    "message": "email verified",
    "user": {
      "id": "uuid-here",
      "name": "John Doe",
      "email": "john@example.com",
      "roles": ["customer"],
      "emailVerified": true,
      "locale": "id",
      "createdAt": "2025-12-07T10:00:00Z",
      "updatedAt": "2025-12-08T09:00:00Z"
    }
  }
}
```

**Errors:** `400 INVALID_TOKEN`: token unknown, or older than 72 hours. `409 EMAIL_ALREADY_VERIFIED`: a token that has
verified the address before, from a browser with a session (the refresh cookie). Treat it as a success; its message can be shown.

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

The answer is the same for an address that is unknown or already verified.

---

## 1.10 List Sessions

```http
GET /api/v1/auth/sessions
Authorization: Bearer <token>
```

The last 100 active sessions, the latest first.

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
the refresh cookie, so send the request with credentials. `device` is the `User-Agent` of the
login. **Errors:** `401 UNAUTHORIZED`, `403 TENANT_FORBIDDEN`.

---

## 1.11 Logout Everywhere

```http
POST /api/v1/auth/logout/all
Authorization: Bearer <token>
```

**Response:** `204 No Content`. Revokes every refresh session of the caller and
clears the refresh cookie. Access tokens already issued stay valid until they
expire; only a password reset, and becoming staff for the first time, end those too, for every endpoint that needs a
signed-in customer. The cart, which works by its id, takes them until they expire. **Errors:** `401 UNAUTHORIZED`, `403 TENANT_FORBIDDEN`.

Push subscriptions of the account are deleted too: after the next sign-in send `POST /push/subscription` again when the
browser still has a subscription and the same account had made it. A password reset does the same.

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

**Platform admin.** Webhooks, webhook deliveries, the job queue and audit logs
belong to the whole server, not to one store. They need `admin` in the global
`users.roles`, and no role of a store grants them, not even `owner`. The caller must
also be staff of the store in the request (step 3 below).

**Order of the checks on `/api/v1/admin/*` and `/api/v1/analytics/*`:**

1. `401 UNAUTHORIZED`: no or invalid token.
2. `403 TENANT_FORBIDDEN`: no ACTIVE membership in the tenant.
3. `403 FORBIDDEN`, `details.required = "staff"`: member whose role is `customer`.
4. `403 FORBIDDEN`, `details.required = "platform-admin"`: platform-admin routes only.
5. `403 FORBIDDEN`, `details.required = "<permission>"`: role lacks the route's permission.
6. `404 FEATURE_DISABLED`: the feature of the endpoint is off.
7. The handler. A resource of another tenant is `404`, never `403`. Voucher codes,
   product and category slugs, brand names and slugs, and variant SKUs are unique per
   tenant, so another tenant's values never cause a `409 CONFLICT`
   ([ADR-011](../adr/011-tenant-rbac.md)).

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

`available` tells whether the caller may switch it on: staff while the feature is on. A new `setup`
replaces one that was not finished. A setup must be confirmed with `enable` within 15 minutes. The ten recovery codes
are shown once; each signs in once. `enable` and `recovery-codes` take the
six-digit code of the app; `disable` and `verify` also take a recovery code.

**Signing in.** `POST /auth/login` with the right password answers `401`:

```json
{ "error": { "code": "TWO_FACTOR_REQUIRED", "message": "two-factor code required",
  "details": { "challengeToken": "eyJ...", "expiresAt": "2026-12-27T08:05:00Z", "methods": ["totp", "recovery_code"] } } }
```

Send the challenge token with a code to `verify` within five minutes.

**Errors:** `400 TWO_FACTOR_CODE_INVALID` (wrong, or used before), `400
PASSWORD_INVALID`, `401 TWO_FACTOR_CHALLENGE_EXPIRED` (also a challenge token that is not valid), `403 FORBIDDEN` (setup by a
customer account), `409 EMAIL_NOT_VERIFIED` (setup before the address is confirmed), `409 TWO_FACTOR_ALREADY_ENABLED`, `409 TWO_FACTOR_NOT_ENABLED`,
`409 TWO_FACTOR_SETUP_REQUIRED`, `429 RATE_LIMIT_EXCEEDED` (10 wrong codes in 15
minutes for one account, or 10 requests in 5 minutes from one address, wrong passwords and password resets included).
