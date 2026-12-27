// Package features holds the switches of optional features. Every switch is off by
// default; GET /storefront/config tells the storefront which are on.
package features

import (
	"net/http"

	"github.com/noah-isme/backend-toko/internal/common"
)

// Set says which features are on. The JSON names are the storefront's.
type Set struct {
	OrderEvents           bool `json:"orderEvents"`           // ORDER_EVENTS_ENABLED
	SupportChat           bool `json:"supportChat"`           // SUPPORT_CHAT_ENABLED
	RecommendationsV2     bool `json:"recommendationsV2"`     // RECOMMENDATIONS_V2_ENABLED
	Experiments           bool `json:"experiments"`           // EXPERIMENTS_ENABLED
	CartReminders         bool `json:"cartReminders"`         // CART_REMINDERS_ENABLED
	LoyaltyProgram        bool `json:"loyaltyProgram"`        // LOYALTY_PROGRAM_ENABLED
	Referrals             bool `json:"referrals"`             // REFERRALS_ENABLED, needs LoyaltyProgram
	Bundles               bool `json:"bundles"`               // BUNDLES_ENABLED
	QuantityPricing       bool `json:"quantityPricing"`       // QUANTITY_PRICING_ENABLED
	NewsletterDoubleOptIn bool `json:"newsletterDoubleOptIn"` // NEWSLETTER_DOUBLE_OPT_IN
	StaffTwoFactor        bool `json:"staffTwoFactor"`        // STAFF_2FA_ENABLED
	MediaUploads          bool `json:"mediaUploads"`          // MEDIA_STORAGE_ENABLED
}

// Require answers 404 FEATURE_DISABLED for the routes behind it while on is false.
func Require(on bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return Only(on, next.ServeHTTP) }
}

// Only is Require for one handler, for example inside a permission check.
func Only(on bool, h http.HandlerFunc) http.HandlerFunc {
	if on {
		return h
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		common.JSONError(w, http.StatusNotFound, "FEATURE_DISABLED", "this feature is not available", nil)
	}
}
