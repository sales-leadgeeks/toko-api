package catalog

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCorrectQuery(t *testing.T) {
	brand := "Adira"
	found := []ProductListItem{{Title: "Sepatu Lari Pria 42", BrandName: &brand}, {Title: "Sepeda Lipat"}}
	for query, want := range map[string]string{
		"spatu":         "sepatu",
		"Spatu  LARI":   "sepatu lari",
		"sepatu adiraa": "sepatu adira",
		"sepatu lari":   "", // nothing to correct
		"sepatu zzzzzz": "", // nothing close
		"sepatu xq":     "",
		"lipt sepda":    "lipat sepeda",
		"pria 43":       "", // a size is not a spelling mistake
		"--":            "",
	} {
		require.Equal(t, want, correctQuery(query, found), query)
	}
	require.Empty(t, correctQuery("spatu", nil))
}

func TestEditDistance(t *testing.T) {
	for pair, want := range map[[2]string]int{{"", ""}: 0, {"abc", ""}: 3, {"", "é"}: 1, {"spatu", "sepatu"}: 1, {"kitten", "sitting"}: 3} {
		require.Equal(t, want, editDistance(pair[0], pair[1]), pair)
		require.Equal(t, want, editDistance(pair[1], pair[0]), pair)
	}
}
