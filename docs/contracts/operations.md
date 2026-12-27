# Tenant Operations

> **Last Updated:** 2026-12-27

A tenant is a store. Send its id in `X-Tenant-ID` ([README](README.md#the-store)).

| Endpoint | Who | What |
|---|---|---|
| `GET /api/v1/storefront/config` | public | look, contacts, currency and features of the store |
| `GET /api/v1/tenant` | member of the store | id, slug, name and status of the store |
| `POST /api/v1/onboarding` | platform administrator, or any member with `STORE_SIGNUP_ENABLED=true` | creates a new store |
| `GET`/`PATCH /api/v1/admin/settings` | `settings:read` / `settings:write` | settings, see [admin.md](admin.md) |
| `POST /api/v1/admin/onboarding` | `settings:write` | marks the setup of the store as completed |

Customers and inventory of a store are in [admin.md](admin.md).

## Storefront configuration

`GET /api/v1/storefront/config` answers with `tenant`, `branding`, `contact`, `social`, `locale` and `features`
(`StorefrontConfig` in the spec). A value the store has not set is `null`. Staff change the values with
`PATCH /api/v1/admin/settings` (`branding`, `contact`, `social`, `storeName`, `contactEmail`, `contactPhone`). Browsers may keep
the answer for 60 seconds, so a change can take that long to show. An unknown store is `404 NOT_FOUND`.

## Create a store

```http
POST /api/v1/onboarding
Authorization: Bearer <token>
```

```json
{ "name": "Toko Baru", "slug": "toko-baru" }
```

`slug` has 2 to 63 letters, digits and hyphens, with no hyphen at either end; it is stored in lower case. `admin`, `api`, `app`,
`assets`, `cdn`, `mail`, `media`, `smtp`, `static` and `www` are reserved. `name` has at most 100 characters. The answer is
`201` with `{"data": {"id", "slug", "name", "role": "OWNER"}}`, and the header `X-Tenant-ID` has the id too. The caller
becomes the owner of the store. The caller must be a member of the store in the request, for example of the default one,
and a platform administrator unless the server has `STORE_SIGNUP_ENABLED=true`: then every customer can open one.

**Errors:** `400 BAD_REQUEST` (no name, or a slug that is not valid), `403 FORBIDDEN` (not a platform administrator), `409 TENANT_EXISTS` (the slug is taken), `409
LIMIT_REACHED` (an account can own ten stores).
