// Package search implements saved searches with alerts, search suggestions,
// trending searches and a customer's recent searches. The product search itself is
// GET /products (internal/catalog).
package search

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

const (
	minQueryLen = 2
	// maxSaved is the most searches one customer can save in a store.
	maxSaved = 50
	// popularWindow is how long a query counts, and how long its rows are kept.
	popularWindow = 30 * 24 * time.Hour
	// historyWindow is how long a customer's own recent searches are kept.
	historyWindow = 180 * 24 * time.Hour
	// minVisitors keeps a query private until several different visitors made it.
	minVisitors = 3
)

type Service struct {
	Q *dbgen.Queries
	// VisitorKey keys the hash that tells visitors of a query apart.
	VisitorKey []byte
	// Consent tells whether a customer agreed to be counted.
	Consent func(ctx context.Context, user pgtype.UUID) (bool, error)
	// TrendingFor is how long a list of trending searches is shown before it is made
	// again: it adds up all searches of a month.
	TrendingFor time.Duration

	mu       sync.Mutex
	trending map[pgtype.UUID]trendingList
}

type trendingList struct {
	at   time.Time
	list []Suggestion
}

// SavedSearch is the API shape of a saved search.
type SavedSearch struct {
	ID           pgtype.UUID     `json:"id"`
	Name         string          `json:"name"`
	Filters      json.RawMessage `json:"filters"`
	CreatedAt    time.Time       `json:"createdAt"`
	LastUsedAt   time.Time       `json:"lastUsedAt"`
	AlertEnabled bool            `json:"alertEnabled"`
}

func savedFrom(row dbgen.SavedSearch) SavedSearch {
	return SavedSearch{
		ID: row.ID, Name: row.Name, Filters: row.Filters, CreatedAt: row.CreatedAt.Time.UTC(),
		LastUsedAt: row.LastUsedAt.Time.UTC(), AlertEnabled: row.AlertEnabled,
	}
}

// Suggestion is one entry of the search box. Value is the query text, or the slug
// of the product, category or brand.
type Suggestion struct {
	Type  string `json:"type"`
	Value string `json:"value"`
	Label string `json:"label"`
	Count *int64 `json:"count,omitempty"`
	Image string `json:"image,omitempty"`
}

func querySuggestion(query string, count *int64) Suggestion {
	return Suggestion{Type: "query", Value: query, Label: query, Count: count}
}

func (s *Service) ListSaved(ctx context.Context, tenantID, userID pgtype.UUID) ([]SavedSearch, error) {
	rows, err := s.Q.ListSavedSearches(ctx, dbgen.ListSavedSearchesParams{UserID: userID, TenantID: tenantID})
	if err != nil {
		return nil, fmt.Errorf("list saved searches: %w", err)
	}
	out := make([]SavedSearch, 0, len(rows))
	for _, row := range rows {
		out = append(out, savedFrom(row))
	}
	return out, nil
}

func (s *Service) Save(ctx context.Context, tenantID, userID pgtype.UUID, name string, filters json.RawMessage, alert bool) (SavedSearch, error) {
	parsed, err := parseFilters(filters)
	if err == nil && alert {
		err = parsed.canAlert()
	}
	if err != nil {
		return SavedSearch{}, err
	}
	row, err := s.Q.CreateSavedSearch(ctx, dbgen.CreateSavedSearchParams{
		TenantID: tenantID, UserID: userID, Name: name, Filters: filters, AlertEnabled: alert, MaxPerUser: maxSaved,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return SavedSearch{}, &common.AppError{
			HTTPStatus: http.StatusConflict, Code: "LIMIT_REACHED", Message: "too many saved searches", Details: map[string]any{"limit": maxSaved},
		}
	}
	if err != nil {
		return SavedSearch{}, fmt.Errorf("save search: %w", err)
	}
	return savedFrom(row), nil
}

func (s *Service) DeleteSaved(ctx context.Context, tenantID, userID, id pgtype.UUID) error {
	n, err := s.Q.DeleteSavedSearch(ctx, dbgen.DeleteSavedSearchParams{ID: id, UserID: userID, TenantID: tenantID})
	if err != nil {
		return fmt.Errorf("delete saved search: %w", err)
	}
	if n == 0 {
		return common.ErrNotFound("saved search not found")
	}
	return nil
}

func (s *Service) SetAlert(ctx context.Context, tenantID, userID, id pgtype.UUID, enabled bool) (SavedSearch, error) {
	if enabled {
		raw, err := s.Q.GetSavedSearchFilters(ctx, dbgen.GetSavedSearchFiltersParams{ID: id, UserID: userID, TenantID: tenantID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return SavedSearch{}, fmt.Errorf("load saved search: %w", err)
		}
		if filters, parseErr := parseFilters(raw); err == nil && parseErr == nil {
			if err := filters.canAlert(); err != nil {
				return SavedSearch{}, err
			}
		}
	}
	row, err := s.Q.SetSavedSearchAlert(ctx, dbgen.SetSavedSearchAlertParams{Enabled: enabled, ID: id, UserID: userID, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		return SavedSearch{}, common.ErrNotFound("saved search not found")
	}
	if err != nil {
		return SavedSearch{}, fmt.Errorf("set saved search alert: %w", err)
	}
	return savedFrom(row), nil
}

// Record remembers a search a visitor made: in the customer's own history, and,
// when it matches a product, towards the popular queries. visitor tells visitors
// apart (the user id or the client address) and is stored only as a keyed hash.
func (s *Service) Record(ctx context.Context, tenantID, userID pgtype.UUID, query, visitor string) error {
	q := normaliseQuery(query)
	if q == "" {
		return nil
	}
	if userID.Valid {
		if err := s.Q.RecordSearchHistory(ctx, dbgen.RecordSearchHistoryParams{TenantID: tenantID, UserID: userID, Query: q}); err != nil {
			return fmt.Errorf("record search history: %w", err)
		}
	}
	if q = wordsOf(q); q == "" || visitor == "" {
		return nil
	}
	found, err := s.Q.QueryMatchesProduct(ctx, dbgen.QueryMatchesProductParams{TenantID: tenantID, Q: q})
	if err != nil {
		return fmt.Errorf("match search query: %w", err)
	}
	if !found {
		return nil
	}
	mac := hmac.New(sha256.New, s.VisitorKey)
	_, _ = mac.Write(append(tenantID.Bytes[:], visitor...))
	if err := s.Q.RecordSearchQuery(ctx, dbgen.RecordSearchQueryParams{TenantID: tenantID, Query: q, Visitor: hex.EncodeToString(mac.Sum(nil)[:16])}); err != nil {
		return fmt.Errorf("record search query: %w", err)
	}
	return nil
}

// Recent returns the customer's own latest queries.
func (s *Service) Recent(ctx context.Context, tenantID, userID pgtype.UUID, limit int) ([]Suggestion, error) {
	rows, err := s.Q.ListSearchHistory(ctx, dbgen.ListSearchHistoryParams{UserID: userID, TenantID: tenantID, LimitValue: int32(limit)})
	if err != nil {
		return nil, fmt.Errorf("list search history: %w", err)
	}
	out := make([]Suggestion, 0, len(rows))
	for _, query := range rows {
		out = append(out, querySuggestion(query, nil))
	}
	return out, nil
}

func (s *Service) ClearRecent(ctx context.Context, tenantID, userID pgtype.UUID) error {
	return s.Q.ClearSearchHistory(ctx, dbgen.ClearSearchHistoryParams{UserID: userID, TenantID: tenantID})
}

// Trending returns the queries most visitors made in the last 30 days.
func (s *Service) Trending(ctx context.Context, tenantID pgtype.UUID, limit int) ([]Suggestion, error) {
	s.mu.Lock()
	known := s.trending[tenantID]
	fresh := time.Since(known.at) < s.TrendingFor
	if !fresh && known.list != nil {
		// One request looks again, the others go on with what is known.
		s.trending[tenantID] = trendingList{at: time.Now(), list: known.list}
	}
	s.mu.Unlock()
	if !fresh {
		list, err := s.popular(ctx, tenantID, "", maxLimit)
		if err != nil {
			return nil, err
		}
		known.list = list
		if s.TrendingFor > 0 && len(list) > 0 { // an unknown store has none
			s.mu.Lock()
			if s.trending == nil {
				s.trending = map[pgtype.UUID]trendingList{}
			}
			s.trending[tenantID] = trendingList{at: time.Now(), list: list}
			s.mu.Unlock()
		}
	}
	return known.list[:min(limit, len(known.list))], nil
}

func (s *Service) popular(ctx context.Context, tenantID pgtype.UUID, prefix string, limit int) ([]Suggestion, error) {
	rows, err := s.Q.ListPopularQueries(ctx, dbgen.ListPopularQueriesParams{
		TenantID: tenantID, LikePrefix: escapeLike(prefix) + "%",
		Since:       pgtype.Timestamptz{Time: time.Now().Add(-popularWindow), Valid: true},
		MinVisitors: minVisitors, LimitValue: int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("list popular queries: %w", err)
	}
	out := make([]Suggestion, 0, len(rows))
	for _, row := range rows {
		out = append(out, querySuggestion(row.Query, &row.Searches))
	}
	return out, nil
}

// Suggest completes what a visitor typed: popular queries first, then matching
// categories, brands and products.
func (s *Service) Suggest(ctx context.Context, tenantID pgtype.UUID, text string, limit int) ([]Suggestion, error) {
	q := normaliseQuery(text)
	if q == "" {
		return []Suggestion{}, nil
	}
	// Products fill what the other groups leave, and always get half the room.
	group := max(1, limit/6)
	out := []Suggestion{}
	if words := wordsOf(q); words != "" {
		var err error
		if out, err = s.popular(ctx, tenantID, words, group); err != nil {
			return nil, err
		}
	}
	prefix := escapeLike(q) + "%"
	pattern := "%" + prefix
	categories, err := s.Q.SuggestCategories(ctx, dbgen.SuggestCategoriesParams{TenantID: tenantID, LikePattern: pattern, LimitValue: int32(group)})
	if err != nil {
		return nil, fmt.Errorf("suggest categories: %w", err)
	}
	for _, c := range categories {
		out = append(out, Suggestion{Type: "category", Value: c.Slug, Label: c.Name, Count: &c.Products})
	}
	brands, err := s.Q.SuggestBrands(ctx, dbgen.SuggestBrandsParams{TenantID: tenantID, LikePattern: pattern, LimitValue: int32(group)})
	if err != nil {
		return nil, fmt.Errorf("suggest brands: %w", err)
	}
	for _, b := range brands {
		out = append(out, Suggestion{Type: "brand", Value: b.Slug, Label: b.Name, Count: &b.Products})
	}
	if len(out) >= limit {
		return out[:limit], nil
	}
	products, err := s.Q.SuggestProducts(ctx, dbgen.SuggestProductsParams{TenantID: tenantID, LikePattern: pattern, LikePrefix: prefix, LimitValue: int32(limit - len(out))})
	if err != nil {
		return nil, fmt.Errorf("suggest products: %w", err)
	}
	for _, p := range products {
		out = append(out, Suggestion{Type: "product", Value: p.Slug, Label: p.Title, Image: p.Thumbnail})
	}
	return out, nil
}
