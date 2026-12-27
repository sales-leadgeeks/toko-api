package qa

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/audit"
	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

const (
	defaultLimit = 10
	maxLimit     = 50
	maxPage      = 100_000
)

var sorts = []string{"recent", "popular", "unanswered"}

type Handler struct {
	Svc *Service
}

// List is public. With a valid token, my_vote holds the viewer's vote.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	scope, err := h.scope(r)
	if err != nil {
		common.WriteError(w, r, err, "list questions")
		return
	}
	sort := r.URL.Query().Get("sort")
	if !slices.Contains(sorts, sort) {
		sort = "recent"
	}
	page, limit := common.ParsePagination(r, defaultLimit)
	page, limit = min(page, maxPage), min(limit, maxLimit)
	viewer, _ := common.UserUUID(r)
	questions, total, err := h.Svc.List(r.Context(), scope, viewer, sort, page, limit)
	if err != nil {
		common.WriteError(w, r, err, "list questions")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{
		"data": questions,
		"meta": map[string]any{
			"page": page, "limit": limit, "total": total,
			"total_pages": (total + int64(limit) - 1) / int64(limit),
		},
	})
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Question string `json:"question"`
	}
	scope, user, err := h.request(r, &req)
	if err == nil {
		req.Question, err = text("question", req.Question, 10, 500)
	}
	if err != nil {
		common.WriteError(w, r, err, "create question")
		return
	}
	question, err := h.Svc.Create(r.Context(), scope, user, req.Question)
	if err != nil {
		common.WriteError(w, r, err, "create question")
		return
	}
	common.JSON(w, http.StatusCreated, question)
}

// Answer must be mounted behind a staff permission.
func (h *Handler) Answer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Answer string `json:"answer"`
	}
	scope, user, err := h.request(r, &req)
	if err == nil {
		req.Answer, err = text("answer", req.Answer, 10, 1000)
	}
	var id pgtype.UUID
	if err == nil {
		id, err = questionID(r)
	}
	if err != nil {
		common.WriteError(w, r, err, "answer question")
		return
	}
	question, err := h.Svc.Answer(r.Context(), scope, id, user, req.Answer)
	if err != nil {
		common.WriteError(w, r, err, "answer question")
		return
	}
	common.JSON(w, http.StatusOK, question)
}

func (h *Handler) Vote(w http.ResponseWriter, r *http.Request) {
	var req common.VoteRequest
	scope, user, err := h.request(r, &req)
	var up bool
	if err == nil {
		up, err = req.Up("direction")
	}
	var id pgtype.UUID
	if err == nil {
		id, err = questionID(r)
	}
	if err != nil {
		common.WriteError(w, r, err, "vote on question")
		return
	}
	count, err := h.Svc.Vote(r.Context(), scope, id, user, up)
	if err != nil {
		common.WriteError(w, r, err, "vote on question")
		return
	}
	common.JSON(w, http.StatusOK, common.VoteResult{HelpfulCount: count, MyVote: common.VoteValue(up)})
}

// request reads what every write needs: the product, the signed-in user and the
// body.
func (h *Handler) request(r *http.Request, body any) (Scope, pgtype.UUID, error) {
	user, ok := common.UserUUID(r)
	if !ok {
		return Scope{}, user, common.ErrUnauthorized()
	}
	scope, err := h.scope(r)
	if err != nil {
		return scope, user, err
	}
	return scope, user, common.DecodeJSON(r, body)
}

func (h *Handler) scope(r *http.Request) (Scope, error) {
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		return Scope{}, common.ErrMissingTenant()
	}
	productID, err := catalog.PublishedProductID(r.Context(), h.Svc.Q, tenantID, chi.URLParam(r, "id"))
	return Scope{TenantID: tenantID, ProductID: productID}, err
}

func questionID(r *http.Request) (pgtype.UUID, error) {
	id, ok := common.ParseUUID(chi.URLParam(r, "questionId"))
	if !ok {
		return id, common.ErrNotFound("question not found")
	}
	return id, nil
}

func text(field, value string, minLen, maxLen int) (string, error) {
	value = strings.TrimSpace(value)
	if n := utf8.RuneCountInString(value); n < minLen || n > maxLen {
		return "", common.ErrValidation(field, field+" has the wrong length")
	}
	return value, nil
}

// AdminDelete handles DELETE /admin/questions/{id}: staff take down a question that breaks
// the rules of the store, with its answer.
func (h *Handler) AdminDelete(w http.ResponseWriter, r *http.Request) {
	tenantID, _ := common.TenantUUID(r)
	id, _ := common.ParseUUID(chi.URLParam(r, "id"))
	product, err := h.Svc.Q.AdminDeleteQuestion(r.Context(), dbgen.AdminDeleteQuestionParams{ID: id, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		err = common.ErrNotFound("question not found")
	}
	if err != nil {
		common.WriteError(w, r, err, "delete the question")
		return
	}
	audit.Annotate(r.Context(), "productId", product.String())
	w.WriteHeader(http.StatusNoContent)
}
