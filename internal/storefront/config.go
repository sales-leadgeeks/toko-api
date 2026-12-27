// Package storefront tells the web shop how a store looks and which features are on.
package storefront

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/features"
)

var (
	colorPattern = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	phonePattern = regexp.MustCompile(`^\+?[0-9][0-9 ()-]{4,30}$`)
	emailPattern = regexp.MustCompile(`^[^\s@<>"]+@[^\s@<>"]+\.[^\s@<>"]+$`)
)

type rule struct {
	valid func(string) bool
	want  string
}

var (
	link  = rule{func(s string) bool { return len(s) <= 2048 && isHTTPS(s) }, "an https address"}
	phone = rule{phonePattern.MatchString, "a phone number"}
	color = rule{colorPattern.MatchString, "a colour such as #2563eb"}
	email = rule{func(s string) bool { return len(s) <= 254 && emailPattern.MatchString(s) }, "an email address"}
)

func text(limit int) rule {
	return rule{func(s string) bool { return utf8.RuneCountInString(s) <= limit }, "a shorter text"}
}

// sections are the settings the public may read, by settings key and field.
// Nothing else of tenant_settings leaves the admin API.
var sections = map[string]map[string]rule{
	"branding": {"logoUrl": link, "faviconUrl": link, "primaryColor": color, "tagline": text(160)},
	"contact":  {"email": email, "phone": phone, "whatsapp": phone, "address": text(500)},
	"social":   {"instagram": link, "facebook": link, "tiktok": link},
}

func isHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

// ValidateSetting checks a settings document staff want to save. Keys the
// storefront does not read are not checked here.
func ValidateSetting(key string, raw json.RawMessage) error {
	fields, ok := sections[key]
	if !ok {
		return nil
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return common.ErrValidation(key, key+" must be an object")
	}
	for name, value := range doc {
		rule, known := fields[name]
		if !known {
			return common.ErrValidation(key+"."+name, key+" has no field "+name)
		}
		var s *string
		if err := json.Unmarshal(value, &s); err != nil || (s != nil && strings.TrimSpace(*s) != "" && !rule.valid(strings.TrimSpace(*s))) {
			return common.ErrValidation(key+"."+name, key+"."+name+" must be "+rule.want)
		}
	}
	return nil
}

// section returns every field of a stored document. A missing or unusable value is
// null: settings saved before the rules existed may hold anything.
func section(key string, raw []byte) map[string]*string {
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	out := make(map[string]*string, len(sections[key]))
	for name, rule := range sections[key] {
		out[name] = nil
		if s, ok := doc[name].(string); ok {
			if s = strings.TrimSpace(s); s != "" && rule.valid(s) {
				out[name] = &s
			}
		}
	}
	return out
}

// Handler serves GET /storefront/config.
type Handler struct {
	Q        *dbgen.Queries
	Features features.Set
	Currency string
}

// Config answers with the look, the contacts and the features of the store.
func (h *Handler) Config(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		common.WriteError(w, r, common.ErrMissingTenant(), "read storefront configuration")
		return
	}
	store, err := h.Q.GetStorefrontTenant(r.Context(), tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = common.ErrNotFound("store not found")
	}
	if err != nil {
		common.WriteError(w, r, err, "load the store")
		return
	}
	rows, err := h.Q.ListTenantSettingsByKeys(r.Context(), dbgen.ListTenantSettingsByKeysParams{
		TenantID: tenantID, Keys: []string{"branding", "contact", "social", "storeName", "contactEmail", "contactPhone"},
	})
	if err != nil {
		common.WriteError(w, r, err, "load the store's settings")
		return
	}
	saved := map[string][]byte{}
	for _, row := range rows {
		saved[row.Key] = row.Value
	}
	contact := section("contact", saved["contact"])
	// The store settings page saves these three on their own; invoices show them too.
	for field, key := range map[string]string{"email": "contactEmail", "phone": "contactPhone"} {
		if contact[field] == nil {
			contact[field] = plain(saved[key], sections["contact"][field])
		}
	}
	name := store.Name
	if own := plain(saved["storeName"], text(200)); own != nil {
		name = *own
	}
	if w.Header().Get("Cache-Control") == "" { // no-store for a signed-in caller
		w.Header().Set("Cache-Control", "public, max-age=60")
	}
	w.Header().Add("Vary", "X-Tenant-ID")
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"tenant":   map[string]any{"id": tenantID.String(), "slug": store.Slug, "name": name},
		"branding": section("branding", saved["branding"]),
		"contact":  contact,
		"social":   section("social", saved["social"]),
		"locale":   map[string]any{"default": "id", "currency": h.Currency},
		"features": h.Features,
	}})
}

// plain reads a setting that is a single string.
func plain(raw []byte, rule rule) *string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	if s = strings.TrimSpace(s); s == "" || !rule.valid(s) {
		return nil
	}
	return &s
}
