# Data protection checklist

An engineering checklist for Indonesia's Personal Data Protection Law (UU No. 27
Tahun 2022, "UU PDP"). It says what the system does and what people still have to do.
It is not legal advice: have a lawyer confirm the periods and texts below.

## What is stored, why and for how long

| Data | Tables | Purpose | Kept until |
|---|---|---|---|
| Account: name, email, phone | `users` | sign-in, contact | the account is deleted |
| Addresses | `addresses` | delivery | the customer or the account deletion removes them |
| Orders, items, payments, invoices | `orders`, `order_items`, `payments`, `order_invoices` | the sale and the books | not deleted; user, address and notes are removed with the account |
| Messages of the payment provider | `payments`, `payment_events` | evidence of payment | not deleted; name, mail address and phone are removed with the account. They can still name a bank or a masked card number |
| Parcels | `shipments`, `shipment_events` | delivery | not deleted; tracking number and places, no name |
| Transfer proofs | `payment_proofs` | evidence of payment | not deleted; the user is removed with the account |
| Returns and refunds | `returns`, `refunds` | the sale and the books | not deleted; user and notes are removed with the account |
| Carts | `carts`, `cart_items` | shopping | the account is deleted |
| Reviews, questions, votes | `reviews`, `product_questions`, `review_votes`, `question_votes` | public content | the account is deleted |
| Support tickets | `support_tickets`, `support_messages` | answering the customer | the account is deleted |
| Loyalty | `loyalty_profiles`, `loyalty_transactions` | points | the account is deleted |
| Points of an order | `loyalty_order_points` | taking points back after a refund | not deleted; the user is removed with the account |
| Referrals | `referral_codes`, `referrals` | rewards and their limit | the account of the person who invited is deleted; the invited person is removed with their account |
| Favorites, notifications, alerts, push devices | `favorites`, `notifications`, `product_alert_subscriptions`, `push_subscriptions` | service | the account is deleted |
| Recent and saved searches | `search_history`, `saved_searches` | convenience | the customer clears them, 180 days (history), or the account is deleted |
| Popular searches | `search_query_visitors` | statistics | 30 days; the visitor is a keyed hash |
| Products a customer looked at, with consent | `user_product_views` | recommendations | 180 days after the last visit, consent is withdrawn, or the account is deleted; the latest 50 per store |
| Products a guest looked at | `guest_product_views` | recommendations | 30 days; the visitor is a keyed hash |
| Products bought or looked at together | `order_product_pairs`, `product_view_pairs` | recommendations | counted again every hour from orders and these views; numbers only, no person |
| Who saw which variant of an experiment | `experiment_exposures` | statistics, for customers only with `analyticsTracking` | after a year; the visitor is a keyed hash |
| Reminders and alert mail: kind and time | `marketing_messages` | the weekly limit of messages | the account is deleted; after a year |
| Newsletter: address, language, times of confirmation and unsubscribe | `newsletter_subscribers` | marketing; the times are evidence of consent | the account is deleted; an address nobody confirmed: a week after its link expired |
| Sessions, sign-in tokens | `sessions`, `session_used_tokens`, `password_resets`, `email_verifications` | security | expiry (sessions), 90 days (used tokens, as a hash) or a week after expiry |
| Carts of guests: what is in them | `cart_items` | the shopping cart | 90 days after the cart expired; the empty cart with its random id stays |
| Tasks that failed for good: can hold a mail address | `queue_dlq` | repeating them | `QUEUE_DLQ_RETENTION_DAYS` (90 days) |
| Two-factor secrets | `user_two_factor`, `user_recovery_codes` | security | switched off or the account is deleted; encrypted or hashed |
| Audit log: user, address, browser, action | `audit_logs` | security | `AUDIT_LOG_RETENTION_DAYS`; not removed with the account |
| Events of orders, parcels, returns and alerts | `domain_events` | mail and webhooks | not deleted; the mail address is removed with the account |
| Deliveries to webhook endpoints | `webhook_deliveries`, `webhook_dlq` | sending them again | not deleted (about 850 MB for a million) |
| Privacy choices | `user_privacy_preferences`, `privacy_preference_changes` | evidence of consent | the account is deleted |

The periods hold only while the worker's periodic jobs run (`WORKER_JOBS_ENABLED=true`, OP-02): the
jobs `housekeeping` and `search_alerts` delete the data. Backups keep deleted data until they are
replaced themselves.

A test (`TestExportCoversEveryTable`) fails when a new table refers to a user and is
in neither the data export nor its list of exceptions.

## Rights of the customer

| Right | How |
|---|---|
| See and receive a copy | `GET /users/me/data-export`, immediately |
| Correct | profile, addresses and preferences endpoints |
| Delete | `DELETE /users/me`, immediately, once orders and returns are finished |
| Give and withdraw consent | `PUT /users/me/privacy`; marketing and tracking are off until chosen; every choice is recorded. Newsletter: a confirmation link (`NEWSLETTER_DOUBLE_OPT_IN`) and an unsubscribe link in every mail |
| Object to being counted | `analyticsTracking`; searches of these customers are not counted, and the products they look at are not stored. Experiments count which variant a visitor saw under a keyed hash, whatever this choice is |

## Protection

| Measure | Where |
|---|---|
| Passwords with argon2id; tokens stored as hashes | `internal/auth` |
| Two-factor sign-in for staff | `STAFF_2FA_ENABLED`, OP-09 |
| Access by role and by store, tested on every route | `internal/rbac`, `internal/app/access_*_test.go` |
| Limits per address and account | `internal/ratelimit` |
| Audit log of staff actions | `internal/audit` |
| TLS to the outside, HSTS, no caching of private answers | `internal/security` |
| Private transfer proofs, readable by staff with `orders:read` | `internal/payment/proof.go` |
| Backups | [DISASTER_RECOVERY](DISASTER_RECOVERY.md); a restored backup can bring back deleted accounts, see below |

## What people have to do

- Publish a privacy notice that names the data, purposes and periods above.
- Name a contact person for data protection.
- Sign data processing agreements with the providers that receive personal data:
  payment provider, courier aggregator, mail provider, hosting.
- Choose `AUDIT_LOG_RETENTION_DAYS` and the period for orders and invoices (bookkeeping
  rules), and write both into the privacy notice. See OP-13 in
  [OPERATOR_TODO.md](../OPERATOR_TODO.md).
- After a restore from a backup, delete again the accounts that were deleted since that
  backup, with `./bin/worker forget-account <id>` ([step 6](DISASTER_RECOVERY.md#after-a-restore) has the query).
  The same command deletes the account of somebody who asks by mail or chat.
- Failure of protection (Pasal 46): notify the affected people and the agency in
  writing within 3 x 24 hours. Prepare the text and the list of contacts beforehand.
  The audit log, `sessions` and the provider dashboards help to find who is affected.
  To end every session of everybody: `DELETE FROM sessions;` and rotate `JWT_SECRET`.
  Unsubscribe links in newsletter mail sent before the rotation stop working, so remove
  addresses by hand when somebody asks.
- The law sets periods for other requests too. They were not checked against the
  official text here. The endpoints above answer immediately, so only requests that
  arrive by mail or chat need a process.
