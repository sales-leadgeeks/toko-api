# Privacy & Account

> **Last Updated:** 2026-12-27

All endpoints need a signed-in user and concern only their own account.

## Preferences

`GET /api/v1/users/me/privacy` and `PUT /api/v1/users/me/privacy`:

```json
{ "data": { "marketingEmails": false, "orderUpdates": true, "securityAlerts": true,
  "profileVisibility": "private", "dataProcessing": true, "analyticsTracking": false,
  "cartReminders": false } }
```

These are the values until the customer saves a choice: marketing and tracking are off
because they need consent. `PUT` replaces every preference; an omitted flag is stored
as `false`. Every saved choice is kept with its time.

- `cartReminders`: a reminder of a cart the customer left, by notification, push and email. A `PUT`
  without this field leaves it as it is.
- `analyticsTracking`: the customer's searches count towards the popular searches.
  Without it they appear only in the customer's own recent searches. The products the
  customer looks at are stored and shape their recommendations ([catalog.md](catalog.md)
  2.10). Switching it, or `dataProcessing`, off deletes the stored views at once.
- `orderUpdates`: mail about the parcel (shipped, out for delivery, delivered). Mail
  about the order, its payment, a return and its refund is part of the sale and is
  always sent.
- Mail about the security of the account is always sent, whatever `securityAlerts` says.

`400 BAD_REQUEST` for a malformed body or an unknown `profileVisibility` (`public`,
`friends`, `private`).

## Data export

`GET /api/v1/users/me/data-export` answers `{"data": {...}}` with everything stored
about the person: `profile`, `orders` (items, payments, shipments, address), `returns`,
`addresses`, `reviews`, `supportTickets`, `loyalty` and the other sections listed in
`openapi.yaml` (`DataExport`). Passwords, tokens and two-factor secrets are not part of
it.

## Account deletion

`DELETE /api/v1/users/me` answers `204 No Content`. The account and the data about the
person are deleted. Orders, payments, transfer proofs, returns and refunds stay for the
books, without the user, address and notes. A last mail confirms the deletion.

| Error | When |
|---|---|
| `409 ACCOUNT_HAS_OPEN_ORDERS` | an order is unpaid or on its way, or a return is open; `details`: `{"orders": 1, "returns": 0}` |
| `409 LAST_OWNER` | a store would be left without an owner |

[docs/ops/DATA_PROTECTION.md](../ops/DATA_PROTECTION.md) lists what is stored, why and
for how long.
