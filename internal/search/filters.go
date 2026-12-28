package search

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/noah-isme/backend-toko/internal/common"
)

const (
	maxNameLen     = 100
	maxFilterBytes = 4096
	maxQueryLen    = 200
	// openPriceMax is the top of the storefront's price slider: a range that ends
	// there has no upper bound.
	openPriceMax = 10_000_000
)

// Filters are the fields of the storefront's SearchFilters that alerts match on.
// Everything else is stored and returned untouched.
type Filters struct {
	Query       string     `json:"query"`
	Categories  []string   `json:"categories"`
	Brands      []string   `json:"brands"`
	PriceRange  *[2]*int64 `json:"priceRange"`
	InStockOnly bool       `json:"inStockOnly"`
}

// parseFilters checks that raw is a filter object of a sane size.
func parseFilters(raw json.RawMessage) (Filters, error) {
	var f Filters
	trimmed := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(trimmed, "{") || len(trimmed) > maxFilterBytes || json.Unmarshal(raw, &f) != nil {
		return f, common.ErrValidation("filters", "filters must be a search filter object")
	}
	if utf8.RuneCountInString(f.Query) > maxQueryLen {
		return f, common.ErrValidation("filters", "the search text is too long")
	}
	return f, nil
}

// canAlert refuses an alert that every new product would match.
func (f Filters) canAlert() error {
	low, high := f.prices()
	// Too short a text is no criterion for the alerts, and neither are words to leave out.
	words := slices.DeleteFunc(strings.Fields(normaliseQuery(f.Query)), func(word string) bool { return strings.HasPrefix(word, "-") })
	if len(words) == 0 && len(f.Categories) == 0 && len(f.Brands) == 0 && low == nil && high == nil {
		return common.ErrValidation("filters", "pilih kata kunci, kategori, merek, atau harga terlebih dahulu; tanpa itu setiap produk baru memberi notifikasi")
	}
	return nil
}

func (f Filters) prices() (minPrice, maxPrice *int64) {
	if f.PriceRange == nil {
		return nil, nil
	}
	if low := f.PriceRange[0]; low != nil && *low > 0 {
		minPrice = low
	}
	if high := f.PriceRange[1]; high != nil && *high < openPriceMax {
		maxPrice = high
	}
	return minPrice, maxPrice
}

// normaliseQuery makes the same search text equal: lower case, single spaces. It
// is empty for text that is too short or too long to be a useful query.
func normaliseQuery(query string) string {
	q := strings.ToLower(strings.Join(strings.Fields(query), " "))
	if n := utf8.RuneCountInString(q); n < minQueryLen || n > 100 {
		return ""
	}
	return q
}

// wordsOf leaves only the letters and digits of a normalised query. Popular queries are
// shown to everybody, and the text search ignores more than it seems to: tags, entities and
// punctuation could carry a message.
func wordsOf(query string) string {
	return normaliseQuery(strings.Join(strings.FieldsFunc(query, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	}), " "))
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// escapeLike makes text literal inside a LIKE pattern.
func escapeLike(text string) string { return likeEscaper.Replace(text) }
