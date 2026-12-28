# Quick start for frontend developers

How a web shop signs in, shows products, fills a cart and pays. The code needs no library.

- Every endpoint, field and error: [`openapi.yaml`](../openapi.yaml), and [contracts/README.md](contracts/README.md) with examples.
- Types used below: [types.ts](types.ts).
- What changed for the storefront: [WEB_HANDOFF.md](WEB_HANDOFF.md).

## 1. What every request needs

```bash
# .env.local of the web shop
NEXT_PUBLIC_API_URL=http://localhost:8080/api/v1
NEXT_PUBLIC_STORE_ID=            # id of the store, from GET /storefront/config
```

Paths below start after `/api/v1`. Send:

| What | When |
|---|---|
| `credentials: 'include'` | Always. The refresh token is an `HttpOnly` cookie. |
| `Authorization: Bearer <accessToken>` | When somebody is signed in, on cart requests too. |
| `X-CSRF-Token` with the value of the cookie `X-CSRF-Token` | On `POST`, `PUT`, `PATCH` and `DELETE` without a bearer token: register, sign in, refresh, guest carts. Any `GET` sets the cookie, except those of `/storefront/config` and `/loyalty/program`, which are cached. |
| `X-Tenant-ID: <store id>` | In production always ([why](DESIGN.md#stores)). On `localhost` the default store answers without it. |

The origin of the shop must be in `CORS_ALLOWED_ORIGINS`. When shop and API run on different
hosts, set `SECURITY_CSRF_COOKIE_DOMAIN` to the domain they share, otherwise the page cannot read
the CSRF cookie.

## 2. A client

```ts
import type { ApiError, ApiResponse, LoginResponse } from './types';

const API = process.env.NEXT_PUBLIC_API_URL;
const STORE = process.env.NEXT_PUBLIC_STORE_ID;

let accessToken: string | null = null; // in memory: scripts cannot steal it from storage
let refreshing: Promise<boolean> | null = null;

export class ApiFailure extends Error {
  constructor(readonly status: number, readonly code: string, message: string, readonly details?: unknown) {
    super(message);
  }
}

function csrfToken(): string {
  const cookie = document.cookie.split('; ').find((c) => c.startsWith('X-CSRF-Token='));
  return cookie ? cookie.slice('X-CSRF-Token='.length) : '';
}

async function send(method: string, path: string, body?: unknown, extra?: Record<string, string>, token = accessToken) {
  const headers: Record<string, string> = { ...extra };
  if (STORE) headers['X-Tenant-ID'] = STORE;
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (token) {
    headers.Authorization = `Bearer ${token}`;
  } else if (method !== 'GET') {
    if (!csrfToken()) await fetch(`${API}/categories`, { credentials: 'include', cache: 'no-store' });
    headers['X-CSRF-Token'] = csrfToken();
  }
  return fetch(API + path, {
    method,
    headers,
    credentials: 'include',
    body: body === undefined ? undefined : JSON.stringify(body),
  });
}

/** Gets a new access token. Call it once when the page loads: true means signed in. */
export function refresh(): Promise<boolean> {
  refreshing ??= (async () => {
    const res = await send('POST', '/auth/refresh', undefined, undefined, null);
    accessToken = res.ok ? (await res.json()).data.accessToken : null;
    return res.ok;
  })().finally(() => {
    refreshing = null;
  });
  return refreshing;
}

export async function api<T>(method: string, path: string, body?: unknown, headers?: Record<string, string>): Promise<T> {
  const signedIn = accessToken !== null;
  let res = await send(method, path, body, headers);
  if (res.status === 401 && signedIn && (await refresh())) res = await send(method, path, body, headers);
  if (res.status === 204) return undefined as T;
  const answer = await res.json();
  if (!res.ok) {
    const { code, message, details } = (answer as ApiError).error;
    throw new ApiFailure(res.status, code, message, details);
  }
  return answer as T;
}

export async function login(email: string, password: string) {
  const { data } = await api<ApiResponse<LoginResponse>>('POST', '/auth/login', { email, password });
  accessToken = data.accessToken;
  return data.user;
}

export async function logout() {
  await api<void>('POST', '/auth/logout');
  accessToken = null;
}
```

- An access token lasts 15 minutes (`ACCESS_TOKEN_TTL`). The client above gets a new one after a `401`.
- `POST /auth/register` answers with the user and no token. Call `login` next.
- An account with two-factor sign-in gets `401 TWO_FACTOR_REQUIRED` from login. Send
  `details.challengeToken` and the code to `POST /auth/2fa/verify`.

## 3. Products

```ts
import type { ProductListParams, ProductListResponse } from './types';

export function products(params: ProductListParams) {
  const query = new URLSearchParams(Object.entries(params).map(([key, value]) => [key, String(value)]));
  return api<ProductListResponse>('GET', `/products?${query}`);
}
```

`products({ q: 'sepatu', inStock: true, include: 'facets', sort: 'price:asc' })` also returns
`facets` for the filters and `meta` about the search: `searchMode: 'fuzzy'` means that only similar
titles were found, and `suggestions` come when nothing was. One product is `GET /products/{slug}`.

## 4. Cart

```ts
import type { AddCartItemRequest, Cart, CreateCartResponse } from './types';

/** The cart of this browser. Keep the id, for example in localStorage. */
export async function createCart() {
  return (await api<ApiResponse<CreateCartResponse>>('POST', '/carts', {})).data.cartId;
}

export async function addToCart(cartId: string, item: AddCartItemRequest) {
  return (await api<ApiResponse<Cart>>('POST', `/carts/${cartId}/items`, item)).data;
}

/** After the sign-in. Use the returned id from now on. */
export async function mergeCart(guestCartId: string) {
  return (await api<ApiResponse<{ cartId: string }>>('POST', '/carts/merge', { cartId: guestCartId })).data.cartId;
}
```

- `GET /carts/{id}` returns the lines with current prices. `priceChanges` lists what changed since the last look.
- Changing and removing a line answers with the whole cart, so replace your copy with the answer.
- `POST /carts/{id}/apply-voucher` with `{code}` answers `400` with `VOUCHER_INVALID`, `VOUCHER_MIN_SPEND` or
  `VOUCHER_ALREADY_USED`. A cart has one voucher.
- Send the token with every cart request of a signed-in customer. A token that is no longer valid is `401`: refresh it.

## 5. Checkout

```ts
import type { Address, AddressRequest, CheckoutRequest, CheckoutResponse, ShippingRate } from './types';

export async function saveAddress(address: AddressRequest) {
  return (await api<ApiResponse<Address>>('POST', '/users/me/addresses', address)).data;
}

export async function shippingRates(cartId: string, city: string, courier = 'jne') {
  return (await api<ApiResponse<ShippingRate[]>>('POST', `/carts/${cartId}/quote/shipping`, { destination: city, courier })).data;
}

export async function placeOrder(order: CheckoutRequest, attempt: string) {
  return (await api<ApiResponse<CheckoutResponse>>('POST', '/checkout', order, { 'Idempotency-Key': attempt })).data;
}
```

1. `shippingService` is `<courier>-<service>` of a rate in lower case, for example `jne-reg`. The server
   sets the price. Send the cost you showed as `shippingCost`: when it is different now, nothing is
   ordered and the answer is `409 SHIPPING_COST_CHANGED`.
2. `POST /checkout/draft` takes the same body and returns the totals without ordering anything.
3. Make one `attempt` key (`crypto.randomUUID()`) per checkout and send it again when you repeat the
   request. A repeated request returns the order that exists already.
4. Send the customer to `paymentUrl`. When it is empty, ask again with `POST /payments/intent` and `{orderId}`.
5. After the payment page, read `GET /payments/{orderId}/status` until it is no longer `PENDING`.

Show the reason and let the customer decide on `PRICE_CHANGED`, `PRODUCT_UNAVAILABLE`, `OUT_OF_STOCK`,
`VOUCHER_NOT_APPLICABLE` and `VOUCHER_USAGE_EXCEEDED`: [contracts/checkout.md](contracts/checkout.md).

## 6. Orders

`GET /orders` and `GET /orders/{id}` have the status in lower case and a `statusLabel` in Indonesian.
`GET /orders/{id}/shipment` has the tracking events.

Live status is a stream of server-sent events, not a WebSocket. It is off until the server has
`ORDER_EVENTS_ENABLED=true`: check `features.orderEvents` of `GET /storefront/config`, and load the order
again every minute when it is false. `EventSource` cannot send the token, so read the stream with `fetch`.
[contracts/realtime.md](contracts/realtime.md) has the events.

## 7. Errors

Every error is `{"error": {"code", "message", "details"}}`. Decide by `code`, never by `message`, and treat a code
you do not know like its HTTP status.

| Code | What to do |
|---|---|
| `UNAUTHORIZED` (401) | Refresh once, then show the sign-in |
| `CSRF_FAILED` (403) | Send `GET /categories`, read the cookie again and repeat the request |
| `TENANT_FORBIDDEN` (403) | The account is no member of this store |
| `FEATURE_DISABLED` (404) | Hide the feature |
| `RATE_LIMIT_EXCEEDED` (429) | Wait for the seconds in `Retry-After` |
| any 5xx | Offer a retry, and show `details.requestId` for support |

## 8. Features that can be off

`GET /storefront/config` returns the name, colours and contact of the store, and `features`: which optional
features are on. All of them are off by default. The [README](../README.md#features-that-are-off-by-default)
lists the switches.
