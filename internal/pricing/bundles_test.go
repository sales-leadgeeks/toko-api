package pricing

import (
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestApplyBundles(t *testing.T) {
	shoes := BundleLine{Key: "shoes", Qty: 2, UnitPrice: 300}
	socks := BundleLine{Key: "socks", Qty: 5, UnitPrice: 50}
	set := func(price Money, wanted int64) Bundle {
		return Bundle{Price: price, Wanted: wanted, Items: []BundleItem{{"shoes", 1}, {"socks", 2}}}
	}
	for name, tc := range map[string]struct {
		lines   []BundleLine
		bundles []Bundle
		applied []AppliedBundle
		perLine []Money
	}{
		"one set":                {[]BundleLine{shoes, socks}, []Bundle{set(340, 1)}, []AppliedBundle{{1, 60}}, []Money{45, 15}},
		"as many as chosen":      {[]BundleLine{shoes, socks}, []Bundle{set(340, 2)}, []AppliedBundle{{2, 120}}, []Money{90, 30}},
		"no more than are there": {[]BundleLine{shoes, {"socks", 3, 50}}, []Bundle{set(340, 5)}, []AppliedBundle{{1, 60}}, []Money{45, 15}},
		"an item is missing":     {[]BundleLine{shoes}, []Bundle{set(340, 1)}, []AppliedBundle{{}}, []Money{0}},
		"not cheaper":            {[]BundleLine{shoes, socks}, []Bundle{set(400, 1), set(340, 1)}, []AppliedBundle{{}, {1, 60}}, []Money{45, 15}},
		"a piece counts once":    {[]BundleLine{{"shoes", 1, 300}, socks}, []Bundle{set(340, 1), set(300, 1)}, []AppliedBundle{{1, 60}, {}}, []Money{45, 15}},
		"rounding adds up":       {[]BundleLine{{"shoes", 1, 100}, {"socks", 2, 33}}, []Bundle{set(159, 1)}, []AppliedBundle{{1, 7}}, []Money{4, 3}},
		"two lines of one thing": {[]BundleLine{shoes, {"socks", 1, 50}, {"socks", 1, 40}}, []Bundle{set(340, 1)}, []AppliedBundle{{1, 50}}, []Money{38, 6, 6}},
		"nothing in it":          {[]BundleLine{shoes}, []Bundle{{Price: 0, Wanted: 1}}, []AppliedBundle{{}}, []Money{0}},
		"none chosen":            {[]BundleLine{shoes, socks}, []Bundle{set(340, 0)}, []AppliedBundle{{}}, []Money{0, 0}},
	} {
		applied, perLine := ApplyBundles(tc.lines, tc.bundles)
		require.Equal(t, tc.applied, applied, name)
		require.Equal(t, tc.perLine, perLine, name)
	}
}

func TestApplyBundlesNeverGivesMoneyAway(t *testing.T) {
	keys := []string{"a", "b", "c", "d"}
	for range 20000 {
		var lines []BundleLine
		for range 1 + rand.IntN(6) {
			lines = append(lines, BundleLine{Key: keys[rand.IntN(4)], Qty: 1 + rand.Int64N(9), UnitPrice: rand.Int64N(1 << 40)})
		}
		var bundles []Bundle
		for range rand.IntN(4) {
			b := Bundle{Price: 1 + rand.Int64N(1<<41), Wanted: rand.Int64N(4)}
			for _, key := range keys[:2+rand.IntN(3)] {
				b.Items = append(b.Items, BundleItem{Key: key, Qty: 1 + rand.Int64N(3)})
			}
			bundles = append(bundles, b)
		}
		applied, perLine := ApplyBundles(lines, bundles)
		var total, shared Money
		for i, a := range applied {
			require.GreaterOrEqual(t, a.Discount, Money(0))
			require.LessOrEqual(t, a.Sets, bundles[i].Wanted)
			total += a.Discount
		}
		for i, d := range perLine {
			require.GreaterOrEqual(t, d, Money(0))
			require.LessOrEqual(t, d, Money(lines[i].Qty)*lines[i].UnitPrice)
			shared += d
		}
		require.Equal(t, total, shared)
	}
}
