package loyalty

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/audit"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// GetProgram handles GET /loyalty/program: what shoppers may know of the rules.
func (h *Handler) GetProgram(w http.ResponseWriter, r *http.Request) {
	view, err := h.publicProgram(r)
	if err == nil && w.Header().Get("Cache-Control") == "" { // no-store for a signed-in caller
		w.Header().Set("Cache-Control", "public, max-age=60")
	}
	w.Header().Add("Vary", "X-Tenant-ID")
	respond(w, r, view, err, "read loyalty program")
}

// GetReferral handles GET /loyalty/referral: the customer's code, created on first
// use, and how their referrals are doing.
func (h *Handler) GetReferral(w http.ResponseWriter, r *http.Request) {
	view, err := h.referral(r)
	respond(w, r, view, err, "read referral")
}

// AdminGetProgram handles GET /admin/loyalty/program.
func (h *Handler) AdminGetProgram(w http.ResponseWriter, r *http.Request) {
	view, err := h.adminProgram(r)
	respond(w, r, view, err, "read loyalty program")
}

// AdminSaveProgram handles PUT /admin/loyalty/program. It replaces the rules; a
// request without referral keeps the referral rules.
func (h *Handler) AdminSaveProgram(w http.ResponseWriter, r *http.Request) {
	view, err := h.replaceProgram(r)
	respond(w, r, view, err, "save loyalty program")
}

func respond(w http.ResponseWriter, r *http.Request, data map[string]any, err error, action string) {
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": data})
}

// errFeatureOff is the answer of features.Require, for what only the handler knows:
// that the caller has the permission, or the rules of the store.
func errFeatureOff() error {
	return common.NewAppError("FEATURE_DISABLED", "this feature is not available", http.StatusNotFound, nil)
}

func (h *Handler) publicProgram(r *http.Request) (map[string]any, error) {
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		return nil, common.ErrMissingTenant()
	}
	p, _, err := h.Svc.program(r.Context(), tenantID)
	if err != nil {
		return nil, err
	}
	return h.Svc.programView(r.Context(), p)
}

// programStore is the store of a staff request, which must be one that can have a
// program.
func (h *Handler) programStore(r *http.Request) (pgtype.UUID, error) {
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		return tenantID, common.ErrMissingTenant()
	}
	if !h.Svc.Features.LoyaltyProgram {
		return tenantID, errFeatureOff()
	}
	allowed, err := h.Svc.mayRunProgram(r.Context(), tenantID)
	if err == nil && !allowed {
		err = errFeatureOff()
	}
	return tenantID, err
}

func (h *Handler) adminProgram(r *http.Request) (map[string]any, error) {
	tenantID, err := h.programStore(r)
	if err != nil {
		return nil, err
	}
	p, savedAt, err := h.Svc.program(r.Context(), tenantID)
	if err != nil {
		return nil, err
	}
	return h.Svc.adminProgramView(r.Context(), p, savedAt)
}

func (h *Handler) replaceProgram(r *http.Request) (map[string]any, error) {
	ctx := r.Context()
	tenantID, err := h.programStore(r)
	if err != nil {
		return nil, err
	}
	var req struct {
		Enabled  *bool     `json:"enabled"`
		Earning  Earning   `json:"earning"`
		Tiers    []Tier    `json:"tiers"`
		Referral *Referral `json:"referral"`
	}
	if err := common.DecodeJSON(r, &req); err != nil {
		return nil, err
	}
	if req.Enabled == nil {
		return nil, common.ErrValidation("enabled", "enabled is required")
	}
	before, _, err := h.Svc.program(ctx, tenantID)
	if errors.Is(err, errUnreadable) {
		before, err = defaultProgram(), nil // they can still be replaced
	}
	if err != nil {
		return nil, err
	}
	p := Program{Enabled: *req.Enabled, Earning: req.Earning, Tiers: req.Tiers, Referral: before.Referral}
	if req.Referral != nil {
		p.Referral = *req.Referral
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	saved, savedAt, err := h.Svc.saveProgram(ctx, tenantID, p)
	if err != nil {
		return nil, err
	}
	audit.Annotate(ctx, "tenantId", tenantID.String())
	audit.Annotate(ctx, "enabled", map[string]bool{"before": before.Enabled, "after": saved.Enabled})
	audit.Annotate(ctx, "before", before)
	audit.Annotate(ctx, "after", saved)
	return h.Svc.adminProgramView(ctx, saved, savedAt)
}

func (h *Handler) referral(r *http.Request) (map[string]any, error) {
	ctx := r.Context()
	userID, ok := common.UserUUID(r)
	if !ok {
		return nil, common.ErrUnauthorized()
	}
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		return nil, common.ErrMissingTenant()
	}
	p, _, err := h.Svc.program(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if !p.Enabled || !p.Referral.Enabled {
		return nil, errFeatureOff()
	}
	code, err := h.Svc.referralCode(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	counts, err := h.Svc.Q.CountReferrals(ctx, dbgen.CountReferralsParams{TenantID: tenantID, ReferrerID: userID})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"code": code, "url": h.Svc.StorefrontURL + "/register?ref=" + code,
		"rewardPoints": p.Referral.RewardPoints, "minOrderAmount": p.Referral.MinOrderAmount, "holdDays": p.Referral.HoldDays,
		"pending": counts.Pending, "rewarded": counts.Rewarded, "limit": p.Referral.Limit,
	}, nil
}

type rewardView struct {
	ID          pgtype.UUID `json:"id"`
	Name        string      `json:"name"`
	Description *string     `json:"description"`
	PointsCost  int32       `json:"pointsCost"`
}

func (s *Service) programView(ctx context.Context, p Program) (map[string]any, error) {
	active, err := s.GetActiveRewards(ctx)
	if err != nil {
		return nil, err
	}
	rewards := []rewardView{}
	for _, reward := range active {
		if reward.PointsCost < 0 {
			continue // cannot be redeemed
		}
		view := rewardView{ID: reward.ID, Name: reward.Name, PointsCost: reward.PointsCost}
		if reward.Description.Valid {
			view.Description = &reward.Description.String
		}
		rewards = append(rewards, view)
	}
	return map[string]any{"enabled": p.Enabled, "earning": p.Earning, "tiers": p.Tiers, "rewards": rewards}, nil
}

// adminProgramView adds what only staff see.
func (s *Service) adminProgramView(ctx context.Context, p Program, savedAt pgtype.Timestamptz) (map[string]any, error) {
	view, err := s.programView(ctx, p)
	if err != nil {
		return nil, err
	}
	view["referral"], view["updatedAt"] = p.Referral, savedAt
	return view, nil
}
