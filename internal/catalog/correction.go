package catalog

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// searchTermsBatch is how many products RefreshSearchTerms writes at a time.
const searchTermsBatch = 500

// RefreshSearchTerms gives products saved by an earlier release their current search
// text. It costs one short query once there is nothing left to do.
func RefreshSearchTerms(ctx context.Context, q *dbgen.Queries) error {
	for {
		written, err := q.RefreshProductSearchTerms(ctx, searchTermsBatch)
		if err != nil {
			return fmt.Errorf("refresh product search terms: %w", err)
		}
		if written < searchTermsBatch {
			return nil
		}
	}
}

// correctQuery replaces the words of a query that only matched loosely with the
// closest words of the products it found, best match first. It returns "" when no
// word changes.
func correctQuery(query string, found []ProductListItem) string {
	var known []string
	seen := map[string]bool{}
	for _, item := range found {
		for _, text := range []*string{&item.Title, item.BrandName, item.CategoryName} {
			if text == nil {
				continue
			}
			for _, word := range words(*text) {
				if !seen[word] {
					seen[word], known = true, append(known, word)
				}
			}
		}
	}
	corrected, changed := words(query), false
	for i, word := range corrected {
		if seen[word] || len([]rune(word)) < 4 || strings.ContainsFunc(word, unicode.IsDigit) {
			continue // known, or too short or too exact (a size, a model) to guess
		}
		best, bestDistance := "", len([]rune(word))/4+1 // at most one letter in four may differ
		for _, candidate := range known {
			if d := editDistance(word, candidate); d < bestDistance {
				best, bestDistance = candidate, d
			}
		}
		if best != "" {
			corrected[i], changed = best, true
		}
	}
	if !changed {
		return ""
	}
	return strings.Join(corrected, " ")
}

func words(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// editDistance counts the letters to add, drop or change (Levenshtein).
func editDistance(a, b string) int {
	from, to := []rune(a), []rune(b)
	row := make([]int, len(to)+1)
	for j := range row {
		row[j] = j
	}
	for i := range from {
		previous := row[0]
		row[0] = i + 1
		for j := range to {
			cost := previous
			if from[i] != to[j] {
				cost++
			}
			previous = row[j+1]
			row[j+1] = min(cost, row[j+1]+1, row[j]+1)
		}
	}
	return row[len(to)]
}
