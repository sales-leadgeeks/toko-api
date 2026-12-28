# Live Updates (Server-Sent Events)

> **Last Updated:** 2026-12-27

| Endpoint | Who | Feature |
|---|---|---|
| `GET /api/v1/orders/{orderId}/events` | the customer of the order | `orderEvents` (`ORDER_EVENTS_ENABLED`) |
| `GET /api/v1/support/tickets/{ticketId}/events` | the customer of the ticket | `supportChat` (`SUPPORT_CHAT_ENABLED`) |
| `GET /api/v1/admin/support/tickets/{ticketId}/events` | staff with `support:read` | `supportChat` |

`GET /api/v1/storefront/config` tells which features are on.

## How a stream works

The answer is `text/event-stream` and stays open. `EventSource` cannot send the `Authorization`
header, so read the stream with `fetch`.

- The first line is `retry: 5000`: wait that long before you connect again.
- A comment (`: keep-alive`) arrives every 20 seconds.
- The server ends a stream after 15 minutes (5 minutes for staff), and when it restarts. Connect
  again with a fresh access token.
- The API looks for changes every 2 seconds for orders and every second for tickets. An update
  can skip a state that lasted for less time.

| Status | Code | Meaning |
|---|---|---|
| 401 | `UNAUTHORIZED` | no valid access token |
| 404 | `NOT_FOUND` | unknown, or somebody else's |
| 404 | `FEATURE_DISABLED` | the feature is off: use the normal endpoints |
| 429 | `TOO_MANY_STREAMS` | more than 5 streams of one account or 25 of one address, or no room on the server. Use the normal endpoints and try again after `Retry-After` |

## Order status

```text
id: 1766822400000
event: order.snapshot
data: {"orderId":"0d1a...","paymentStatus":"PENDING","status":"PENDING_PAYMENT","updatedAt":"2026-12-27T08:00:00Z"}

id: 1766822460000
event: order.updated
data: {"orderId":"0d1a...","paymentStatus":"PAID","status":"PAID","updatedAt":"2026-12-27T08:01:00Z"}
```

`order.snapshot` is always first, so nothing is lost between two connections. `status` has the
values of `OrderStatus` in the spec, in capitals. `paymentStatus` is `null` before the first
payment. The stream ends after `DELIVERED`, `CANCELLED` or `EXPIRED`; do not connect again then.

## Support tickets

| Event | Data |
|---|---|
| `ticket.message` | a `SupportMessage`: `{id, ticketId, authorId, authorType, message, createdAt}` |
| `ticket.updated` | `{ticketId, status, updatedAt}` |
| `ticket.read` | `{ticketId, readerType, readAt}`, `readerType` is `customer` or `agent` |

A `ticket.message` has the id of the message as event id. Load the conversation first
(`GET .../messages`), then open the stream with the header `Last-Event-ID: <id of the last message
you have>`. The stream starts after that message. Do the same when you connect again. Without the
header, or with an id that is not part of the ticket, it starts with new messages only. Your own
messages arrive too, so ignore an id you already have.

`POST .../read` answers `204` and marks everything until now as read by the caller's side. Writing
a message does the same. `unreadCount` in the ticket lists counts the messages of the other side
since then.
