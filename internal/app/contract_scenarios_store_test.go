package app

import (
	"bytes"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/testutil/mediafixture"
)

// catalogItem is a published product with one variant in stock.
type catalogItem struct {
	id, slug, variant, category, brand string
}

// seedCatalog creates a category, a brand and a product through the admin API.
func (c *contract) seedCatalog(name string) catalogItem {
	c.t.Helper()
	item := catalogItem{slug: name + "-" + c.run}
	item.category = c.call(request{op: "POST /api/v1/admin/categories", as: c.owner, want: 201, body: obj{"name": "Category " + name, "slug": "cat-" + item.slug}}).str("data.id")
	item.brand = c.call(request{op: "POST /api/v1/admin/brands", as: c.owner, want: 201, body: obj{"name": "Brand " + item.slug, "slug": "brand-" + item.slug}}).str("data.id")
	item.id = c.call(request{op: "POST /api/v1/admin/products", as: c.owner, want: 201, body: obj{
		"title": "Product " + name, "slug": item.slug, "price": 100000, "compareAt": 120000, "inStock": true,
		"thumbnail": "https://example.test/thumb.jpg", "badges": list{"new"}, "description": "Bahan katun",
		"categoryId": item.category, "brandId": item.brand, "status": "published", "lowStockThreshold": 3,
		"images":   list{"https://example.test/1.jpg", "https://example.test/2.jpg"},
		"specs":    list{obj{"key": "Bahan", "value": "Katun"}},
		"variants": list{obj{"sku": "SKU-" + item.slug, "price": 100000, "stock": 50, "attributes": obj{"color": "red"}}},
	}}).str("data.id")
	product := c.call(request{op: "GET /api/v1/admin/products/{id}", path: []string{item.id}, as: c.owner, want: 200})
	item.variant = product.str("data.variants.0.id")
	return item
}

// recommendations covers the lists, why a product is in them, and the product views
// they are made from.
func (c *contract) recommendations(item, other catalogItem) {
	view := request{op: "POST /api/v1/events/product-view", want: 204, body: obj{"productId": item.id, "anonId": "visitor-" + c.run}}
	c.call(view)
	view.body = obj{"productId": unknownID, "anonId": "visitor-" + c.run}
	c.call(view)
	view.body, view.want = obj{"productId": "x"}, 400
	c.call(view)

	first, second := min(item.id, other.id), max(item.id, other.id)
	c.exec(`INSERT INTO order_product_pairs(tenant_id, product_id_a, product_id_b, pair_count) VALUES ($1, $2, $3, 4)`, c.tenant, first, second)
	c.exec(`INSERT INTO product_view_pairs(tenant_id, product_id_a, product_id_b, pair_count) VALUES ($1, $2, $3, 4)`, c.tenant, first, second)
	reader := c.register("reader")
	c.call(request{op: "PUT /api/v1/users/me/privacy", as: reader, want: 200, body: obj{
		"marketingEmails": false, "orderUpdates": true, "securityAlerts": true, "profileVisibility": "private", "dataProcessing": true, "analyticsTracking": true,
	}})
	c.call(request{op: "POST /api/v1/events/product-view", as: reader, want: 204, body: obj{"productId": item.id}})
	reason := func(r request) string {
		r.want = 200
		return c.call(r).str("data.0.reason")
	}
	require.Equal(c.t, "popular", reason(request{op: "GET /api/v1/recommendations/trending"}))
	require.Equal(c.t, "popular", reason(request{op: "GET /api/v1/recommendations/personalized"}))
	require.Equal(c.t, "co_purchase", reason(request{op: "GET /api/v1/recommendations/personalized", as: reader}))
	require.Equal(c.t, "co_purchase", reason(request{op: "GET /api/v1/products/{id}/frequently-bought-together", path: []string{item.id}}))
	require.Equal(c.t, "browsing", reason(request{op: "GET /api/v1/products/{id}/also-viewed", path: []string{item.slug}}))

	flood := request{op: "POST /api/v1/events/product-view", as: reader, want: 204, body: obj{"productId": item.id}}
	for range 59 { // one was sent above
		c.call(flood)
	}
	flood.want = 429
	c.call(flood)
}

// newsletter covers subscribing with a confirmation, and both ways to unsubscribe.
func (c *contract) newsletter() {
	reader := account{email: "news-" + c.run + "@example.test"}
	subscribe := request{op: "POST /api/v1/newsletter/subscribe", want: 200, body: obj{"email": reader.email, "locale": "en"}}
	require.Equal(c.t, "PENDING", c.call(subscribe).str("data.status"))
	confirm := request{op: "POST /api/v1/newsletter/confirm", want: 200, body: obj{"token": c.mailedToken(reader, "/newsletter/confirm")}}
	c.call(confirm)
	c.call(confirm)
	c.call(request{op: "POST /api/v1/newsletter/confirm", want: 400, body: obj{"token": "unknown"}})

	token := c.mailedToken(reader, "/newsletter/unsubscribe") // the welcome mail has only the unsubscribe link
	c.call(request{op: "POST /api/v1/newsletter/unsubscribe", want: 200, body: obj{"token": token}})
	c.call(request{
		op: "POST /api/v1/newsletter/unsubscribe", want: 200, query: "token=" + token,
		raw: []byte("List-Unsubscribe=One-Click"), contentType: "application/x-www-form-urlencoded",
	})
	c.call(request{op: "POST /api/v1/newsletter/unsubscribe", want: 400, body: obj{"token": "unknown"}})

	subscribe.body, subscribe.want = obj{"email": "x"}, 400
	c.call(subscribe)
	// One address gets only so many mails, whether it is known or not.
	subscribe.body, subscribe.want = obj{"email": "full-" + c.run + "@example.test"}, 200
	for range 5 {
		c.call(subscribe)
	}
	subscribe.want = 429
	c.call(subscribe)
}

// storefront covers the public catalog and everything a customer attaches to
// a product: reviews, questions, favorites and alerts.
func (c *contract) storefront() {
	item, other := c.seedCatalog("shirt"), c.seedCatalog("pants")
	c.call(request{op: "GET /api/v1/categories", want: 200})
	c.call(request{op: "GET /api/v1/brands", want: 200})
	c.call(request{op: "GET /api/v1/products", want: 200})
	c.call(request{op: "GET /api/v1/products", query: "q=product&include=facets&sort=price:asc&page=1&limit=1", want: 200})
	c.call(request{op: "GET /api/v1/products", query: "q=" + strings.Replace(item.slug, "shirt", "shrit", 1) + "&include=facets", want: 200})
	c.call(request{op: "GET /api/v1/products", query: "category=" + item.category + "," + other.category + "&brand=" + item.brand + "&minRating=1&onSale=true", want: 200})
	c.call(request{op: "GET /api/v1/products", query: "minRating=9", want: 400})
	c.call(request{op: "GET /api/v1/products", query: "minPrice=abc", want: 400})
	c.call(request{op: "GET /api/v1/products/{slug}", path: []string{item.slug}, want: 200})
	c.call(request{op: "GET /api/v1/products/{slug}", path: []string{"unknown"}, want: 404})
	c.call(request{op: "GET /api/v1/products/{slug}/related", path: []string{item.slug}, want: 200})
	c.recommendations(item, other)

	c.newsletter()

	c.call(request{op: "POST /api/v1/products/{id}/reviews", path: []string{item.id}, as: c.customer, want: 201, body: obj{"rating": 5, "comment": "Bagus"}})
	c.call(request{op: "GET /api/v1/products/{id}/reviews", path: []string{item.id}, want: 200})
	c.call(request{op: "GET /api/v1/products/{id}/reviews", path: []string{other.slug}, want: 200})
	c.call(request{op: "GET /api/v1/products/{id}/reviews/stats", path: []string{item.id}, want: 200})
	c.call(request{op: "GET /api/v1/products/{id}/reviews/stats", path: []string{"unknown"}, want: 404})
	review := c.db.Str(`SELECT id::text FROM reviews WHERE product_id = $1`, item.id)
	photo, photoType := multipartBody("photos", "foto.jpg", "image/jpeg", mediafixture.JPEG(40, 30))
	c.call(request{op: "POST /api/v1/products/{id}/reviews", path: []string{item.id}, as: c.owner, raw: photo, contentType: photoType, want: 400}) // no rating
	photo, photoType = multipartBody("photos", "foto.jpg", "image/jpeg", []byte("<html>"), "rating", "5")
	c.call(request{op: "POST /api/v1/products/{id}/reviews", path: []string{item.id}, as: c.owner, raw: photo, contentType: photoType, want: 415})
	photo, photoType = multipartBody("photos", "foto.jpg", "image/jpeg", mediafixture.JPEG(40, 30), "rating", "4", "comment", "Sesuai foto")
	c.call(request{op: "POST /api/v1/products/{id}/reviews", path: []string{item.id}, as: c.owner, raw: photo, contentType: photoType, want: 201})
	c.call(request{op: "GET /api/v1/products/{id}/reviews", path: []string{item.id}, want: 200})
	c.call(request{op: "POST /api/v1/reviews/{id}/vote", path: []string{review}, as: c.owner, want: 200, body: obj{"dir": "up"}})
	c.call(request{op: "POST /api/v1/reviews/{id}/vote", path: []string{review}, as: c.customer, want: 403, body: obj{"dir": "up"}})
	c.call(request{op: "GET /api/v1/products/{id}/reviews", path: []string{item.id}, as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/reviews", query: "productId=" + item.id + "&rating=4", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/reviews", query: "rating=x", as: c.owner, want: 400})
	photographed := c.db.Str(`SELECT id::text FROM reviews WHERE product_id = $1 AND rating = 4`, item.id)
	c.call(request{op: "DELETE /api/v1/admin/reviews/{id}", path: []string{photographed}, as: c.owner, want: 204})
	c.call(request{op: "DELETE /api/v1/admin/reviews/{id}", path: []string{photographed}, as: c.owner, want: 404})
	c.call(request{op: "POST /api/v1/products/{id}/reviews", path: []string{item.id}, as: c.customer, want: 409, body: obj{"rating": 4}})
	c.call(request{op: "DELETE /api/v1/products/{id}/reviews", path: []string{item.id}, as: c.customer, want: 204})
	c.call(request{op: "DELETE /api/v1/products/{id}/reviews", path: []string{item.id}, as: c.customer, want: 404})

	question := c.call(request{op: "POST /api/v1/products/{id}/questions", path: []string{item.id}, as: c.customer, want: 201, body: obj{"question": "Ada ukuran L?"}}).str("id")
	c.call(request{op: "GET /api/v1/products/{id}/questions", path: []string{item.id}, want: 200})
	c.call(request{op: "POST /api/v1/products/{id}/questions/{questionId}/answer", path: []string{item.id, question}, as: c.owner, want: 200, body: obj{"answer": "Ada, ukuran S sampai XL."}})
	c.call(request{op: "POST /api/v1/products/{id}/questions/{questionId}/vote", path: []string{item.id, question}, as: c.customer, want: 200, body: obj{"direction": "up"}})
	c.call(request{op: "POST /api/v1/products/{id}/questions/{questionId}/answer", path: []string{item.id, question}, as: c.customer, want: 403, body: obj{"answer": "Ada, ukuran S sampai XL."}})
	c.call(request{op: "GET /api/v1/products/{id}/questions", path: []string{item.id}, want: 200})
	c.call(request{op: "DELETE /api/v1/admin/questions/{id}", path: []string{question}, as: c.owner, want: 204})
	c.call(request{op: "DELETE /api/v1/admin/questions/{id}", path: []string{question}, as: c.owner, want: 404})

	c.call(request{op: "POST /api/v1/favorites", as: c.customer, want: 200, body: obj{"productId": item.id}})
	bare := c.call(request{op: "POST /api/v1/admin/products", as: c.owner, want: 201, body: obj{"title": "Bare", "slug": "bare-" + c.run, "price": 1000}}).str("data.id")
	c.call(request{op: "POST /api/v1/favorites", as: c.customer, want: 200, body: obj{"productId": bare}})
	c.call(request{op: "GET /api/v1/favorites", as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/favorites/{id}", path: []string{item.id}, as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/recommendations/personalized", as: c.customer, want: 200})

	alert := c.call(request{op: "POST /api/v1/alerts", as: c.customer, want: 201, body: obj{"productId": item.id, "variantId": item.variant, "type": "PRICE_DROP"}}).str("data.id")
	c.call(request{op: "POST /api/v1/alerts", as: c.customer, want: 200, body: obj{"productId": item.id, "variantId": item.variant, "type": "PRICE_DROP"}})
	c.call(request{op: "POST /api/v1/alerts", as: c.customer, want: 201, body: obj{"productId": other.id, "type": "PRICE_DROP"}})
	c.call(request{op: "POST /api/v1/alerts", as: c.customer, want: 400, body: obj{"productId": item.id, "type": "X"}})
	c.call(request{op: "GET /api/v1/alerts", as: c.customer, want: 200})
	c.call(request{op: "DELETE /api/v1/alerts/{id}", path: []string{alert}, as: c.customer, want: 204})
	c.call(request{op: "DELETE /api/v1/alerts/{id}", path: []string{alert}, as: c.customer, want: 404})
}

// engagement covers loyalty, web push and support tickets.
func (c *contract) engagement() {
	c.exec(`INSERT INTO loyalty_profiles(user_id, points, lifetime_points) VALUES ($1, 5000, 5000) ON CONFLICT (user_id) DO UPDATE SET points = 5000`, c.customer.id)
	reward := c.db.Str(`INSERT INTO loyalty_rewards(name, description, points_cost, active) VALUES ($1, 'Contract reward', 100, true) RETURNING id::text`, "contract-"+c.run)
	c.call(request{op: "GET /api/v1/loyalty/profile", as: c.customer, want: 200})
	c.call(request{op: "POST /api/v1/loyalty/redeem", as: c.customer, want: 200, body: obj{"reward_id": reward}})
	c.call(request{op: "POST /api/v1/loyalty/redeem", as: c.customer, want: 400, body: obj{"reward_id": ""}})
	c.call(request{op: "GET /api/v1/loyalty/transactions", as: c.customer, want: 200})
	c.loyaltyProgram()

	c.call(request{op: "GET /api/v1/push/vapid-key", as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/push/preferences", as: c.customer, want: 200})
	c.call(request{op: "PATCH /api/v1/push/preferences", as: c.customer, want: 200, body: obj{"enabled": true, "types": obj{"promo_updates": false}}})
	c.call(request{op: "PATCH /api/v1/push/preferences", as: c.customer, want: 200, body: obj{"types": obj{"stock_updates": false}}})
	choices := c.call(request{op: "GET /api/v1/push/preferences", as: c.customer, want: 200})
	require.Equal(c.t, []any{true, false, false}, []any{choices.at("types.order_update"), choices.at("types.promo_updates"), choices.at("types.stock_updates")}, "what was not named stays")
	c.call(request{op: "POST /api/v1/push/send-test", as: c.customer, want: 404})
	c.call(request{op: "POST /api/v1/push/subscription", as: c.customer, want: 200, body: obj{
		"endpoint": "https://fcm.googleapis.com/fcm/send/" + c.run,
		"keys":     obj{"p256dh": "BNcRdreALRFXTkOOUHK1EtK2wtaz5Ry4YfYCA_0QTpQtUbVlUls0VJXg7A8u-Ts1XbjhazAkj7I99e8QcYP7DkM", "auth": "tBHItJI5svbpez7KI4CCXg"},
	}})
	c.call(request{op: "POST /api/v1/push/subscription", as: c.customer, want: 200, body: obj{"subscription": obj{ // as the storefront sends it
		"endpoint": "https://fcm.googleapis.com/fcm/send/" + c.run + "-2",
		"keys":     obj{"p256dh": "BNcRdreALRFXTkOOUHK1EtK2wtaz5Ry4YfYCA_0QTpQtUbVlUls0VJXg7A8u-Ts1XbjhazAkj7I99e8QcYP7DkM", "auth": "tBHItJI5svbpez7KI4CCXg"},
	}, "userAgent": "x"}})
	require.Equal(c.t, 2, c.db.Int(`SELECT count(*) FROM push_subscriptions WHERE user_id = $1`, c.customer.id))
	c.call(request{op: "POST /api/v1/push/subscription", as: c.customer, want: 400, body: obj{"endpoint": "https://example.test/x", "keys": obj{"p256dh": "a", "auth": "b"}}})
	c.call(request{op: "DELETE /api/v1/push/subscription", as: c.customer, want: 200})

	c.searches()

	ticket := c.call(request{op: "POST /api/v1/support/tickets", as: c.customer, want: 201, body: obj{"subject": "Pesanan", "message": "Kapan dikirim?"}}).str("data.id")
	c.call(request{op: "POST /api/v1/support/tickets", as: c.customer, want: 400, body: obj{"subject": ""}})
	c.call(request{op: "GET /api/v1/support/tickets", as: c.customer, want: 200})
	c.call(request{op: "POST /api/v1/support/tickets/{ticketId}/messages", path: []string{ticket}, as: c.customer, want: 201, body: obj{"message": "Halo?"}})
	c.call(request{op: "POST /api/v1/support/tickets/{ticketId}/messages", path: []string{unknownID}, as: c.customer, want: 404, body: obj{"message": "Halo?"}})
	c.call(request{op: "GET /api/v1/support/tickets/{ticketId}/messages", path: []string{ticket}, as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/admin/support/tickets", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/support/tickets", query: "status=PENDING_AGENT&page=1&limit=5", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/support/tickets", query: "status=x", as: c.owner, want: 400})
	c.call(request{op: "GET /api/v1/support/tickets", query: "limit=1", as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/admin/support/tickets/{ticketId}/messages", path: []string{ticket}, as: c.owner, want: 200})
	c.call(request{op: "POST /api/v1/admin/support/tickets/{ticketId}/messages", path: []string{ticket}, as: c.owner, want: 201, body: obj{"message": "Besok"}})
	for prefix, reader := range map[string]account{"/api/v1/support/tickets/{ticketId}": c.customer, "/api/v1/admin/support/tickets/{ticketId}": c.owner} {
		c.call(request{op: "GET " + prefix + "/events", path: []string{ticket}, as: reader, want: 200})
		c.call(request{op: "GET " + prefix + "/events", path: []string{unknownID}, as: reader, want: 404})
		c.call(request{op: "POST " + prefix + "/read", path: []string{ticket}, as: reader, want: 204})
		c.call(request{op: "POST " + prefix + "/read", path: []string{unknownID}, as: reader, want: 404})
	}
	c.call(request{op: "PATCH /api/v1/admin/support/tickets/{ticketId}", path: []string{ticket}, as: c.owner, want: 200, body: obj{"status": "RESOLVED"}})
	c.call(request{op: "PATCH /api/v1/admin/support/tickets/{ticketId}", path: []string{ticket}, as: c.owner, want: 400, body: obj{"status": "x"}})
}

// loyaltyProgram covers the rules of the store and a referral.
func (c *contract) loyaltyProgram() {
	c.call(request{op: "GET /api/v1/loyalty/program", want: 200}) // the defaults
	c.call(request{op: "GET /api/v1/admin/loyalty/program", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/loyalty/referral", as: c.customer, want: 404})
	program := obj{
		"enabled": true, "earning": obj{"pointsPerAmount": 1, "amount": 1000},
		"tiers":    list{obj{"name": "bronze", "minLifetimePoints": 0, "multiplierBps": 10000}, obj{"name": "silver", "minLifetimePoints": 4000, "multiplierBps": 12500}},
		"referral": obj{"enabled": true, "rewardPoints": 250, "minOrderAmount": 50000, "holdDays": 14, "limit": 20},
	}
	c.call(request{op: "PUT /api/v1/admin/loyalty/program", as: c.owner, want: 200, body: program})
	require.Equal(c.t, "1000", c.db.Str(`SELECT metadata->'after'->'earning'->>'amount' FROM audit_logs
		WHERE user_agent = 'contract-' || $1 AND path = '/api/v1/admin/loyalty/program' AND method = 'PUT' AND metadata->>'tenantId' = $2`, c.run, c.tenant))
	program["earning"] = obj{"pointsPerAmount": 1, "amount": 0}
	require.Equal(c.t, "earning.amount", c.call(request{op: "PUT /api/v1/admin/loyalty/program", as: c.owner, want: 400, body: program}).str("error.details.field"))
	c.call(request{op: "GET /api/v1/admin/loyalty/program", as: c.owner, want: 200})
	require.Equal(c.t, true, c.call(request{op: "GET /api/v1/loyalty/program", want: 200}).at("data.enabled"))
	require.Equal(c.t, "silver", c.call(request{op: "GET /api/v1/loyalty/profile", as: c.customer, want: 200}).str("tier"))

	code := c.call(request{op: "GET /api/v1/loyalty/referral", as: c.customer, want: 200}).str("data.code")
	for name, code := range map[string]string{"friend": code, "stranger": "ZZZZZZZZ"} {
		c.call(request{op: "POST /api/v1/auth/register", want: 201, body: obj{
			"name": "Contract " + name, "email": name + "-" + c.run + "@example.test", "password": "Contract-pass-1", "referralCode": code,
		}})
	}
	require.EqualValues(c.t, 1, c.call(request{op: "GET /api/v1/loyalty/referral", as: c.customer, want: 200}).at("data.pending"))
}

const unknownID = "00000000-0000-4000-8000-00000000ffff"

// cart returns the id of a new guest cart holding two units of item.
func (c *contract) cart(item catalogItem) string {
	c.t.Helper()
	cart := c.call(request{op: "POST /api/v1/carts", want: 201, body: obj{"anonId": "anon-" + item.slug + time.Now().Format("150405.000000000")}}).str("data.cartId")
	c.call(request{op: "POST /api/v1/carts/{id}/items", path: []string{cart}, want: 200, body: obj{"productId": item.id, "variantId": item.variant, "qty": 2}})
	return cart
}

// order checks out a new cart of the customer and returns the order id.
func (c *contract) order(item catalogItem, address string) string {
	c.t.Helper()
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	return c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 201, body: obj{
		"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer", "notes": "Titip satpam",
	}}).str("data.orderId")
}

// offers covers bundles and quantity prices, for staff and in a guest cart.
func (c *contract) offers(item catalogItem, cart string) {
	other := c.seedCatalog("scarf")
	tiers := "/api/v1/admin/products/{id}/price-tiers"
	c.call(request{op: "PUT " + tiers, path: []string{item.id}, as: c.owner, want: 200, body: obj{"tiers": list{obj{"minQty": 5, "unitPrice": 1000}, obj{"minQty": 3, "unitPrice": 2000}}}})
	c.call(request{op: "PUT " + tiers, path: []string{item.id}, as: c.owner, want: 400, body: obj{"tiers": list{obj{"minQty": 1, "unitPrice": 2000}}}})
	c.call(request{op: "PUT " + tiers, path: []string{unknownID}, as: c.owner, want: 404, body: obj{"tiers": list{}}})
	require.EqualValues(c.t, 3, c.call(request{op: "GET " + tiers, path: []string{item.id}, as: c.owner, want: 200}).at("data.tiers.0.minQty"))
	c.call(request{op: "GET " + tiers, path: []string{unknownID}, as: c.owner, want: 404})

	const bundles = "/api/v1/admin/bundles"
	parts := list{obj{"variantId": item.variant, "qty": 1}, obj{"variantId": other.variant, "qty": 1}}
	set := c.call(request{op: "POST " + bundles, as: c.owner, want: 201, body: obj{"name": "Set", "price": 1000, "items": parts}}).str("data.id")
	for _, bad := range []obj{
		{"price": 1000, "items": parts}, {"name": "Set", "price": 0, "items": parts}, {"name": "Set", "price": 1000, "items": parts[:1]},
		{"name": "Set", "price": 999999999999, "items": parts}, {"name": "Set", "price": 1000, "items": list{parts[0], parts[0]}},
		{"name": "Set", "price": 1000, "items": list{parts[0], obj{"variantId": unknownID, "qty": 1}}},
		{"name": "Set", "price": 1000, "items": parts, "startsAt": "2027-01-02T00:00:00Z", "endsAt": "2027-01-01T00:00:00Z"},
	} {
		c.call(request{op: "POST " + bundles, as: c.owner, want: 400, body: bad})
	}
	c.call(request{op: "GET " + bundles, as: c.owner, want: 200})
	c.call(request{op: "GET " + bundles + "/{id}", path: []string{set}, as: c.owner, want: 200})
	c.call(request{op: "PATCH " + bundles + "/{id}", path: []string{set}, as: c.owner, want: 200, body: obj{"name": "Set hemat", "endsAt": nil, "items": parts}})
	c.call(request{op: "PATCH " + bundles + "/{id}", path: []string{unknownID}, as: c.owner, want: 404, body: obj{"name": "x"}})

	detail := c.call(request{op: "GET /api/v1/products/{slug}", path: []string{item.slug}, want: 200})
	require.Len(c.t, detail.at("data.priceTiers"), 2)
	require.Equal(c.t, set, detail.at("data.bundles.0.id"))
	added := c.call(request{op: "POST /api/v1/carts/{id}/bundles", path: []string{cart}, want: 200, body: obj{"bundleId": set}})
	require.Equal(c.t, "Set hemat", added.at("data.bundles.0.name"))
	require.Empty(c.t, added.at("data.priceChanges"), "the shopper changed the cart")
	c.call(request{op: "POST /api/v1/carts/{id}/bundles", path: []string{cart}, want: 409, body: obj{"bundleId": set, "qty": 999}})
	c.call(request{op: "POST /api/v1/carts/{id}/bundles", path: []string{cart}, want: 404, body: obj{"bundleId": unknownID}})
	c.call(request{op: "PATCH " + bundles + "/{id}", path: []string{set}, as: c.owner, want: 200, body: obj{"active": false}})
	c.call(request{op: "POST /api/v1/carts/{id}/bundles", path: []string{cart}, want: 409, body: obj{"bundleId": set}})
	c.call(request{op: "DELETE " + bundles + "/{id}", path: []string{set}, as: c.owner, want: 204})
	c.call(request{op: "DELETE " + bundles + "/{id}", path: []string{set}, as: c.owner, want: 404})
	c.call(request{op: "PUT " + tiers, path: []string{item.id}, as: c.owner, want: 200, body: obj{"tiers": list{}}})
}

// shopping covers cart, checkout, payment, fulfilment, returns and refunds,
// from both the customer's and the staff's side.
func (c *contract) shopping() {
	item := c.seedCatalog("jacket")
	code := "HEMAT" + c.run
	c.call(request{op: "POST /api/v1/admin/vouchers", as: c.owner, want: 201, body: obj{"code": code, "kind": "fixed_amount", "value": 5000, "minSpend": 1000, "perUserLimit": 5}})

	// Cart.
	c.call(request{op: "GET /api/v1/carts", want: 200})
	c.call(request{op: "GET /api/v1/carts", query: "owner=me", as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/carts", query: "anonId=active-" + c.run, want: 200})
	cart := c.cart(item)
	c.call(request{op: "GET /api/v1/carts/{id}", path: []string{unknownID}, want: 404})
	line := c.call(request{op: "GET /api/v1/carts/{id}", path: []string{cart}, want: 200}).str("data.items.0.id")
	c.offers(item, cart)
	c.call(request{op: "POST /api/v1/carts/{id}/items", path: []string{cart}, want: 400, body: obj{"productId": item.id, "qty": 0}})
	c.call(request{op: "PATCH /api/v1/carts/{id}/items/{itemId}", path: []string{cart, line}, want: 200, body: obj{"qty": 3}})
	c.call(request{op: "POST /api/v1/carts/{id}/apply-voucher", path: []string{cart}, want: 200, body: obj{"code": code}})
	c.call(request{op: "POST /api/v1/carts/{id}/apply-voucher", path: []string{cart}, want: 400, body: obj{"code": "UNKNOWN"}})
	c.call(request{op: "GET /api/v1/carts/{id}", path: []string{cart}, want: 200})
	c.call(request{op: "POST /api/v1/carts/{id}/quote/tax", path: []string{cart}, want: 200})
	c.call(request{op: "POST /api/v1/carts/{id}/quote/shipping", path: []string{cart}, want: 200, body: obj{"destination": "Jakarta Pusat", "courier": "jne"}})
	c.call(request{op: "POST /api/v1/carts/{id}/quote/shipping", path: []string{cart}, want: 400, body: obj{"destination": "", "courier": "jne"}})
	c.call(request{op: "DELETE /api/v1/carts/{id}/voucher", path: []string{cart}, want: 200})
	key := map[string]string{"Idempotency-Key": "contract-" + c.run}
	c.call(request{op: "DELETE /api/v1/carts/{id}/items/{itemId}", path: []string{cart, line}, header: key, want: 200})
	c.call(request{op: "DELETE /api/v1/carts/{id}/items/{itemId}", path: []string{cart, line}, header: key, want: 409})

	// Checkout.
	address := c.call(request{op: "POST /api/v1/users/me/addresses", as: c.customer, want: 201, body: addressBody()}).str("data.id")
	draft := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	c.call(request{op: "POST /api/v1/carts/{id}/apply-voucher", path: []string{draft}, as: c.customer, want: 200, body: obj{"code": code}})
	c.call(request{op: "POST /api/v1/checkout/draft", as: c.customer, want: 201, body: obj{"cartId": draft, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}})
	c.call(request{op: "POST /api/v1/checkout/draft", as: c.customer, want: 400, body: obj{"cartId": draft}})
	c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 400, body: obj{"cartId": draft}})
	manual := c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 201, body: obj{
		"cartId": draft, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer",
	}}).str("data.orderId")
	gateway, cancelled := c.order(item, address), c.order(item, address)

	// Payment, before and after it is settled.
	c.call(request{op: "GET /api/v1/orders", as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/orders/{orderId}", path: []string{manual}, as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/orders/{orderId}", path: []string{unknownID}, as: c.customer, want: 404})
	c.call(request{op: "GET /api/v1/orders/{orderId}/events", path: []string{manual}, as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/orders/{orderId}/events", path: []string{unknownID}, as: c.customer, want: 404})
	c.call(request{op: "POST /api/v1/payments/intent", as: c.customer, want: 200, body: obj{"orderId": manual, "channel": "snap"}})
	c.call(request{op: "POST /api/v1/payments/intent", as: c.customer, want: 404, body: obj{"orderId": unknownID, "channel": "snap"}})
	c.call(request{op: "GET /api/v1/payments/{orderId}/status", path: []string{manual}, as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/payments/{orderId}/instructions", path: []string{manual}, as: c.customer, want: 200})
	// The content decides what a file is, so this has to be a real PNG header.
	proof, proofType := multipartBody("proof", "proof.png", "image/png", append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 2<<20)...))
	page, pageType := multipartBody("proof", "proof.png", "image/png", []byte("<html><script>alert(1)</script>"))
	c.call(request{op: "POST /api/v1/payments/{orderId}/proof", path: []string{manual}, as: c.customer, raw: page, contentType: pageType, want: 415})
	c.call(request{op: "POST /api/v1/payments/{orderId}/proof", path: []string{unknownID}, as: c.customer, raw: proof, contentType: proofType, want: 404})
	c.call(request{op: "POST /api/v1/payments/{orderId}/proof", path: []string{manual}, as: c.customer, raw: proof, contentType: proofType, want: 201})
	c.call(request{op: "GET /api/v1/admin/orders/{id}/payment-proofs", path: []string{cancelled}, as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/orders/{id}/payment-proofs", path: []string{unknownID}, as: c.owner, want: 404})
	proofID := c.call(request{op: "GET /api/v1/admin/orders/{id}/payment-proofs", path: []string{manual}, as: c.owner, want: 200}).str("data.0.id")
	c.call(request{op: "GET /api/v1/admin/orders/{id}/payment-proofs/{proofId}", path: []string{manual, proofID}, as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/orders/{id}/payment-proofs/{proofId}", path: []string{cancelled, proofID}, as: c.owner, want: 404})
	c.call(request{op: "POST /api/v1/orders/{orderId}/cancel", path: []string{cancelled}, as: c.customer, want: 200})
	c.call(request{op: "POST /api/v1/orders/{orderId}/cancel", path: []string{cancelled}, as: c.customer, want: 400})
	c.call(request{op: "POST /api/v1/admin/orders/{id}/confirm-payment", path: []string{manual}, as: c.owner, want: 200, body: obj{"note": "Transfer diterima"}})
	c.call(request{op: "POST /api/v1/admin/orders/{id}/confirm-payment", path: []string{manual}, as: c.owner, want: 409})
	c.call(request{op: "POST /api/v1/payments/{orderId}/proof", path: []string{manual}, as: c.customer, raw: proof, contentType: proofType, want: 409})
	paid := c.midtransCallback(gateway, "settlement")
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: paid})
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 409, body: paid})
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 401, body: obj{"order_id": gateway, "signature_key": "x"}})
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"unknown"}, want: 404, body: paid})
	c.call(request{op: "GET /api/v1/payments/{orderId}/status", path: []string{gateway}, as: c.customer, want: 200})

	// A payment for a cancelled order has to be refunded by hand.
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(cancelled, "settlement")})
	refundable := c.call(request{op: "GET /api/v1/admin/payments/refund-needed", as: c.owner, want: 200}).str("data.0.id")
	c.call(request{op: "POST /api/v1/admin/payments/{id}/mark-refunded", path: []string{refundable}, as: c.owner, want: 200})
	c.call(request{op: "POST /api/v1/admin/payments/{id}/mark-refunded", path: []string{refundable}, as: c.owner, want: 409})

	// Fulfilment.
	c.call(request{op: "GET /api/v1/orders/{orderId}/shipment", path: []string{manual}, as: c.customer, want: 404})
	c.call(request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{manual}, as: c.owner, want: 204, body: obj{"status": "PACKED"}})
	c.call(request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{manual}, as: c.owner, want: 400, body: obj{"status": "x"}})
	c.call(request{op: "POST /api/v1/admin/orders/{id}/shipment", path: []string{manual}, as: c.owner, want: 201, body: obj{"courier": "jne", "trackingNumber": "JNE" + c.run}})
	c.call(request{op: "POST /api/v1/admin/orders/{id}/shipment", path: []string{manual}, as: c.owner, want: 409, body: obj{"courier": "jne", "trackingNumber": "JNE" + c.run}})
	secret := map[string]string{"X-Webhook-Secret": "contract"}
	c.call(request{op: "POST /api/v1/webhooks/shipping/{courier}", path: []string{"jne"}, header: secret, want: 204, body: obj{"orderId": manual, "externalStatus": "in_transit", "description": "Berangkat", "location": "Jakarta", "occurredAt": time.Now().UTC().Format(time.RFC3339)}})
	for _, body := range []string{"", "status=in_transit"} { // couriers that send everything in the query
		sent := c.from("192.0.2.1", http.MethodPost, "/api/v1/webhooks/shipping/jne?status=in_transit&location=Bandung&orderId="+manual, body, "X-Webhook-Secret", "contract")
		require.Equal(c.t, 204, sent.Code, sent.Body)
	}
	c.call(request{op: "POST /api/v1/webhooks/shipping/{courier}", path: []string{"jne"}, header: secret, want: 204, body: obj{"orderId": manual, "externalStatus": "delivered"}})
	c.call(request{op: "POST /api/v1/webhooks/shipping/{courier}", path: []string{"jne"}, header: secret, want: 404, body: obj{"orderId": unknownID, "externalStatus": "delivered", "description": c.run}})
	c.call(request{op: "POST /api/v1/webhooks/shipping/{courier}", path: []string{"jne"}, want: 401, body: obj{"orderId": manual, "externalStatus": "delivered"}})
	c.call(request{op: "GET /api/v1/orders/{orderId}/shipment", path: []string{manual}, as: c.customer, want: 200})
	detail := c.call(request{op: "GET /api/v1/orders/{orderId}", path: []string{manual}, as: c.customer, want: 200})
	require.NotEmpty(c.t, detail.at("data.shipping.service"))
	require.NotEmpty(c.t, detail.at("data.shipping.shippedAt"))
	c.call(request{op: "GET /api/v1/orders/{orderId}/invoice", path: []string{manual}, as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/orders/{orderId}/invoice", path: []string{unknownID}, as: c.customer, want: 404})
	c.call(request{op: "GET /api/v1/admin/orders/{id}/invoice", path: []string{manual}, as: c.owner, want: 200})

	// Returns and refunds.
	c.call(request{op: "POST /api/v1/orders/{orderId}/returns", path: []string{cancelled}, as: c.customer, want: 409, body: obj{"reason": "Rusak"}})
	ret := c.call(request{op: "POST /api/v1/orders/{orderId}/returns", path: []string{manual}, as: c.customer, want: 201, body: obj{"reason": "Rusak", "notes": "Jahitan lepas"}}).str("data.id")
	c.call(request{op: "GET /api/v1/returns", as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/returns/{returnId}", path: []string{ret}, as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/returns/{returnId}", path: []string{unknownID}, as: c.customer, want: 404})
	c.call(request{op: "GET /api/v1/admin/returns", as: c.owner, want: 200})
	c.call(request{op: "PATCH /api/v1/admin/returns/{returnId}", path: []string{ret}, as: c.owner, want: 200, body: obj{"status": "APPROVED"}})
	c.call(request{op: "PATCH /api/v1/admin/returns/{returnId}", path: []string{unknownID}, as: c.owner, want: 404, body: obj{"status": "APPROVED"}})
	// The manual payment has no gateway to refund through: pretend it was
	// taken by the stub gateway.
	c.exec(`UPDATE payments SET provider = 'stub' WHERE order_id = $1`, manual)
	c.call(request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{ret}, as: c.owner, want: 200, body: obj{"amount": 50000, "reason": "Barang rusak"}})
	c.call(request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{ret}, as: c.owner, want: 409, body: obj{"amount": 50000}})
	c.call(request{op: "GET /api/v1/returns/{returnId}", path: []string{ret}, as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/admin/returns", as: c.owner, want: 200})

	// The order events above left notifications.
	note := c.call(request{op: "GET /api/v1/notifications", as: c.customer, want: 200}).str("data.0.id")
	c.call(request{op: "GET /api/v1/notifications/unread-count", as: c.customer, want: 200})
	c.call(request{op: "POST /api/v1/notifications/{id}/read", path: []string{note}, as: c.customer, want: 200})
	c.call(request{op: "POST /api/v1/notifications/read-all", as: c.customer, want: 204})
	c.call(request{op: "GET /api/v1/notifications", as: c.customer, want: 200})
	c.call(request{op: "GET /api/v1/users/me/data-export", as: c.customer, want: 200})

	c.staffOrders(manual)
}

// midtransCallback is a signed Midtrans notification for the order's payment.
// midtransCallback is a signed notification. reference is the id at Midtrans; of is the
// order when that is another one.
func (c *contract) midtransCallback(reference, status string, of ...string) obj {
	c.t.Helper()
	order := append(of, reference)[0]
	amount := fmt.Sprintf("%d.00", c.db.Int(`SELECT amount FROM payments WHERE order_id = $1 ORDER BY created_at DESC LIMIT 1`, order))
	sum := sha512.Sum512([]byte(reference + "200" + amount + "contract"))
	return obj{"order_id": reference, "status_code": "200", "gross_amount": amount, "transaction_status": status, "signature_key": hex.EncodeToString(sum[:])}
}

// multipartBody is a form with one file. Writing to memory cannot fail.
func multipartBody(field, name, contentType string, content []byte, fields ...string) ([]byte, string) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, _ := w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {fmt.Sprintf(`form-data; name="%s"; filename="%s"`, field, name)},
		"Content-Type":        {contentType},
	})
	_, _ = part.Write(content)
	for i := 0; i < len(fields); i += 2 {
		_ = w.WriteField(fields[i], fields[i+1])
	}
	_ = w.Close()
	return buf.Bytes(), w.FormDataContentType()
}

// searches covers suggestions, trending, recent and saved searches.
func (c *contract) searches() {
	item := c.seedCatalog("search")
	c.exec(`UPDATE products SET title = 'Sepatu Kontrak' WHERE id = $1`, item.id)
	for i := range 3 {
		visitor := c.register(fmt.Sprintf("searcher%d", i))
		c.call(request{op: "PUT /api/v1/users/me/privacy", as: visitor, want: 200, body: obj{ // only searches of customers who agree count
			"profileVisibility": "private", "dataProcessing": true, "analyticsTracking": true,
		}})
		c.call(request{op: "POST /api/v1/search/events", as: visitor, want: 204, body: obj{"query": "sepatu kontrak"}})
	}
	c.call(request{op: "POST /api/v1/search/events", as: c.customer, want: 204, body: obj{"query": "sepatu kontrak"}})
	require.Equal(c.t, "query", c.call(request{op: "GET /api/v1/search/suggestions", query: "q=sepatu", want: 200}).str("0.type"))
	require.Equal(c.t, "sepatu kontrak", c.call(request{op: "GET /api/v1/search/trending", want: 200}).str("0.value"))
	c.call(request{op: "GET /api/v1/search/recent", as: c.customer, want: 200})
	c.call(request{op: "DELETE /api/v1/search/recent", as: c.customer, want: 204})

	saved := c.call(request{op: "POST /api/v1/search/saved", as: c.customer, want: 201, body: obj{
		"name": "Sepatu", "alertEnabled": true, "filters": obj{"query": "sepatu", "priceRange": []int{0, 500000}, "sortBy": "relevance"},
	}}).str("id")
	c.call(request{op: "POST /api/v1/search/saved", as: c.customer, want: 400, body: obj{"name": "", "filters": obj{}}})
	c.call(request{op: "GET /api/v1/search/saved", as: c.customer, want: 200})
	c.call(request{op: "PATCH /api/v1/search/saved/{id}/alert", path: []string{saved}, as: c.customer, want: 200, body: obj{"alertEnabled": false}})
	c.call(request{op: "PATCH /api/v1/search/saved/{id}/alert", path: []string{unknownID}, as: c.customer, want: 404, body: obj{"alertEnabled": false}})
	c.call(request{op: "DELETE /api/v1/search/saved/{id}", path: []string{saved}, as: c.customer, want: 204})
	c.call(request{op: "DELETE /api/v1/search/saved/{id}", path: []string{saved}, as: c.customer, want: 404})
}
