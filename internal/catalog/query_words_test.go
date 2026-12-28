package catalog

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFirstWords(t *testing.T) {
	for q, want := range map[string]string{
		"":                       "",
		"sepatu lari":            "sepatu lari",
		"sepatu lari merah biru": "sepatu lari merah",
		`"di""ke""ya""no"`:       `"di""ke""ya""`,
		"t-shirt anak-anak":      "t-shirt anak-",
		"a\u302eb\u302ec\u302ed": "a\u302eb\u302ec\u302e", // Postgres ends a word at these
		"cafe\u0301 kopi":        "cafe\u0301 kopi",
	} {
		require.Equal(t, want, firstWords(q, 3), q)
	}
	require.Equal(t, 15, strings.Count(firstWords(strings.Repeat("a.", 100), maxQueryWords), "."+"a"))
}
