# Newsletter

> **Last Updated:** 2026-12-27

Public endpoints; `X-Tenant-ID` names the store. `NEWSLETTER_DOUBLE_OPT_IN` decides
whether new subscribers have to confirm their address.

## Subscribe

`POST /api/v1/newsletter/subscribe`

```json
{ "email": "budi@example.com", "locale": "id" }
```

`locale` (`id` or `en`, optional, default `id`) is the language of the mail.

```json
{ "data": { "message": "Please check your inbox to confirm your subscription.", "email": "budi@example.com", "status": "PENDING" } }
```

| Flag | `status` | Mail |
|---|---|---|
| off | `SUBSCRIBED` | a welcome mail, again for each request |
| on, address not subscribed | `PENDING` | a confirmation link; each request replaces the link of the one before |
| on, address already subscribed | `PENDING` | "you are already subscribed" |

With the flag on, the answer is the same for every address, so it does not tell who
subscribes.

## Confirm

`POST /api/v1/newsletter/confirm` with `{"token": "..."}` from the link
`{PUBLIC_BASE_URL}/newsletter/confirm?token=...` answers
`{"data": {"status": "SUBSCRIBED"}}` and sends the welcome mail.

A link works for 7 days and confirms once. Sending the same token again answers the
same while the address is subscribed, so a second press of the button is harmless.
After an unsubscribe the link is worthless.

## Unsubscribe

`POST /api/v1/newsletter/unsubscribe` with `{"token": "..."}` from the link
`{PUBLIC_BASE_URL}/newsletter/unsubscribe?token=...` answers
`{"data": {"status": "UNSUBSCRIBED"}}`, as often as it is called.

With `NEWSLETTER_DOUBLE_OPT_IN` on, every newsletter mail has this link; before, only the button of the mail program
(below) offers the way out. The token never expires and names the store
itself, so `X-Tenant-ID` does not matter here.

Mail programs show an unsubscribe button of their own when the mail has the headers
`List-Unsubscribe` and `List-Unsubscribe-Post` (RFC 8058). They post
`List-Unsubscribe=One-Click` as a form to
`{API_PUBLIC_BASE_URL}/api/v1/newsletter/unsubscribe?token=...`. This endpoint
therefore needs no CSRF token. Without `API_PUBLIC_BASE_URL` the header holds the
storefront page and there is no one-click button.

Confirming and unsubscribing work whether the flag is on or off.

## Errors

| Status | Code | When |
|---|---|---|
| 400 | `INVALID_BODY` | the body is not valid JSON |
| 400 | `VALIDATION_ERROR` | `details.field` is `email`, `locale` or `token` |
| 400 | `TOKEN_INVALID` | the token is unknown or, for `confirm`, older than 7 days, replaced or used before an unsubscribe |
| 429 | `RATE_LIMIT_EXCEEDED` | more than 30 requests in 5 minutes from one client, or 5 subscriptions of one address in an hour, or the shop sends no more mail to new addresses this hour (500) |

## Staff

`GET /api/v1/admin/newsletter/subscribers` (`customers:read`) lists all addresses,
newest first, with `status` `PENDING`, `SUBSCRIBED` or `UNSUBSCRIBED`. `limit` (default 20) and `offset`
(default 0) select a part of the list. `meta.total`
counts the subscribed ones, which are the only ones that may receive the newsletter.
Addresses nobody confirmed are deleted a week after their link expired.
