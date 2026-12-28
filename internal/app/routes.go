package app

import (
	"github.com/go-chi/chi/v5"

	"github.com/noah-isme/backend-toko/internal/admin"
	"github.com/noah-isme/backend-toko/internal/audit"
	"github.com/noah-isme/backend-toko/internal/features"
	"github.com/noah-isme/backend-toko/internal/rbac"
)

// member serves signed-in users who belong to the store.
func (w *wiring) member(v chi.Router) chi.Router { return v.With(w.authn.RequireAuth, w.membership) }

// visitor also serves guests, and reads the token when there is one.
func (w *wiring) visitor(v chi.Router) chi.Router { return v.With(w.authn.Authenticate) }

func (w *wiring) recordAudit(cfg audit.HTTPConfig) middleware {
	return audit.HTTPRecorder{Service: w.audit, OnError: func(err error) {
		if err != nil {
			w.Logger.Error().Err(err).Msg("record audit log")
		}
	}}.Middleware(cfg)
}

// storeRoutes are what anyone can see of a store.
func (w *wiring) storeRoutes(v chi.Router, h *handlers) {
	on := w.Config.Features
	member, visitor := w.member(v), w.visitor(v)

	v.Get("/storefront/config", h.Storefront.Config)
	v.Get("/categories", h.Products.Categories)
	v.Get("/brands", h.Products.Brands)
	v.Get("/products", h.Products.Products)
	v.Get("/products/{slug}", h.Products.ProductDetail)
	v.Get("/products/{slug}/related", h.Products.Related)
	v.Get("/vouchers", h.Vouchers.PublicList)
	v.Get("/flash-sales", h.Campaigns.Public)
	v.Route("/search", func(s chi.Router) {
		h.Search.MountPublic(s, w.authn.Authenticate)
		h.Search.MountCustomer(w.member(s), w.limits.saved)
	})
	v.Group(func(n chi.Router) {
		n.Use(w.limits.newsletter)
		n.Post("/newsletter/subscribe", h.Newsletter.Subscribe)
		n.Post("/newsletter/confirm", h.Newsletter.Confirm)
		n.Post("/newsletter/unsubscribe", h.Newsletter.Unsubscribe)
	})

	visitor.Get("/recommendations/personalized", h.Recommendations.Personalized)
	v.Get("/recommendations/trending", h.Recommendations.Trending)
	v.Get("/products/{id}/frequently-bought-together", h.Recommendations.FrequentlyBoughtTogether)
	v.Get("/products/{id}/also-viewed", h.Recommendations.CustomersAlsoViewed)
	v.With(features.Require(on.RecommendationsV2), w.authn.Authenticate, w.limits.productView).Post("/events/product-view", h.ProductViews.Record)
	v.Group(func(e chi.Router) {
		e.Use(features.Require(on.Experiments), w.authn.Authenticate)
		e.Get("/features", h.Experiments.Features)
		e.With(w.limits.exposure).Post("/experiments/{key}/exposure", h.Experiments.Expose)
	})

	visitor.Get("/products/{id}/reviews", h.Reviews.List)
	v.Get("/products/{id}/reviews/stats", h.Reviews.Stats)
	member.With(w.limits.writing).Post("/products/{id}/reviews", h.Reviews.Create)
	member.Delete("/products/{id}/reviews", h.Reviews.Delete)
	member.With(w.limits.vote).Post("/reviews/{id}/vote", h.Reviews.Vote)

	visitor.Get("/products/{id}/questions", h.Questions.List)
	member.With(w.limits.writing).Post("/products/{id}/questions", h.Questions.Create)
	member.Post("/products/{id}/questions/{questionId}/answer", rbac.RequireAny(h.Questions.Answer, rbac.PermSupportWrite, rbac.PermCatalogWrite))
	member.With(w.limits.vote).Post("/products/{id}/questions/{questionId}/vote", h.Questions.Vote)
}

// accountRoutes are the sign-in and what belongs to one customer.
func (w *wiring) accountRoutes(v chi.Router, h *handlers) {
	on := w.Config.Features
	v.Route("/auth", func(a chi.Router) {
		a.Use(w.recordAudit(audit.HTTPConfig{ResourceType: "auth"}))
		a.With(w.limits.register).Post("/register", h.Auth.Register)
		a.With(w.limits.signIn).Post("/login", h.Auth.Login)
		a.Post("/refresh", h.Auth.Refresh)
		a.Post("/logout", h.Auth.Logout)
		a.With(w.limits.login).Post("/password/forgot", h.Auth.Forgot)
		a.With(w.limits.login).Post("/password/reset", h.Auth.Reset)
		a.Post("/email/verify", h.Auth.VerifyEmail)
		a.With(w.limits.login).Post("/email/resend", h.Auth.ResendVerification)
		a.With(w.limits.login).Post("/2fa/verify", h.Auth.VerifyTwoFactor)

		member := w.member(a)
		member.Get("/me", h.Auth.Me)
		member.Get("/sessions", h.Auth.ListSessions)
		member.Post("/logout/all", h.Auth.LogoutAll)
		member.Get("/2fa", h.Auth.TwoFactorStatus)
		member.With(w.limits.login).Post("/2fa/setup", h.Auth.SetupTwoFactor)
		member.With(w.limits.login).Post("/2fa/enable", h.Auth.EnableTwoFactor)
		member.With(w.limits.login).Post("/2fa/recovery-codes", h.Auth.RenewRecoveryCodes)
		member.With(w.limits.login).Post("/2fa/disable", h.Auth.DisableTwoFactor)
	})

	member := w.member(v)
	// Not Route("/users/me"): it would collide with /users/me/addresses.
	member.Patch("/users/me", h.Auth.UpdateProfile)
	// Both are recorded: who took a copy of an account, and which accounts to
	// delete again after a backup is restored.
	account := member.With(w.recordAudit(audit.HTTPConfig{ResourceType: "account"}))
	account.With(w.limits.export).Get("/users/me/data-export", h.Privacy.Export)
	account.Delete("/users/me", h.Privacy.Delete)
	member.Get("/users/me/privacy", h.Privacy.Get)
	member.Put("/users/me/privacy", h.Privacy.Update)
	member.Route("/users/me/addresses", func(a chi.Router) {
		a.Get("/", h.Addresses.List)
		a.Post("/", h.Addresses.Create)
		a.Route("/{addressID}", func(child chi.Router) {
			child.Patch("/", h.Addresses.Update)
			child.Delete("/", h.Addresses.Delete)
		})
	})
	member.Get("/tenant", h.Platform.Tenant)
	stores := member
	if !w.Config.StoreSignup {
		stores = member.With(rbac.RequirePlatformAdmin(w.queries))
	}
	stores.Post("/onboarding", h.Platform.CreateTenant)

	member.Route("/favorites", func(f chi.Router) {
		f.Get("/", h.Favorites.List)
		f.Post("/", h.Favorites.Toggle)
		f.Get("/{id}", h.Favorites.Check)
	})
	member.Route("/alerts", func(al chi.Router) { // back in stock, price drop
		al.Get("/", h.Alerts.List)
		al.Post("/", h.Alerts.Subscribe)
		al.Delete("/{id}", h.Alerts.Unsubscribe)
	})
	member.Route("/push", func(p chi.Router) { h.Push.Mount(p, w.limits.pushTest) })
	member.Get("/notifications", h.Notifications.List)
	member.Get("/notifications/unread-count", h.Notifications.UnreadCount)
	member.Post("/notifications/read-all", h.Notifications.MarkAllRead)
	member.Post("/notifications/{id}/read", h.Notifications.MarkRead)

	v.Route("/loyalty", func(l chi.Router) {
		l.With(features.Require(on.LoyaltyProgram)).Get("/program", h.Loyalty.GetProgram)
		member := w.member(l)
		member.Get("/profile", h.Loyalty.GetProfile)
		member.Get("/transactions", h.Loyalty.GetTransactions)
		member.Post("/redeem", h.Loyalty.RedeemReward)
		member.With(features.Require(on.Referrals)).Get("/referral", h.Loyalty.GetReferral)
	})

	member.With(w.limits.writing).Post("/support/tickets", h.Support.Create)
	member.Get("/support/tickets", h.Support.List)
	member.Get("/support/tickets/{ticketId}/messages", h.Support.Messages)
	member.With(w.limits.writing).Post("/support/tickets/{ticketId}/messages", h.Support.Write)
	chat := member.With(features.Require(on.SupportChat))
	chat.Get("/support/tickets/{ticketId}/events", h.Support.Events)
	chat.Post("/support/tickets/{ticketId}/read", h.Support.Read)
}

// buyingRoutes lead from the cart to the delivered or returned order.
func (w *wiring) buyingRoutes(v chi.Router, h *handlers) {
	on := w.Config.Features
	member, once := w.member(v), w.idem.Middleware

	v.Route("/carts", func(c chi.Router) {
		// Guests use carts too, so a token is read when there is one: it
		// decides which customer's cart the request may use.
		c.Use(w.authn.Authenticate)
		c.Get("/", h.Carts.GetActive)
		c.Get("/{id}", h.Carts.Get)
		c.Group(func(g chi.Router) {
			g.Use(once)
			g.Post("/", h.Carts.Create)
			g.Post("/{id}/items", h.Carts.AddItem)
			g.Patch("/{id}/items/{itemId}", h.Carts.UpdateItem)
			g.Delete("/{id}/items/{itemId}", h.Carts.RemoveItem)
			g.Post("/{id}/bundles", features.Only(on.Bundles, h.Carts.AddBundle))
			g.Post("/{id}/apply-voucher", h.Carts.ApplyVoucher)
			g.Delete("/{id}/voucher", h.Carts.RemoveVoucher)
			g.With(w.limits.quote).Post("/{id}/quote/shipping", h.Carts.QuoteShipping)
			g.Post("/{id}/quote/tax", h.Carts.QuoteTax)
		})
		w.member(c).With(once).Post("/merge", h.Carts.Merge)
	})

	// Without once: checkout keeps the Idempotency-Key on the order itself.
	// Both ask the courier service for the rate.
	member.With(w.limits.orders, w.limits.quote).Post("/checkout", h.Checkout.Checkout)
	member.With(w.limits.quote, once).Post("/checkout/draft", h.Checkout.CreateDraft)

	member.Get("/orders", h.CustomerOrders.List)
	member.Get("/orders/{orderId}", h.CustomerOrders.Get)
	member.With(features.Require(on.OrderEvents)).Get("/orders/{orderId}/events", h.OrderEvents.Events)
	member.Get("/orders/{orderId}/shipment", h.Shipping.GetByOrder)
	member.Get("/orders/{orderId}/invoice", h.Invoices.UserInvoice)
	member.With(once).Post("/orders/{orderId}/cancel", h.CustomerOrders.Cancel)
	member.With(once).Post("/orders/{orderId}/returns", h.Platform.ReturnCreate)
	member.Get("/returns", h.Platform.ReturnList)
	member.Get("/returns/{returnId}", h.Platform.ReturnGet)

	member.With(once).Post("/payments/intent", h.PaymentIntents.Intent)
	member.Get("/payments/{orderId}/status", h.PaymentIntents.Status)
	member.Get("/payments/{orderId}/instructions", h.PaymentIntents.Instructions)
	member.With(w.limits.proofs).Post("/payments/{orderId}/proof", h.Proofs.Upload)
}

// callbackRoutes are called by payment providers and couriers. The handlers check their
// secret or signature.
func (w *wiring) callbackRoutes(r chi.Router, h *handlers) {
	r.Post("/api/v1/webhooks/shipping/{courier}", h.ShippingWebhook.Handle)
	r.Post("/api/v1/webhooks/payment/{provider}", h.Payments.Handle)
}

func (w *wiring) adminDeps(h *handlers) adminDeps {
	return adminDeps{
		RequireAuth:    w.authn.RequireAuth,
		Membership:     w.membership,
		PlatformAdmin:  rbac.RequirePlatformAdmin(w.queries),
		Audit:          w.recordAudit(audit.HTTPConfig{ResourceType: "admin"}),
		AnalyticsAudit: w.recordAudit(audit.HTTPConfig{ResourceType: "analytics"}),
		Idempotency:    w.idem.Middleware,
		// The carrier lets the route's own audit entry carry the tenant,
		// order and amount (audit_logs has no tenant_id column).
		MarkRefundedAudit: chi.Chain(admin.RefundAuditCarrier, w.recordAudit(audit.HTTPConfig{
			Action:          "payment.mark_refunded",
			ResourceType:    "payment",
			ResourceIDParam: "id",
			MetadataFunc:    admin.MarkRefundedAuditMetadata,
		})).Handler,
		Features: w.Config.Features,
		handlers: *h,
	}
}
