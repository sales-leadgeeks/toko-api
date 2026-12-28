package app

import (
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/testutil/mediafixture"
)

// everyStaffRole holds a permission of each staff role, and none of customers.
var everyStaffRole = []rbac.Permission{rbac.PermOrdersRead, rbac.PermCatalogRead, rbac.PermAnalyticsRead, rbac.PermSupportRead}

// accessRoutes is the table of the access matrix. A route may have several
// entries, one for each way to name a resource.
func accessRoutes() []route {
	id := func(names ...string) []string { return names }
	routes := []route{
		{op: "GET /health/live", want: 200},
		{op: "GET /health/ready", want: 200},
		{op: "GET /metrics", want: 200},

		// Accounts and sessions.
		{op: "POST /api/v1/auth/register", body: obj{"name": "New", "email": "$newEmail", "password": "Contract-pass-1"}, want: 201},
		{op: "POST /api/v1/auth/login", access: signed, body: obj{"email": "nobody@example.test", "password": "wrong"}},
		{op: "POST /api/v1/auth/refresh", access: signed},
		{op: "POST /api/v1/auth/logout", want: 204},
		{op: "POST /api/v1/auth/password/forgot", body: obj{"email": "nobody@example.test"}, want: 204},
		{op: "POST /api/v1/auth/password/reset", body: obj{"token": "unknown", "newPassword": "Contract-pass-1"}, want: 400},
		{op: "POST /api/v1/auth/email/verify", body: obj{"token": "unknown"}, want: 400},
		{op: "POST /api/v1/auth/email/resend", body: obj{"email": "nobody@example.test"}, want: 200},
		{op: "POST /api/v1/auth/2fa/verify", access: signed, body: obj{"challengeToken": "x.y.z", "code": "000000"}},
		{op: "GET /api/v1/auth/2fa", access: member, want: 200, account: true},
		{op: "POST /api/v1/auth/2fa/enable", access: member, body: obj{"code": "000000"}, want: 409, account: true},
		{op: "POST /api/v1/auth/2fa/recovery-codes", access: member, body: obj{"code": "000000"}, want: 409, account: true},
		{op: "POST /api/v1/auth/2fa/disable", access: member, body: obj{"password": "Contract-pass-1", "code": "000000"}, want: 409, account: true},
		{op: "POST /api/v1/auth/2fa/setup", access: member, body: obj{"password": "Contract-pass-1"}, want: 200, account: true, anyOf: everyStaffRole},
		{op: "POST /api/v1/auth/logout/all", access: member, want: 204, account: true},
		{op: "GET /api/v1/auth/sessions", access: member, want: 200, account: true},
		{op: "GET /api/v1/auth/me", access: member, want: 200, account: true},
		{op: "PATCH /api/v1/users/me", access: member, body: obj{"name": "Renamed"}, want: 200, account: true},
		{op: "DELETE /api/v1/users/me", access: member, want: 204, account: true, fresh: true},
		{op: "GET /api/v1/users/me/privacy", access: member, want: 200, account: true},
		{op: "PUT /api/v1/users/me/privacy", access: member, body: obj{"profileVisibility": "private"}, want: 200, account: true},
		{op: "GET /api/v1/users/me/data-export", access: member, want: 200, account: true},
		{op: "GET /api/v1/users/me/addresses", access: member, want: 200, account: true},
		{op: "POST /api/v1/users/me/addresses", access: member, body: addressBody(), want: 201, account: true},
		{op: "PATCH /api/v1/users/me/addresses/{addressID}", access: member, path: id("$address"), body: obj{"label": "Office"}, want: 200, owned: true, account: true},
		{op: "DELETE /api/v1/users/me/addresses/{addressID}", access: member, path: id("$address"), want: 204, owned: true, account: true},

		// Public catalog.
		{op: "GET /api/v1/categories", want: 200},
		{op: "GET /api/v1/brands", want: 200},
		{op: "GET /api/v1/products", want: 200},
		{op: "GET /api/v1/products/{slug}", path: id("$slug"), want: 200},
		{op: "GET /api/v1/products/{slug}/related", path: id("$slug"), want: 200},
		{op: "GET /api/v1/vouchers", want: 200},
		{op: "GET /api/v1/flash-sales", want: 200},
		{op: "GET /api/v1/storefront/config", want: 200},
		{op: "POST /api/v1/newsletter/subscribe", body: obj{"email": "$newEmail"}, want: 200},
		{op: "POST /api/v1/newsletter/confirm", body: obj{"token": "unknown"}, want: 400},
		{op: "POST /api/v1/newsletter/unsubscribe", body: obj{"token": "unknown"}, want: 400},
		{op: "GET /api/v1/recommendations/personalized", want: 200},
		{op: "GET /api/v1/recommendations/trending", want: 200},
		{op: "GET /api/v1/products/{id}/frequently-bought-together", path: id("$product"), want: 200, foreign: 200},
		{op: "GET /api/v1/products/{id}/also-viewed", path: id("$product"), want: 200, foreign: 200},
		{op: "POST /api/v1/events/product-view", body: obj{"productId": "$product", "anonId": "$new"}, want: 204, foreign: 204},
		{op: "GET /api/v1/features", query: "anonId=$new", want: 200},
		{op: "POST /api/v1/experiments/{key}/exposure", path: id("$experiment"), body: obj{"variant": "a"}, want: 204},

		// Search.
		{op: "GET /api/v1/search/suggestions", query: "q=item", want: 200},
		{op: "GET /api/v1/search/trending", want: 200},
		{op: "POST /api/v1/search/events", body: obj{"query": "item"}, want: 204},
		{op: "GET /api/v1/search/recent", access: member, want: 200},
		{op: "DELETE /api/v1/search/recent", access: member, want: 204},
		{op: "GET /api/v1/search/saved", access: member, want: 200},
		{op: "POST /api/v1/search/saved", access: member, body: obj{"name": "Shirts", "filters": obj{"query": "shirt"}}, want: 201},
		{op: "PATCH /api/v1/search/saved/{id}/alert", access: member, path: id("$savedSearch"), body: obj{"alertEnabled": true}, want: 200, owned: true},
		{op: "DELETE /api/v1/search/saved/{id}", access: member, path: id("$savedSearch"), want: 204, owned: true},

		// Reviews and questions.
		{op: "GET /api/v1/products/{id}/reviews", path: id("$product"), want: 200},
		{op: "GET /api/v1/products/{id}/reviews/stats", path: id("$product"), want: 200},
		{op: "POST /api/v1/products/{id}/reviews", access: member, path: id("$product"), body: obj{"rating": 5}, want: 201},
		{op: "DELETE /api/v1/products/{id}/reviews", access: member, path: id("$reviewed"), want: 204},
		{op: "POST /api/v1/reviews/{id}/vote", access: member, path: id("$review"), body: obj{"dir": "up"}, want: 200},
		{op: "GET /api/v1/products/{id}/questions", path: id("$product"), want: 200},
		{op: "POST /api/v1/products/{id}/questions", access: member, path: id("$product"), body: obj{"question": "Is it soft enough?"}, want: 201},
		{
			op: "POST /api/v1/products/{id}/questions/{questionId}/answer", access: member, path: id("$product", "$question"),
			body: obj{"answer": "Yes, very soft."}, want: 200, foreign: 404,
			anyOf: []rbac.Permission{rbac.PermSupportWrite, rbac.PermCatalogWrite},
		},
		{op: "POST /api/v1/products/{id}/questions/{questionId}/vote", access: member, path: id("$product", "$question"), body: obj{"direction": "up"}, want: 200},

		// What a customer keeps in a store.
		{op: "GET /api/v1/favorites", access: member, want: 200},
		{op: "POST /api/v1/favorites", access: member, body: obj{"productId": "$product"}, want: 200},
		{op: "GET /api/v1/favorites/{id}", access: member, path: id("$reviewed"), want: 200, foreign: 200},
		{op: "GET /api/v1/alerts", access: member, want: 200},
		{op: "GET /api/v1/alerts", access: member, query: "productId=$reviewed", want: 200, foreign: 200},
		{op: "POST /api/v1/alerts", access: member, body: obj{"productId": "$product", "type": "PRICE_DROP"}, want: 201},
		{op: "DELETE /api/v1/alerts/{id}", access: member, path: id("$alert"), want: 204, owned: true},
		{op: "GET /api/v1/notifications", access: member, want: 200},
		{op: "GET /api/v1/notifications/unread-count", access: member, want: 200},
		{op: "POST /api/v1/notifications/read-all", access: member, want: 204},
		{op: "POST /api/v1/notifications/{id}/read", access: member, path: id("$notification"), want: 200, foreign: 200, owned: true},
		// The program of store A runs, and store B may not have one.
		{op: "GET /api/v1/loyalty/program", want: 200},
		{op: "GET /api/v1/loyalty/referral", access: member, want: 200, foreign: 404},
		{op: "GET /api/v1/loyalty/profile", access: member, want: 200, foreign: 404, account: true},
		{op: "GET /api/v1/loyalty/transactions", access: member, want: 200, account: true},
		{op: "POST /api/v1/loyalty/redeem", access: member, body: obj{"reward_id": "unknown"}, want: 400, account: true},
		{op: "GET /api/v1/push/vapid-key", access: member, want: 200, account: true},
		{op: "GET /api/v1/push/preferences", access: member, want: 200, account: true},
		{op: "PATCH /api/v1/push/preferences", access: member, body: obj{"enabled": true}, want: 200, account: true},
		{op: "POST /api/v1/push/send-test", access: member, want: 404, account: true},
		{op: "DELETE /api/v1/push/subscription", access: member, want: 200, account: true},
		{
			op: "POST /api/v1/push/subscription", access: member, want: 200, account: true,
			body: obj{"endpoint": "https://fcm.googleapis.com/fcm/send/access", "keys": obj{"p256dh": "BNcRdreALRFXTkOOUHK1EtK2wtaz5Ry4YfYCA_0QTpQtUbVlUls0VJXg7A8u-Ts1XbjhazAkj7I99e8QcYP7DkM", "auth": "tBHItJI5svbpez7KI4CCXg"}},
		},

		// Carts. TestCartOwnership covers requests without a token.
		{op: "GET /api/v1/carts", want: 200},
		{op: "POST /api/v1/carts", body: obj{"anonId": "$new"}, want: 201},
		{op: "GET /api/v1/carts/{id}", path: id("$cart"), want: 200, owned: true},
		{op: "POST /api/v1/carts/{id}/items", path: id("$cart"), body: obj{"productId": "$product", "variantId": "$variant", "qty": 1}, want: 200, owned: true},
		{op: "PATCH /api/v1/carts/{id}/items/{itemId}", path: id("$cart", "$item"), body: obj{"qty": 2}, want: 200, owned: true},
		{op: "DELETE /api/v1/carts/{id}/items/{itemId}", path: id("$cart", "$item"), want: 200, owned: true},
		{op: "POST /api/v1/carts/{id}/bundles", path: id("$cart"), body: obj{"bundleId": "$bundle", "qty": 1}, want: 200, owned: true},
		{op: "POST /api/v1/carts/{id}/apply-voucher", path: id("$cart"), body: obj{"code": "$voucher"}, want: 200, owned: true},
		{op: "DELETE /api/v1/carts/{id}/voucher", path: id("$cart"), want: 200, owned: true},
		{op: "POST /api/v1/carts/{id}/quote/shipping", path: id("$cart"), body: obj{"destination": "Jakarta", "courier": "jne"}, want: 200, owned: true},
		{op: "POST /api/v1/carts/{id}/quote/tax", path: id("$cart"), want: 200, owned: true},
		{op: "POST /api/v1/carts/merge", access: member, body: obj{"cartId": "$cart"}, want: 200, owned: true},
		{op: "GET /api/v1/carts/{id}", path: id("$guestCart"), want: 200},
		{op: "POST /api/v1/carts/{id}/apply-voucher", path: id("$guestCart"), body: obj{"code": "$voucher"}, want: 200},
		{op: "POST /api/v1/carts/{id}/quote/tax", path: id("$guestCart"), want: 200},
		{op: "POST /api/v1/carts/merge", access: member, body: obj{"cartId": "$guestCart"}, want: 200},

		// Checkout, orders and payments.
		{op: "POST /api/v1/checkout", access: member, body: checkoutBody("$cart", "$myAddress"), want: 201, foreign: 400, owned: true},
		{op: "POST /api/v1/checkout", access: member, body: checkoutBody("$guestCart", "$address"), want: 201, foreign: 400, owned: true, account: true},
		{op: "POST /api/v1/checkout", access: member, body: checkoutBody("$guestCart", "$myAddress"), want: 201, foreign: 400},
		{op: "POST /api/v1/checkout/draft", access: member, body: checkoutBody("$cart", "$myAddress"), want: 201, foreign: 400, owned: true},
		{op: "POST /api/v1/checkout/draft", access: member, body: checkoutBody("$guestCart", "$address"), want: 201, foreign: 400, owned: true, account: true},
		{op: "GET /api/v1/orders", access: member, want: 200},
		{op: "GET /api/v1/orders/{orderId}", access: member, path: id("$order"), want: 200, owned: true},
		{op: "GET /api/v1/orders/{orderId}/shipment", access: member, path: id("$order"), want: 200, owned: true},
		{op: "GET /api/v1/orders/{orderId}/invoice", access: member, path: id("$order"), want: 200, owned: true},
		{op: "POST /api/v1/orders/{orderId}/cancel", access: member, path: id("$pending"), want: 200, owned: true},
		{op: "POST /api/v1/orders/{orderId}/returns", access: member, path: id("$paid"), body: obj{"reason": "Damaged"}, want: 201, owned: true},
		{op: "GET /api/v1/returns", access: member, want: 200},
		{op: "GET /api/v1/returns/{returnId}", access: member, path: id("$return"), want: 200, owned: true},
		{op: "POST /api/v1/payments/intent", access: member, body: obj{"orderId": "$pending", "channel": "snap"}, want: 200, owned: true},
		{op: "GET /api/v1/payments/{orderId}/status", access: member, path: id("$pending"), want: 200, owned: true},
		{op: "GET /api/v1/payments/{orderId}/instructions", access: member, path: id("$pending"), want: 200, owned: true},
		{
			op: "POST /api/v1/payments/{orderId}/proof", access: member, path: id("$pending"), want: 201, owned: true,
			file: func(world) ([]byte, string) {
				return multipartBody("proof", "proof.png", "image/png", mediafixture.PNG(4, 4))
			},
		},

		// Support, and the store itself.
		{op: "GET /api/v1/support/tickets", access: member, want: 200},
		{op: "POST /api/v1/support/tickets", access: member, body: obj{"subject": "Help", "message": "Hello"}, want: 201},
		{op: "POST /api/v1/support/tickets", access: member, body: obj{"subject": "Help", "message": "Hello", "orderId": "$order"}, want: 201, owned: true},
		{op: "GET /api/v1/support/tickets/{ticketId}/messages", access: member, path: id("$ticket"), want: 200, owned: true},
		{op: "POST /api/v1/support/tickets/{ticketId}/messages", access: member, path: id("$ticket"), body: obj{"message": "Hello?"}, want: 201, owned: true},
		{op: "GET /api/v1/support/tickets/{ticketId}/events", access: member, path: id("$ticket"), want: 200, owned: true},
		{op: "POST /api/v1/support/tickets/{ticketId}/read", access: member, path: id("$ticket"), want: 204, owned: true},
		{op: "GET /api/v1/orders/{orderId}/events", access: member, path: id("$order"), want: 200, owned: true},
		{op: "GET /api/v1/tenant", access: member, want: 200},
		{op: "POST /api/v1/onboarding", access: member, body: obj{"name": "New store", "slug": "$new"}, want: 201},

		// Callbacks prove themselves with a secret or a signature.
		{op: "POST /api/v1/webhooks/shipping/{courier}", access: signed, path: id("jne"), body: obj{"orderId": unknownID, "externalStatus": "delivered"}},
		{op: "POST /api/v1/webhooks/payment/{provider}", access: signed, path: id("midtrans"), body: obj{"order_id": unknownID, "signature_key": "x"}},
	}
	return append(routes, staffRoutes()...)
}

// staffRoutes are the /admin and /analytics routes; the permission of each is in
// expectedAdminRoutes.
func staffRoutes() []route {
	id := func(names ...string) []string { return names }
	voucher := obj{"code": "$new", "kind": "fixed_amount", "value": 5000}
	sale := obj{"name": "Sale", "slug": "$new", "status": "DRAFT", "startsAt": "2030-01-01T00:00:00Z", "endsAt": "2030-01-02T00:00:00Z", "items": list{obj{"productId": "$product", "salePrice": 5000}}}
	hook := obj{"name": "ERP", "url": "https://erp.example.test/hook", "secret": "s3cret"}
	everyStore := "platform operations cover all stores"
	routes := []route{
		// Promotions.
		{op: "GET /api/v1/admin/vouchers", want: 200},
		{op: "GET /api/v1/admin/vouchers/stats", want: 200},
		{op: "POST /api/v1/admin/vouchers", body: voucher, want: 201},
		{op: "PUT /api/v1/admin/vouchers/{code}", path: id("$voucher"), body: voucher, want: 200},
		{op: "DELETE /api/v1/admin/vouchers/{code}", path: id("$voucher"), want: 204},
		{op: "POST /api/v1/admin/vouchers/preview", body: obj{"code": "$voucher", "cartTotal": 100000, "items": list{obj{"productId": "$product", "subtotal": 100000}}}, want: 200},
		{op: "GET /api/v1/admin/flash-sales", want: 200},
		{op: "POST /api/v1/admin/flash-sales", body: sale, want: 201, foreign: 400},
		{op: "GET /api/v1/admin/flash-sales/{id}", path: id("$campaign"), want: 200},
		{op: "PATCH /api/v1/admin/flash-sales/{id}", path: id("$campaign"), body: obj{"name": "Renamed"}, want: 200},
		{op: "GET /api/v1/admin/bundles", want: 200},
		{op: "POST /api/v1/admin/bundles", body: obj{"name": "Set", "price": 15000, "items": list{obj{"variantId": "$variant", "qty": 1}, obj{"variantId": "$variant2", "qty": 1}}}, want: 201, foreign: 400},
		{op: "GET /api/v1/admin/bundles/{id}", path: id("$bundle"), want: 200},
		{op: "PATCH /api/v1/admin/bundles/{id}", path: id("$bundle"), body: obj{"name": "Renamed"}, want: 200},
		{op: "DELETE /api/v1/admin/bundles/{id}", path: id("$bundle"), want: 204},
		{op: "GET /api/v1/admin/products/{id}/price-tiers", path: id("$product"), want: 200},
		{op: "PUT /api/v1/admin/products/{id}/price-tiers", path: id("$product"), body: obj{"tiers": list{obj{"minQty": 3, "unitPrice": 9000}}}, want: 200},

		// Orders and payments.
		{op: "GET /api/v1/admin/orders", want: 200},
		{op: "GET /api/v1/admin/orders/stats", want: 200},
		{op: "GET /api/v1/admin/orders/export", want: 200},
		{op: "GET /api/v1/admin/orders/{id}", path: id("$order"), want: 200},
		{op: "GET /api/v1/admin/orders/{id}/invoice", path: id("$order"), want: 200},
		{op: "POST /api/v1/admin/orders/{id}/shipment", path: id("$paid"), body: obj{"courier": "jne", "trackingNumber": "JNE1"}, want: 201},
		{op: "PATCH /api/v1/admin/orders/{id}/status", path: id("$paid"), body: obj{"status": "PACKED"}, want: 204},
		{op: "POST /api/v1/admin/orders/bulk/status", body: obj{"orderIds": list{"$paid"}, "status": "PACKED"}, want: 200, foreign: 200},
		{op: "PATCH /api/v1/admin/orders/{id}/status", path: id("$paid"), body: obj{"status": "CANCELLED"}, want: 204},
		{op: "PATCH /api/v1/admin/orders/{id}/status", path: id("$pending"), body: obj{"status": "CANCELLED"}, want: 204},
		{op: "POST /api/v1/admin/orders/{id}/confirm-payment", path: id("$pending"), body: obj{"note": "Received"}, want: 200},
		{op: "GET /api/v1/admin/orders/{id}/payment-proofs", path: id("$pending"), want: 200},
		{op: "GET /api/v1/admin/orders/{id}/payment-proofs/{proofId}", path: id("$pending", "$proof"), want: 200},
		{op: "GET /api/v1/admin/payments/refund-needed", want: 200},
		{op: "POST /api/v1/admin/payments/{id}/mark-refunded", path: id("$captured"), want: 200, foreign: 409},

		// Customers, stock, returns and support.
		{op: "GET /api/v1/admin/customers", want: 200},
		{op: "GET /api/v1/admin/customers/export", want: 200},
		{op: "GET /api/v1/admin/newsletter/subscribers", want: 200},
		{op: "GET /api/v1/admin/reviews", want: 200},
		{op: "DELETE /api/v1/admin/reviews/{id}", path: id("$review"), want: 204},
		{op: "DELETE /api/v1/admin/questions/{id}", path: id("$question"), want: 204},
		{op: "GET /api/v1/admin/inventory", want: 200},
		{op: "GET /api/v1/admin/inventory/export", want: 200},
		{op: "PATCH /api/v1/admin/inventory/{variantId}", path: id("$variant"), body: obj{"stock": 7}, want: 200},
		{op: "GET /api/v1/admin/returns", want: 200},
		{op: "PATCH /api/v1/admin/returns/{returnId}", path: id("$return"), body: obj{"status": "APPROVED"}, want: 200},
		{op: "POST /api/v1/admin/returns/{returnId}/refund", path: id("$approvedReturn"), body: obj{"reason": "Damaged"}, want: 200},
		{op: "GET /api/v1/admin/support/tickets", want: 200},
		{op: "GET /api/v1/admin/support/tickets/{ticketId}/messages", path: id("$ticket"), want: 200},
		{op: "POST /api/v1/admin/support/tickets/{ticketId}/messages", path: id("$ticket"), body: obj{"message": "Hello"}, want: 201},
		{op: "PATCH /api/v1/admin/support/tickets/{ticketId}", path: id("$ticket"), body: obj{"status": "CLOSED"}, want: 200},
		{op: "GET /api/v1/admin/support/tickets/{ticketId}/events", path: id("$ticket"), want: 200},
		{op: "POST /api/v1/admin/support/tickets/{ticketId}/read", path: id("$ticket"), want: 204},

		// Settings and staff.
		{op: "GET /api/v1/admin/settings", want: 200},
		{op: "GET /api/v1/admin/features", want: 200},
		{op: "PUT /api/v1/admin/features/{key}", path: id("new-card"), body: obj{"enabled": true, "rolloutBps": 10000}, want: 200},
		{op: "GET /api/v1/admin/experiments", want: 200},
		{op: "PUT /api/v1/admin/experiments/{key}", path: id("cta"), body: obj{"status": "draft", "variants": list{obj{"key": "a", "weight": 1}, obj{"key": "b", "weight": 1}}}, want: 200},
		{op: "PATCH /api/v1/admin/settings", body: obj{"theme": "dark"}, want: 200},
		{op: "POST /api/v1/admin/onboarding", body: obj{"step": "done"}, want: 200},
		{op: "GET /api/v1/admin/loyalty/program", want: 200, foreign: 404},
		{
			op: "PUT /api/v1/admin/loyalty/program", want: 200, foreign: 404,
			body: obj{"enabled": false, "earning": obj{"pointsPerAmount": 1, "amount": 1000}, "tiers": list{obj{"name": "bronze", "minLifetimePoints": 0, "multiplierBps": 10000}}},
		},
		{op: "GET /api/v1/admin/roles", want: 200},
		{op: "GET /api/v1/admin/staff", want: 200},
		{op: "POST /api/v1/admin/staff", body: obj{"email": "$memberEmail", "role": "support"}, want: 201},
		{op: "PATCH /api/v1/admin/staff/{userId}", path: id("$colleague"), body: obj{"role": "analyst"}, want: 200},
		{op: "DELETE /api/v1/admin/staff/{userId}", path: id("$colleague"), want: 204},

		// Catalog.
		{op: "GET /api/v1/admin/products", want: 200},
		{op: "GET /api/v1/admin/products/export", want: 200},
		{op: "POST /api/v1/admin/products", body: obj{"title": "New", "slug": "$new", "price": 1000, "categoryId": "$category"}, want: 201, foreign: 400},
		{op: "POST /api/v1/admin/products", body: obj{"title": "New", "slug": "$new", "price": 1000, "brandId": "$brand"}, want: 201, foreign: 400},
		{op: "GET /api/v1/admin/products/{id}", path: id("$product"), want: 200},
		{op: "GET /api/v1/admin/products/{id}", path: id("$slug"), want: 200},
		{op: "PATCH /api/v1/admin/products/{id}", path: id("$product"), body: obj{"title": "Renamed"}, want: 204},
		{op: "PATCH /api/v1/admin/products/{id}", path: id("$product"), body: obj{"variants": list{obj{"id": "$variant", "stock": 3}}}, want: 204},
		{op: "DELETE /api/v1/admin/products/{id}", path: id("$spareProduct"), want: 204},
		{op: "GET /api/v1/admin/products/{id}/images", path: id("$product"), want: 200},
		{
			op: "POST /api/v1/admin/products/{id}/images", path: id("$product"), want: 201,
			file: func(world) ([]byte, string) {
				return multipartBody("file", "a.png", "image/png", mediafixture.PNG(4, 4))
			},
		},
		{op: "PATCH /api/v1/admin/products/{id}/images/{imageId}", path: id("$product", "$image"), body: obj{"altText": "Front"}, want: 200},
		{op: "DELETE /api/v1/admin/products/{id}/images/{imageId}", path: id("$product", "$image"), want: 204},
		{op: "PATCH /api/v1/admin/products/{id}/stock", path: id("$product"), body: obj{"stock": 9}, want: 200},
		{op: "POST /api/v1/admin/products/bulk/price", body: obj{"items": list{obj{"productId": "$product", "price": 2000}}}, want: 200, foreign: 422},
		{op: "POST /api/v1/admin/products/bulk/price", body: obj{"items": list{obj{"variantId": "$variant", "price": 2000}}}, want: 200, foreign: 422},
		{op: "POST /api/v1/admin/products/bulk/stock", body: obj{"items": list{obj{"variantId": "$variant", "delta": 2}}}, want: 200, foreign: 422},
		{op: "POST /api/v1/admin/products/bulk/status", body: obj{"items": list{obj{"productId": "$product", "status": "draft"}}}, want: 200, foreign: 422},
		{
			op: "POST /api/v1/admin/products/import", query: "type=stock", want: 200, foreign: 422,
			file: func(w world) ([]byte, string) {
				return multipartBody("file", "stock.csv", "text/csv", []byte("sku,stock\r\n"+w["sku"]+",12\r\n"))
			},
		},
		{op: "GET /api/v1/admin/categories", want: 200},
		{op: "POST /api/v1/admin/categories", body: obj{"name": "New", "slug": "$new", "parentId": "$category"}, want: 201, foreign: 400},
		{op: "PATCH /api/v1/admin/categories/{id}", path: id("$category"), body: obj{"name": "Renamed"}, want: 200},
		{op: "DELETE /api/v1/admin/categories/{id}", path: id("$spareCategory"), want: 204},
		{op: "GET /api/v1/admin/brands", want: 200},
		{op: "POST /api/v1/admin/brands", body: obj{"name": "$new", "slug": "$new"}, want: 201},
		{op: "PATCH /api/v1/admin/brands/{id}", path: id("$brand"), body: obj{"slug": "$new"}, want: 200},
		{op: "DELETE /api/v1/admin/brands/{id}", path: id("$spareBrand"), want: 204},

		// Analytics.
		{op: "GET /api/v1/admin/analytics/overview", want: 200},
		{op: "GET /api/v1/admin/reports/sales-by-category", want: 200},
		{op: "GET /api/v1/admin/reports/sales-by-product", want: 200},
		{op: "GET /api/v1/admin/reports/conversion", want: 200},
		{op: "GET /api/v1/admin/reports/customers", want: 200},
		{op: "GET /api/v1/analytics/sales", want: 200},
		{op: "GET /api/v1/analytics/top-products", want: 200},
		{op: "GET /api/v1/analytics/overview", want: 200},

		// Platform administration.
		{op: "GET /api/v1/admin/webhooks", want: 200},
		{op: "POST /api/v1/admin/webhooks", body: hook, want: 201},
		{op: "PUT /api/v1/admin/webhooks/{id}", path: id("$webhook"), body: hook, want: 200},
		{op: "DELETE /api/v1/admin/webhooks/{id}", path: id("$webhook"), want: 204},
		{op: "GET /api/v1/admin/webhook-deliveries", want: 200, global: everyStore},
		{op: "POST /api/v1/admin/webhook-deliveries/{id}/replay", path: id("$delivery"), want: 200, global: everyStore},
		{op: "GET /api/v1/admin/queue/dlq", want: 200, global: everyStore},
		{op: "POST /api/v1/admin/queue/dlq/replay", body: obj{"ids": list{unknownID}}, want: 200, global: everyStore},
		{op: "GET /api/v1/admin/queue/stats", query: "kind=webhook", want: 200, global: everyStore},
		{op: "GET /api/v1/admin/audit-logs", want: 200, global: everyStore},
	}
	for i := range routes {
		routes[i].access = staff
	}
	return routes
}

func checkoutBody(cart, address string) obj {
	return obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-reg", "paymentMethod": "bank_transfer"}
}
