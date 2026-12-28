package app

import (
	"net/url"
	"strings"
	"time"

	"github.com/noah-isme/backend-toko/internal/testutil/mediafixture"

	"github.com/stretchr/testify/require"
)

// staffOrders covers the staff's reads of the orders shopping left behind.
func (c *contract) staffOrders(order string) {
	c.call(request{op: "POST /api/v1/admin/orders/bulk/status", as: c.owner, want: 200, body: obj{"orderIds": list{unknownID}, "status": "PACKED"}})
	c.call(request{op: "POST /api/v1/admin/orders/bulk/status", as: c.owner, want: 400, body: obj{"orderIds": list{unknownID}, "status": "PAID"}})
	c.call(request{op: "GET /api/v1/admin/customers/export", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/inventory/export", as: c.owner, want: 200})
	for _, report := range []string{"sales-by-category", "sales-by-product", "conversion", "customers"} {
		c.call(request{op: "GET /api/v1/admin/reports/" + report, query: "format=pdf", as: c.owner, want: 200})
	}
	c.call(request{op: "GET /api/v1/admin/returns", query: "status=requested&page=1&limit=5", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/returns", query: "status=unknown", as: c.owner, want: 400})
	c.call(request{op: "GET /api/v1/admin/orders", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/orders", query: "status=x", as: c.owner, want: 400})
	c.call(request{op: "GET /api/v1/admin/orders/stats", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/orders/export", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/orders/{id}", path: []string{order}, as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/orders/{id}", path: []string{unknownID}, as: c.owner, want: 404})
	c.call(request{op: "GET /api/v1/admin/customers", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/customers", query: "page=1&q=a", as: c.owner, want: 200})

	c.call(request{op: "GET /api/v1/admin/analytics/overview", as: c.owner, want: 200})
	for _, report := range []string{
		"GET /api/v1/admin/reports/sales-by-category", "GET /api/v1/admin/reports/sales-by-product",
		"GET /api/v1/admin/reports/conversion", "GET /api/v1/admin/reports/customers",
	} {
		c.call(request{op: report, as: c.owner, want: 200})
		c.call(request{op: report, query: "format=csv", as: c.owner, want: 200})
		c.call(request{op: report, query: "from=x", as: c.owner, want: 400})
	}
	c.call(request{op: "GET /api/v1/analytics/overview", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/analytics/sales", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/analytics/sales", query: "from=x&to=y", as: c.owner, want: 400})
	c.call(request{op: "GET /api/v1/analytics/top-products", as: c.owner, want: 200})
}

// productImages covers the upload of product images and how the shop shows them.
func (c *contract) productImages(item catalogItem) {
	list, one := "/api/v1/admin/products/{id}/images", "/api/v1/admin/products/{id}/images/{imageId}"
	file, fileType := multipartBody("file", "a.jpg", "image/jpeg", mediafixture.JPEG(900, 600), "altText", "Tampak depan", "position", "0")
	image := c.call(request{op: "POST " + list, path: []string{item.id}, as: c.owner, raw: file, contentType: fileType, want: 201}).str("data.id")
	c.call(request{op: "POST " + list, path: []string{unknownID}, as: c.owner, raw: file, contentType: fileType, want: 404})
	c.call(request{op: "POST " + list, path: []string{item.id}, as: c.owner, want: 400})
	file, fileType = multipartBody("file", "a.svg", "image/svg+xml", []byte("<svg/>"))
	c.call(request{op: "POST " + list, path: []string{item.id}, as: c.owner, raw: file, contentType: fileType, want: 415})
	c.call(request{op: "GET " + list, path: []string{item.id}, as: c.owner, want: 200})
	c.call(request{op: "PATCH " + one, path: []string{item.id, image}, as: c.owner, want: 200, body: obj{"altText": "Tampak samping", "position": 0}})
	c.call(request{op: "PATCH " + one, path: []string{item.id, image}, as: c.owner, want: 400, body: obj{"position": -1}})
	c.call(request{op: "GET /api/v1/products/{slug}", path: []string{item.slug}, want: 200})
	c.call(request{op: "DELETE " + one, path: []string{item.id, image}, as: c.owner, want: 204})
	c.call(request{op: "DELETE " + one, path: []string{item.id, image}, as: c.owner, want: 404})
}

// staffCatalog covers catalog, stock and promotion management.
func (c *contract) staffCatalog() {
	item := c.seedCatalog("hat")
	c.productImages(item)
	c.call(request{op: "GET /api/v1/admin/products", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/products", query: "status=x", as: c.owner, want: 400})
	c.call(request{op: "POST /api/v1/admin/products", as: c.owner, want: 400, body: obj{"title": ""}})
	// Such a price times a quantity could overflow, and the goods would be free.
	c.call(request{op: "POST /api/v1/admin/products", as: c.owner, want: 400, body: obj{"title": "Dear", "price": 1_000_000_000_001}})
	c.call(request{op: "POST /api/v1/admin/products", as: c.owner, want: 400, body: obj{"title": "Dear", "price": 1, "variants": list{obj{"price": 1_000_000_000_001}}}})
	c.call(request{op: "POST /api/v1/admin/products", as: c.owner, want: 409, body: obj{"title": "Again", "slug": item.slug, "price": 1}})
	c.call(request{op: "GET /api/v1/admin/products/{id}", path: []string{unknownID}, as: c.owner, want: 404})
	c.call(request{op: "PATCH /api/v1/admin/products/{id}", path: []string{item.id}, as: c.owner, want: 204, body: obj{"title": "Renamed", "compareAt": nil}})
	c.call(request{op: "PATCH /api/v1/admin/products/{id}/stock", path: []string{item.id}, as: c.owner, want: 200, body: obj{"stock": 40, "inStock": true}})

	c.call(request{op: "POST /api/v1/admin/products/bulk/price", as: c.owner, want: 200, body: obj{"items": list{
		obj{"productId": item.id, "price": 90000, "compareAt": 100000, "applyTo": "product"}, obj{"variantId": item.variant, "price": 95000},
	}}})
	c.call(request{op: "POST /api/v1/admin/products/bulk/price", as: c.owner, want: 422, body: obj{"items": list{obj{"productId": unknownID, "price": 1}}}})
	c.call(request{op: "POST /api/v1/admin/products/bulk/price", as: c.owner, want: 400, body: obj{"items": list{}}})
	c.call(request{op: "POST /api/v1/admin/products/bulk/price", as: c.owner, want: 422, body: obj{"items": list{obj{"productId": unknownID, "price": 1_000_000_000_001}}}})
	c.call(request{op: "POST /api/v1/admin/products/bulk/stock", as: c.owner, want: 200, body: obj{"items": list{obj{"variantId": item.variant, "delta": 5}}}})
	c.call(request{op: "POST /api/v1/admin/products/bulk/status", as: c.owner, want: 200, body: obj{"items": list{obj{"productId": item.id, "status": "draft"}}}})

	export := c.call(request{op: "GET /api/v1/admin/products/export", as: c.owner, want: 200})
	upload, uploadType := multipartBody("file", "products.csv", "text/csv", export.raw)
	c.call(request{op: "POST /api/v1/admin/products/import", query: "type=products&dryRun=true", as: c.owner, raw: upload, contentType: uploadType, want: 200})
	for csv, want := range map[string]int{
		"sku,stock\r\nSKU-" + item.slug + ",12\r\n": 200, // changes a row
		"sku,stock\r\nunknown,12\r\n":               422,
		"sku\r\n":                                   400,
	} {
		upload, uploadType = multipartBody("file", "stock.csv", "text/csv", []byte(csv))
		c.call(request{op: "POST /api/v1/admin/products/import", query: "type=stock&dryRun=false", as: c.owner, raw: upload, contentType: uploadType, want: want})
	}

	c.call(request{op: "GET /api/v1/admin/inventory", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/inventory", query: "page=1&limit=2&q=a", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/inventory", query: "stockStatus=x", as: c.owner, want: 400})
	c.call(request{op: "PATCH /api/v1/admin/inventory/{variantId}", path: []string{item.variant}, as: c.owner, want: 200, body: obj{"stock": 20}})
	c.call(request{op: "PATCH /api/v1/admin/inventory/{variantId}", path: []string{item.variant}, as: c.owner, want: 200, body: obj{"delta": -5}})
	c.call(request{op: "PATCH /api/v1/admin/inventory/{variantId}", path: []string{unknownID}, as: c.owner, want: 404, body: obj{"stock": 20}})

	child := c.call(request{op: "POST /api/v1/admin/categories", as: c.owner, want: 201, body: obj{"name": "Child", "slug": "child-" + c.run, "parentId": item.category}}).str("data.id")
	c.call(request{op: "POST /api/v1/admin/categories", as: c.owner, want: 409, body: obj{"name": "Child", "slug": "child-" + c.run}})
	c.call(request{op: "GET /api/v1/admin/categories", as: c.owner, want: 200})
	c.call(request{op: "PATCH /api/v1/admin/categories/{id}", path: []string{child}, as: c.owner, want: 200, body: obj{"name": "Child 2"}})
	c.call(request{op: "DELETE /api/v1/admin/categories/{id}", path: []string{child}, as: c.owner, want: 204})
	c.call(request{op: "DELETE /api/v1/admin/categories/{id}", path: []string{child}, as: c.owner, want: 404})
	brand := c.call(request{op: "POST /api/v1/admin/brands", as: c.owner, want: 201, body: obj{"name": "Plain " + c.run, "slug": "plain-" + c.run}}).str("data.id")
	c.call(request{op: "POST /api/v1/admin/brands", as: c.owner, want: 400, body: obj{"name": ""}})
	c.call(request{op: "GET /api/v1/admin/brands", as: c.owner, want: 200})
	c.call(request{op: "PATCH /api/v1/admin/brands/{id}", path: []string{brand}, as: c.owner, want: 200, body: obj{"name": "Plain 2 " + c.run}})
	c.call(request{op: "DELETE /api/v1/admin/brands/{id}", path: []string{brand}, as: c.owner, want: 204})

	now := time.Now().UTC().Truncate(time.Second)
	sale := obj{
		"name": "Flash", "slug": "flash-" + c.run, "status": "ACTIVE",
		"startsAt": now.Add(-time.Hour), "endsAt": now.Add(time.Hour),
		"items": list{obj{"productId": item.id, "salePrice": 50000, "stockLimit": 5}},
	}
	c.call(request{op: "POST /api/v1/admin/products/bulk/status", as: c.owner, want: 200, body: obj{"items": list{obj{"productId": item.id, "status": "published"}}}})
	campaign := c.call(request{op: "POST /api/v1/admin/flash-sales", as: c.owner, want: 201, body: sale}).str("data.id")
	c.call(request{op: "POST /api/v1/admin/flash-sales", as: c.owner, want: 400, body: obj{"name": ""}})
	c.call(request{op: "GET /api/v1/flash-sales", want: 200})
	c.call(request{op: "PATCH /api/v1/admin/settings", as: c.owner, want: 200, body: obj{
		"branding": obj{"primaryColor": "#2563eb"}, "contact": obj{"whatsapp": "+62 812 0000"}, "social": obj{"tiktok": "https://example.com/toko"},
	}})
	c.call(request{op: "PATCH /api/v1/admin/settings", as: c.owner, want: 400, body: obj{"branding": obj{"primaryColor": "blue"}}})
	c.call(request{op: "GET /api/v1/storefront/config", want: 200})
	c.call(request{op: "GET /api/v1/admin/flash-sales", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/flash-sales/{id}", path: []string{campaign}, as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/flash-sales/{id}", path: []string{unknownID}, as: c.owner, want: 404})
	c.call(request{op: "PATCH /api/v1/admin/flash-sales/{id}", path: []string{campaign}, as: c.owner, want: 200, body: obj{"name": "Flash 2"}})
	c.call(request{op: "PATCH /api/v1/admin/flash-sales/{id}", path: []string{campaign}, as: c.owner, want: 400, body: obj{"status": "x"}})

	code := "PCT" + strings.ToUpper(c.run)
	voucher := obj{
		"code": code, "kind": "percent", "value": 0, "percentBps": 1000, "minSpend": 1000, "usageLimit": 10, "perUserLimit": 1,
		"validFrom": now.Add(-time.Hour), "validTo": now.Add(time.Hour), "productIds": list{item.id}, "categoryIds": list{}, "brandIds": list{},
		"combinable": true, "priority": 1,
	}
	c.call(request{op: "POST /api/v1/admin/vouchers", as: c.owner, want: 201, body: voucher})
	c.call(request{op: "POST /api/v1/admin/vouchers", as: c.owner, want: 409, body: voucher})
	c.call(request{op: "POST /api/v1/admin/vouchers", as: c.owner, want: 400, body: obj{"code": ""}})
	c.call(request{op: "PUT /api/v1/admin/vouchers/{code}", path: []string{code}, as: c.owner, want: 200, body: voucher})
	c.call(request{op: "PUT /api/v1/admin/vouchers/{code}", path: []string{"UNKNOWN"}, as: c.owner, want: 404, body: voucher})
	c.call(request{op: "POST /api/v1/admin/vouchers/preview", as: c.owner, want: 200, body: obj{"code": code, "cartTotal": 100000, "items": list{obj{"productId": item.id, "subtotal": 100000}}}})
	c.call(request{op: "POST /api/v1/admin/vouchers/preview", as: c.owner, want: 404, body: obj{"code": "UNKNOWN", "cartTotal": 1, "items": list{obj{"productId": item.id, "subtotal": 1}}}})
	c.call(request{op: "GET /api/v1/vouchers", want: 200})
	c.call(request{op: "GET /api/v1/admin/vouchers", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/vouchers/stats", as: c.owner, want: 200})
	c.call(request{op: "DELETE /api/v1/admin/vouchers/{code}", path: []string{code}, as: c.owner, want: 204})
	c.call(request{op: "DELETE /api/v1/admin/vouchers/{code}", path: []string{code}, as: c.owner, want: 404})

	c.call(request{op: "DELETE /api/v1/admin/products/{id}", path: []string{c.seedCatalog("unused").id}, as: c.owner, want: 204})
	c.call(request{op: "DELETE /api/v1/admin/products/{id}", path: []string{unknownID}, as: c.owner, want: 404})
}

// store covers the tenant, its settings and staff, and the newsletter list.
func (c *contract) store() {
	c.call(request{op: "GET /api/v1/tenant", as: c.customer, want: 200})
	slug := "contract-" + c.run
	c.call(request{op: "POST /api/v1/onboarding", as: c.owner, want: 201, body: obj{"name": "Contract", "slug": slug}})
	c.call(request{op: "POST /api/v1/onboarding", as: c.owner, want: 409, body: obj{"name": "Contract", "slug": slug}})
	c.call(request{op: "POST /api/v1/onboarding", as: c.owner, want: 400, body: obj{"name": ""}})
	c.call(request{op: "POST /api/v1/onboarding", as: c.owner, want: 400, body: obj{"name": strings.Repeat("x", 101), "slug": slug + "-2"}})

	c.call(request{op: "GET /api/v1/admin/settings", as: c.owner, want: 200})
	c.call(request{op: "PATCH /api/v1/admin/settings", as: c.owner, want: 200, body: obj{"inventory": obj{"lowStockThreshold": 7}, "theme": "dark"}})
	c.call(request{op: "PATCH /api/v1/admin/settings", as: c.owner, want: 400, body: obj{"inventory": obj{"lowStockThreshold": -1}}})
	c.call(request{op: "POST /api/v1/admin/onboarding", as: c.owner, want: 200, body: obj{"step": "done"}})

	c.call(request{op: "GET /api/v1/admin/roles", as: c.owner, want: 200})
	c.call(request{op: "GET /api/v1/admin/roles", as: c.customer, want: 403})
	member := c.register("member")
	c.call(request{op: "POST /api/v1/admin/staff", as: c.owner, want: 201, body: obj{"email": member.email, "role": "support"}})
	c.call(request{op: "POST /api/v1/admin/staff", as: c.owner, want: 409, body: obj{"email": member.email, "role": "support"}})
	c.call(request{op: "POST /api/v1/admin/staff", as: c.owner, want: 404, body: obj{"email": "nobody@example.test", "role": "support"}})
	c.call(request{op: "GET /api/v1/admin/staff", as: c.owner, want: 200})
	c.call(request{op: "PATCH /api/v1/admin/staff/{userId}", path: []string{member.id}, as: c.owner, want: 200, body: obj{"role": "manager"}})
	c.call(request{op: "PATCH /api/v1/admin/staff/{userId}", path: []string{member.id}, as: c.owner, want: 400, body: obj{"role": "x"}})
	c.call(request{op: "DELETE /api/v1/admin/staff/{userId}", path: []string{member.id}, as: c.owner, want: 204})
	c.call(request{op: "DELETE /api/v1/admin/staff/{userId}", path: []string{member.id}, as: c.owner, want: 404})

	c.call(request{op: "POST /api/v1/newsletter/subscribe", want: 200, body: obj{"email": "list-" + c.run + "@example.test"}})
	c.call(request{op: "GET /api/v1/admin/newsletter/subscribers", as: c.owner, want: 200})
}

// experiments covers feature flags and experiments, for staff and for visitors.
func (c *contract) experiments() {
	flag := request{op: "PUT /api/v1/admin/features/{key}", path: []string{"new-card"}, as: c.owner, want: 200, body: obj{"enabled": true, "rolloutBps": 5000, "description": "New card"}}
	c.call(flag)
	flag.want, flag.body = 400, obj{"enabled": true}
	c.call(flag)
	manager := c.register("flag-manager")
	c.exec(`UPDATE tenant_memberships SET role = 'MANAGER' WHERE user_id = $1`, manager.id)
	flag.as, flag.want = manager, 403 // may read the settings only
	c.call(flag)
	c.call(request{op: "GET /api/v1/admin/features", as: manager, want: 200})

	variants := list{obj{"key": "a", "weight": 50}, obj{"key": "b", "weight": 50}}
	experiment := request{op: "PUT /api/v1/admin/experiments/{key}", path: []string{"checkout-cta"}, as: c.owner, want: 200, body: obj{"status": "running", "description": "CTA", "variants": variants}}
	c.call(experiment)

	visitor := "visitor-" + c.run
	variant := c.call(request{op: "GET /api/v1/features", query: "anonId=" + visitor, want: 200}).str("data.experiments.checkout-cta.variant")
	c.call(request{op: "GET /api/v1/features", as: c.customer, want: 200}).str("data.experiments.checkout-cta.variant")
	c.call(request{op: "GET /api/v1/features", query: "anonId=" + strings.Repeat("x", 129), want: 400})
	exposure := request{op: "POST /api/v1/experiments/{key}/exposure", path: []string{"checkout-cta"}, want: 204, body: obj{"variant": variant, "anonId": visitor}}
	c.call(exposure)
	c.call(exposure)
	exposure.want, exposure.body = 409, obj{"variant": "forged", "anonId": visitor}
	c.call(exposure)
	exposure.want, exposure.body = 400, obj{"variant": variant}
	c.call(exposure)
	exposure.want, exposure.path = 404, []string{"unknown"}
	exposure.body = obj{"variant": variant, "anonId": visitor}
	c.call(exposure)
	exposure.as = c.customer
	for range 60 {
		c.call(exposure)
	}
	exposure.want = 429
	c.call(exposure)

	c.call(request{op: "GET /api/v1/admin/experiments", as: c.owner, want: 200})
	experiment.want, experiment.body = 409, obj{"status": "running", "variants": list{obj{"key": "a", "weight": 40}, obj{"key": "b", "weight": 60}}}
	c.call(experiment)
	experiment.want, experiment.body = 400, obj{"status": "running", "variants": list{}}
	c.call(experiment)
	require.Equal(c.t, "running", c.db.Str(`SELECT metadata->>'status' FROM audit_logs WHERE path LIKE '%/admin/experiments/checkout-cta' AND status = 200 AND user_agent = $1`, "contract-"+c.run), "staff changes are audited")
}

// platformOperations covers what only a platform administrator may use:
// webhooks, the job queue and the audit log.
func (c *contract) platformOperations() {
	endpoint := obj{"name": "ERP", "url": "https://erp.example.test/hook", "secret": "s3cret", "active": true, "topics": list{"order.paid"}}
	hook := c.call(request{op: "POST /api/v1/admin/webhooks", as: c.platform, want: 201, body: endpoint}).str("id")
	c.call(request{op: "POST /api/v1/admin/webhooks", as: c.platform, want: 400, body: obj{"name": ""}})
	c.call(request{op: "GET /api/v1/admin/webhooks", as: c.platform, want: 200})
	c.call(request{op: "GET /api/v1/admin/webhooks", as: c.owner, want: 403})
	c.call(request{op: "PUT /api/v1/admin/webhooks/{id}", path: []string{hook}, as: c.platform, want: 200, body: endpoint})
	c.call(request{op: "PUT /api/v1/admin/webhooks/{id}", path: []string{unknownID}, as: c.platform, want: 404, body: endpoint})
	event := c.db.Str(`INSERT INTO domain_events(topic, aggregate_id, payload, tenant_id) VALUES ('order.paid', $1, '{}', $2) RETURNING id::text`, unknownID, c.tenant)
	delivery := c.db.Str(`INSERT INTO webhook_deliveries(endpoint_id, event_id, status, attempt, max_attempt) VALUES ($1, $2, 'FAILED', 1, 3) RETURNING id::text`, hook, event)
	c.call(request{op: "GET /api/v1/admin/webhook-deliveries", query: "endpointId=" + hook, as: c.platform, want: 200})
	c.call(request{op: "POST /api/v1/admin/webhook-deliveries/{id}/replay", path: []string{delivery}, as: c.platform, want: 200})
	c.call(request{op: "POST /api/v1/admin/webhook-deliveries/{id}/replay", path: []string{unknownID}, as: c.platform, want: 404})
	c.call(request{op: "DELETE /api/v1/admin/webhooks/{id}", path: []string{hook}, as: c.platform, want: 204})
	c.call(request{op: "DELETE /api/v1/admin/webhooks/{id}", path: []string{hook}, as: c.platform, want: 404})

	kind := "contract-" + c.run
	dead := c.db.Str(`INSERT INTO queue_dlq(kind, idem_key, payload, attempts, last_error)
		VALUES ($1::text, 'key', convert_to(json_build_object('kind', $1::text, 'payload', json_build_object('a', 1), 'key', 'key', 'attempt', 1, 'max', 3)::text, 'UTF8'), 1, 'boom') RETURNING id::text`, kind)
	c.call(request{op: "GET /api/v1/admin/queue/dlq", query: "kind=" + url.QueryEscape(kind), as: c.platform, want: 200})
	c.call(request{op: "GET /api/v1/admin/queue/stats", query: "kind=" + url.QueryEscape(kind), as: c.platform, want: 200})
	c.call(request{op: "GET /api/v1/admin/queue/stats", as: c.platform, want: 400})
	c.call(request{op: "POST /api/v1/admin/queue/dlq/replay", as: c.platform, want: 200, body: obj{"ids": list{dead, unknownID}}})
	c.call(request{op: "POST /api/v1/admin/queue/dlq/replay", as: c.platform, want: 400, body: obj{}})

	c.call(request{op: "GET /api/v1/admin/audit-logs", as: c.platform, want: 200})
	c.call(request{op: "GET /api/v1/admin/audit-logs", query: "userId=x", as: c.platform, want: 400})
}
