package privacy

// exportSections are the parts of a data export. Each query takes the user as $1.
// TestExportCoversEveryTable fails when a table with a user is in neither this
// list nor its list of exceptions.
var exportSections = []struct {
	key    string
	single bool // one object instead of a list
	sql    string
	cut    string // tells whether sql leaves something out
}{
	{key: "profile", single: true, sql: `
		SELECT id, name, email::text, phone, locale, created_at AS "createdAt", email_verified_at AS "emailVerifiedAt",
		       EXISTS (SELECT 1 FROM user_two_factor f WHERE f.user_id = users.id AND f.enabled_at IS NOT NULL) AS "twoFactorEnabled"
		FROM users WHERE id = $1`},
	{key: "stores", sql: `
		SELECT t.slug::text AS store, m.role, m.status, m.created_at AS "memberSince"
		FROM tenant_memberships m JOIN tenants t ON t.id = m.tenant_id WHERE m.user_id = $1 ORDER BY m.created_at`},
	{key: "addresses", sql: `
		SELECT label, receiver_name AS "receiverName", phone, country, province, city, postal_code AS "postalCode",
		       address_line1 AS "addressLine1", address_line2 AS "addressLine2", is_default AS "isDefault", created_at AS "createdAt"
		FROM addresses WHERE user_id = $1 ORDER BY created_at`},
	{key: "orders", sql: `
		SELECT o.id, o.order_number AS "orderNumber", t.slug::text AS store, o.status, o.currency,
		       o.pricing_subtotal AS subtotal, o.pricing_discount AS discount, o.pricing_tax AS tax, o.pricing_shipping AS shipping,
		       o.pricing_total AS total, o.applied_voucher_code AS "voucherCode", o.shipping_address AS "shippingAddress",
		       o.shipping_option AS "shippingOption", o.notes, o.created_at AS "createdAt",
		       (SELECT COALESCE(jsonb_agg(jsonb_build_object('title', i.title, 'quantity', i.qty, 'unitPrice', i.unit_price, 'subtotal', i.subtotal) ORDER BY i.title), '[]')
		        FROM order_items i WHERE i.order_id = o.id) AS items,
		       (SELECT COALESCE(jsonb_agg(jsonb_build_object('provider', p.provider, 'channel', p.channel, 'status', p.status, 'amount', p.amount,
		               'refundedAmount', p.refunded_amount, 'createdAt', p.created_at) ORDER BY p.created_at), '[]')
		        FROM payments p WHERE p.order_id = o.id) AS payments,
		       (SELECT COALESCE(jsonb_agg(jsonb_build_object('filename', f.filename, 'uploadedAt', f.created_at) ORDER BY f.created_at), '[]')
		        FROM payment_proofs f WHERE f.order_id = o.id) AS "paymentProofs",
		       (SELECT COALESCE(jsonb_agg(jsonb_build_object('courier', s.courier, 'trackingNumber', s.tracking_number, 'status', s.status) ORDER BY s.id), '[]')
		        FROM shipments s WHERE s.order_id = o.id) AS shipments
		FROM orders o JOIN tenants t ON t.id = o.tenant_id WHERE o.user_id = $1 ORDER BY o.created_at DESC`},
	{key: "returns", sql: `
		SELECT r.id, r.order_id AS "orderId", r.status, r.reason, r.notes, r.created_at AS "createdAt",
		       (SELECT COALESCE(jsonb_agg(jsonb_build_object('amount', f.amount, 'status', f.status, 'createdAt', f.created_at) ORDER BY f.created_at), '[]')
		        FROM refunds f WHERE f.return_id = r.id) AS refunds
		FROM returns r WHERE r.user_id = $1 ORDER BY r.created_at DESC`},
	{key: "voucherUses", sql: `
		SELECT v.code, u.order_id AS "orderId", u.amount, u.status, u.used_at AS "usedAt"
		FROM voucher_usages u JOIN vouchers v ON v.id = u.voucher_id WHERE u.user_id = $1 ORDER BY u.used_at`},
	{key: "carts", sql: `
		SELECT c.created_at AS "createdAt", c.updated_at AS "updatedAt", c.applied_voucher_code AS "voucherCode",
		       (SELECT COALESCE(jsonb_agg(jsonb_build_object('title', i.title, 'quantity', i.qty) ORDER BY i.title), '[]')
		        FROM cart_items i WHERE i.cart_id = c.id) AS items
		FROM carts c WHERE c.user_id = $1 ORDER BY c.created_at`},
	{key: "favorites", sql: `
		SELECT p.title, p.slug, f.created_at AS "addedAt" FROM favorites f JOIN products p ON p.id = f.product_id
		WHERE f.user_id = $1 ORDER BY f.created_at`},
	{key: "reviews", sql: `
		SELECT p.title AS product, r.rating, r.comment, r.created_at AS "createdAt" FROM reviews r JOIN products p ON p.id = r.product_id
		WHERE r.user_id = $1 ORDER BY r.created_at`},
	{key: "questions", sql: `
		SELECT p.title AS product, q.question, q.answer, q.created_at AS "createdAt" FROM product_questions q JOIN products p ON p.id = q.product_id
		WHERE q.user_id = $1 ORDER BY q.created_at`},
	{key: "answers", sql: `
		SELECT p.title AS product, q.question, q.answer, q.answered_at AS "answeredAt" FROM product_questions q JOIN products p ON p.id = q.product_id
		WHERE q.answered_by = $1 ORDER BY q.answered_at`},
	{key: "helpfulVotes", sql: `
		SELECT 'review' AS kind, review_id AS id, created_at AS "createdAt" FROM review_votes WHERE user_id = $1
		UNION ALL
		SELECT 'question', question_id, created_at FROM question_votes WHERE user_id = $1`},
	{key: "supportTickets", sql: `
		WITH sized AS ( -- the sizes alone: with their JSON the messages stay below maxExportSize
		  SELECT m.id, sum(octet_length(m.body)) OVER (ORDER BY m.created_at, m.id) - octet_length(m.body) AS before
		  FROM support_messages m JOIN support_tickets s ON s.id = m.ticket_id WHERE s.user_id = $1
		), kept AS (
		  SELECT m.ticket_id, jsonb_agg(jsonb_build_object('from', CASE WHEN m.author_id = $1 THEN 'customer' ELSE 'agent' END,
		         'message', m.body, 'createdAt', m.created_at) ORDER BY m.created_at, m.id) AS messages
		  FROM sized JOIN support_messages m ON m.id = sized.id WHERE sized.before <= 3000000 GROUP BY m.ticket_id
		)
		SELECT s.subject, s.status, s.created_at AS "createdAt", COALESCE(kept.messages, '[]') AS messages
		FROM support_tickets s LEFT JOIN kept ON kept.ticket_id = s.id WHERE s.user_id = $1 ORDER BY s.created_at`,
		cut: `SELECT COALESCE(sum(octet_length(m.body)), 0) > 3000000 FROM support_messages m JOIN support_tickets s ON s.id = m.ticket_id WHERE s.user_id = $1`},
	{key: "supportAnswers", sql: `
		SELECT m.body AS message, m.created_at AS "createdAt" FROM support_messages m JOIN support_tickets s ON s.id = m.ticket_id
		WHERE m.author_id = $1 AND s.user_id <> $1 ORDER BY m.created_at`},
	{key: "loyalty", single: true, sql: `
		SELECT l.points, l.tier, l.lifetime_points AS "lifetimePoints", l.joined_at AS "joinedAt",
		       (SELECT COALESCE(jsonb_agg(jsonb_build_object('type', x.type, 'points', x.points, 'balance', x.balance,
		               'description', x.description, 'createdAt', x.created_at) ORDER BY x.created_at), '[]')
		        FROM loyalty_transactions x WHERE x.user_id = l.user_id) AS transactions
		FROM loyalty_profiles l WHERE l.user_id = $1`},
	{key: "orderPoints", sql: `
		SELECT o.order_number AS "orderNumber", x.earned, x.reversed, x.created_at AS "createdAt" FROM loyalty_order_points x JOIN orders o ON o.id = x.order_id
		WHERE x.user_id = $1 ORDER BY x.created_at`},
	{key: "referralCodes", sql: `
		SELECT code, created_at AS "createdAt" FROM referral_codes WHERE user_id = $1 ORDER BY created_at`},
	{key: "referrals", sql: `
		SELECT CASE WHEN referrer_id = $1 THEN 'invited' ELSE 'was invited' END AS role, status, created_at AS "createdAt", settled_at AS "settledAt"
		FROM referrals WHERE referrer_id = $1 OR referee_id = $1 ORDER BY created_at`},
	{key: "reminders", sql: `
		SELECT kind, sent_at AS "sentAt" FROM marketing_messages WHERE user_id = $1 ORDER BY sent_at`},
	{key: "notifications", sql: `
		SELECT type, title, body, created_at AS "createdAt", read_at AS "readAt" FROM notifications WHERE user_id = $1 ORDER BY created_at`},
	{key: "productAlerts", sql: `
		SELECT p.title AS product, a.alert_type AS type, a.created_at AS "createdAt" FROM product_alert_subscriptions a JOIN products p ON p.id = a.product_id
		WHERE a.user_id = $1 ORDER BY a.created_at`},
	{key: "savedSearches", sql: `
		SELECT name, filters, alert_enabled AS "alertEnabled", created_at AS "createdAt" FROM saved_searches WHERE user_id = $1 ORDER BY created_at`},
	{key: "searchHistory", sql: `
		SELECT query, searched_at AS "searchedAt" FROM search_history WHERE user_id = $1 ORDER BY searched_at`},
	{key: "viewedProducts", sql: `
		SELECT p.title AS product, v.view_count AS views, v.last_viewed_at AS "lastViewedAt" FROM user_product_views v JOIN products p ON p.id = v.product_id
		WHERE v.user_id = $1 ORDER BY v.last_viewed_at`},
	{key: "newsletter", sql: `
		SELECT t.slug::text AS store, n.status, n.locale, n.created_at AS "createdAt", n.confirmed_at AS "confirmedAt",
		       n.unsubscribed_at AS "unsubscribedAt" FROM newsletter_subscribers n JOIN tenants t ON t.id = n.tenant_id
		WHERE n.email = (SELECT email FROM users WHERE id = $1 AND email_verified_at IS NOT NULL) ORDER BY n.created_at`},
	{key: "privacyPreferences", single: true, sql: `
		SELECT marketing_emails AS "marketingEmails", order_updates AS "orderUpdates", security_alerts AS "securityAlerts",
		       profile_visibility AS "profileVisibility", data_processing AS "dataProcessing", analytics_tracking AS "analyticsTracking",
		       cart_reminders AS "cartReminders", updated_at AS "updatedAt"
		FROM user_privacy_preferences WHERE user_id = $1`},
	{key: "privacyChoices", sql: `
		SELECT preferences, changed_at AS "changedAt" FROM privacy_preference_changes WHERE user_id = $1 ORDER BY changed_at`},
	{key: "pushPreferences", single: true, sql: `
		SELECT enabled, order_updates AS "orderUpdates", promo_updates AS "promoUpdates", stock_updates AS "stockUpdates"
		FROM push_preferences WHERE user_id = $1`},
	{key: "pushDevices", sql: `
		SELECT split_part(endpoint, '/', 3) AS service, created_at AS "createdAt" FROM push_subscriptions WHERE user_id = $1 ORDER BY created_at`},
	{key: "sessions", sql: `
		SELECT user_agent AS device, ip AS "ipAddress", created_at AS "createdAt", last_used_at AS "lastUsedAt"
		FROM sessions WHERE user_id = $1 ORDER BY created_at`},
	{key: "activityLog", sql: `
		SELECT method, path, ip::text AS "ipAddress", user_agent AS device, created_at AS "createdAt"
		FROM audit_logs WHERE actor_user_id = $1 ORDER BY created_at DESC LIMIT 1000`},
}
