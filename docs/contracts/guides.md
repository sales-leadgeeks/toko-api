# Frontend Implementation Guides

> **Last Updated:** 2026-12-27

## Sign-in

1. `POST /auth/login` returns `accessToken`. Keep it in memory, not in `localStorage`. The browser keeps the
   refresh cookie; send requests to `/auth` with credentials.
2. Refresh the token shortly before `accessTokenExpiresAt`, and once after a `401 UNAUTHORIZED`. Sign the
   user out only when the refresh itself answers `401`, never on a `5xx`.
3. After a reload, get a new token with `POST /auth/refresh`.
4. `POST /auth/logout` ends the session. Then forget the access token.

## Cart

1. **Guest:** create an `anonId` (a UUID), keep it in `localStorage`, and call `POST /carts` with it. Keep the
   `cartId` of the answer.
2. **After the login:** call `POST /carts/merge` with that `cartId`. Use the `cartId` of the answer from now
   on and send the token with every cart request.
3. **After a reload:** `GET /carts?owner=me` with the token returns the id of the customer's active cart, `GET
   /carts?anonId=...` that of a guest. Do not create a guest cart for a customer who is signed in.
4. Show `priceChanges` of the cart to the shopper before the checkout.

## Errors

Decide by `error.code` ([list](README.md#common-error-codes)); `error.message` can be shown as a
fallback.

```typescript
const code = error.response?.data?.error?.code;
if (code === 'UNAUTHORIZED') { // not every 401: a wrong password is one, too
  await refreshToken(); // then send the request again, once
} else if (code === 'CSRF_FAILED') {
  await fetchCsrfCookie(); // GET /categories, then send the request again
} else if (code === 'OUT_OF_STOCK') {
  showError('Product is out of stock');
} else {
  showError(error.response?.data?.error?.message ?? 'Something went wrong');
}
```

## Optimistic updates

```typescript
updateCartItemQtyInState(itemId, newQty);
try {
  const cart = await api.patch(`/api/v1/carts/${cartId}/items/${itemId}`, { qty: newQty });
  setCart(cart.data.data); // the answer is the whole cart
} catch (error) {
  revertCartItemQty(itemId);
  showError(error);
}
```

## Pagination

```typescript
const fetchProducts = async (page = 1, limit = 20) => {
  const { data } = await api.get('/api/v1/products', { params: { page, limit, category: 'electronics' } });
  return {
    products: data.data,
    currentPage: data.pagination.page,
    totalPages: Math.ceil(data.pagination.totalItems / data.pagination.perPage),
  };
};
```
