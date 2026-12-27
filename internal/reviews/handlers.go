package reviews

import (
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/common"
)

const (
	defaultLimit  = 10
	maxLimit      = 100
	maxPage       = 100_000
	maxCommentLen = 2000
)

var sorts = []string{"recent", "rating", "helpful"}

type Handler struct {
	Svc *Service
}

// List is public. With a valid token, my_vote holds the viewer's vote.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	scope, err := h.scope(r)
	if err != nil {
		common.WriteError(w, r, err, "list reviews")
		return
	}
	sort := r.URL.Query().Get("sort")
	if !slices.Contains(sorts, sort) {
		sort = "recent"
	}
	page, limit := common.ParsePagination(r, defaultLimit)
	viewer, _ := common.UserUUID(r)
	reviews, err := h.Svc.List(r.Context(), scope, viewer, sort, min(page, maxPage), min(limit, maxLimit))
	if err != nil {
		common.WriteError(w, r, err, "list reviews")
		return
	}
	common.JSON(w, http.StatusOK, reviews)
}

func (h *Handler) Stats(w http.ResponseWriter, r *http.Request) {
	scope, err := h.scope(r)
	if err != nil {
		common.WriteError(w, r, err, "load review statistics")
		return
	}
	stats, err := h.Svc.Stats(r.Context(), scope)
	if err != nil {
		common.WriteError(w, r, err, "load review statistics")
		return
	}
	common.JSON(w, http.StatusOK, stats)
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	user, scope, err := h.userScope(r)
	var req struct {
		Rating  int32  `json:"rating"`
		Comment string `json:"comment"`
	}
	if err == nil {
		err = common.DecodeJSON(r, &req)
	}
	req.Comment = strings.TrimSpace(req.Comment)
	switch {
	case err != nil:
	case req.Rating < 1 || req.Rating > 5:
		err = common.ErrValidation("rating", "rating must be between 1 and 5")
	case utf8.RuneCountInString(req.Comment) > maxCommentLen:
		err = common.ErrValidation("comment", "comment is too long")
	}
	if err != nil {
		common.WriteError(w, r, err, "create review")
		return
	}
	review, err := h.Svc.Create(r.Context(), scope, user, req.Rating, req.Comment)
	if err != nil {
		common.WriteError(w, r, err, "create review")
		return
	}
	common.JSON(w, http.StatusCreated, review)
}

func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	user, scope, err := h.userScope(r)
	if err == nil {
		err = h.Svc.Delete(r.Context(), scope, user)
	}
	if err != nil {
		common.WriteError(w, r, err, "delete review")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Vote handles POST /reviews/{id}/vote.
func (h *Handler) Vote(w http.ResponseWriter, r *http.Request) {
	count, up, err := h.vote(r)
	if err != nil {
		common.WriteError(w, r, err, "vote on review")
		return
	}
	common.JSON(w, http.StatusOK, common.VoteResult{HelpfulCount: count, MyVote: common.VoteValue(up)})
}

func (h *Handler) vote(r *http.Request) (int32, bool, error) {
	user, ok := common.UserUUID(r)
	if !ok {
		return 0, false, common.ErrUnauthorized()
	}
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		return 0, false, common.ErrMissingTenant()
	}
	reviewID, ok := common.ParseUUID(chi.URLParam(r, "id"))
	if !ok {
		return 0, false, common.ErrNotFound("review not found")
	}
	var req common.VoteRequest
	if err := common.DecodeJSON(r, &req); err != nil {
		return 0, false, err
	}
	up, err := req.Up("dir")
	if err != nil {
		return 0, false, err
	}
	count, err := h.Svc.Vote(r.Context(), tenantID, reviewID, user, up)
	return count, up, err
}

func (h *Handler) userScope(r *http.Request) (pgtype.UUID, Scope, error) {
	user, ok := common.UserUUID(r)
	if !ok {
		return user, Scope{}, common.ErrUnauthorized()
	}
	scope, err := h.scope(r)
	return user, scope, err
}

func (h *Handler) scope(r *http.Request) (Scope, error) {
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		return Scope{}, common.ErrMissingTenant()
	}
	productID, err := catalog.PublishedProductID(r.Context(), h.Svc.Q, tenantID, chi.URLParam(r, "id"))
	return Scope{TenantID: tenantID, ProductID: productID}, err
}
