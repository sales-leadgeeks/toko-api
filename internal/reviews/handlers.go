package reviews

import (
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/media"
	"github.com/noah-isme/backend-toko/internal/security"
)

const (
	defaultLimit  = 10
	maxLimit      = 100
	maxPage       = 100_000
	maxCommentLen = 2000
	maxPhotos     = 5
)

var sorts = []string{"recent", "rating", "helpful"}

type Handler struct {
	Svc *Service
	// PhotoLimit, when set, counts a review with photos, or refuses it.
	PhotoLimit func(w http.ResponseWriter, r *http.Request) error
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

// Create handles POST /products/{id}/reviews: JSON, or multipart/form-data when
// there are photos.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	user, scope, err := h.userScope(r)
	var req createRequest
	if err == nil && isForm(r) {
		err = h.Svc.CanReview(r.Context(), scope, user)
	}
	if err == nil {
		err = req.read(r, h.Svc.Media, func() error {
			if h.PhotoLimit == nil {
				return nil
			}
			return h.PhotoLimit(w, r)
		})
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
	review, err := h.Svc.Create(r.Context(), scope, user, req.Rating, req.Comment, req.photos)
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

type createRequest struct {
	Rating  int32  `json:"rating"`
	Comment string `json:"comment"`
	photos  [][]byte
}

// BodyLimit lets a review with photos pass the smaller general body limit.
func BodyLimit() security.BodyLimitOverride {
	return security.BodyLimitOverride{Method: http.MethodPost, Path: "/api/v1/products/{id}/reviews", Max: maxPhotos*media.MaxFileBytes + 1<<20}
}

func isForm(r *http.Request) bool {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return kind == "multipart/form-data"
}

// read reads the photos only when files can store them, and only after limit agreed. It
// stops at the first that is no photo: they stay in memory until the review is stored.
func (c *createRequest) read(r *http.Request, files *media.Service, limit func() error) error {
	if !isForm(r) {
		r.Body = http.MaxBytesReader(nil, r.Body, 1<<20) // the route's own limit is for photos
		return common.DecodeJSON(r, c)
	}
	tooLarge := common.NewAppError("PAYLOAD_TOO_LARGE", "a photo must be at most 5 MB", http.StatusRequestEntityTooLarge, nil)
	parts, err := r.MultipartReader()
	for err == nil {
		var part *multipart.Part
		if part, err = parts.NextPart(); err != nil {
			break
		}
		if part.FormName() == "photos" && files == nil {
			_, err := files.Upload(r.Context(), "", nil) // the error for switched-off uploads
			return err
		}
		if part.FormName() == "photos" && len(c.photos) == 0 {
			if err := limit(); err != nil {
				return err
			}
		}
		var content []byte
		if content, err = io.ReadAll(io.LimitReader(part, media.MaxFileBytes+1)); err != nil {
			break
		}
		switch {
		case len(content) > media.MaxFileBytes:
			return tooLarge
		case part.FormName() == "rating":
			rating, _ := strconv.ParseInt(string(content), 10, 32) // not a number: refused like 0
			c.Rating = int32(rating)
		case part.FormName() == "comment":
			c.Comment = string(content)
		case part.FormName() == "photos" && len(c.photos) == maxPhotos:
			return common.ErrValidation("photos", "a review can have at most 5 photos")
		case part.FormName() == "photos":
			if err := files.Check(content); err != nil {
				return err
			}
			c.photos = append(c.photos, content)
		}
	}
	var overLimit *http.MaxBytesError
	switch {
	case errors.Is(err, io.EOF):
		return nil
	case errors.As(err, &overLimit):
		return tooLarge
	default:
		return common.NewAppError("INVALID_BODY", "invalid request body", http.StatusBadRequest, nil)
	}
}
