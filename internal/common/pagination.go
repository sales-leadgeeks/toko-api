package common

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
)

// Pagination holds pagination metadata for list responses.
type Pagination struct {
	Page       int `json:"page"`
	PerPage    int `json:"perPage"`
	TotalItems int `json:"totalItems"`
}

// ParsePagination extracts page and per-page parameters from query values.
func ParsePagination(r *http.Request, defaultPerPage int) (page, perPage int) {
	page = 1
	perPage = defaultPerPage
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 {
		page = min(p, maxPageNumber)
	}
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 {
		perPage = min(l, maxPageSize)
	}
	return
}

// Page is the part of a list a request asks for. All is set when it names neither
// page nor limit: lists that had no paging before then answer in full.
type Page struct {
	All           bool
	Number, Limit int
}

// Together they keep the offset inside an int4. Most lists allow fewer per page.
const (
	maxPageNumber = 1_000_000
	maxPageSize   = 1000
)

// OptionalPage reads page and limit (default 50, at most 200).
func OptionalPage(r *http.Request) Page {
	q := r.URL.Query()
	number, limit := ParsePagination(r, 50)
	return Page{All: !q.Has("page") && !q.Has("limit"), Number: min(number, maxPageNumber), Limit: min(limit, 200)}
}

// Bounds are the LIMIT, NULL for the whole list, and the OFFSET.
func (p Page) Bounds() (limit pgtype.Int4, offset int32) {
	if p.All {
		return limit, 0
	}
	return pgtype.Int4{Int32: int32(p.Limit), Valid: true}, int32((p.Number - 1) * p.Limit)
}

// Meta describes the page in the answer.
func (p Page) Meta(total int64) map[string]any {
	return map[string]any{"page": p.Number, "limit": p.Limit, "total": total}
}

// SearchText is the search parameter q for an ILIKE, NULL when it is empty.
func SearchText(r *http.Request) pgtype.Text {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	return pgtype.Text{String: likeEscaper.Replace(q), Valid: q != ""}
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
