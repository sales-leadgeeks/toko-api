package pricing

// BundleLine is a cart line a bundle can use. Key names what is sold (the variant).
type BundleLine struct {
	Key       string
	Qty       int64
	UnitPrice Money
}

// BundleItem is what one set of a bundle needs.
type BundleItem struct {
	Key string
	Qty int64
}

// Bundle is a set of products sold for one price.
type Bundle struct {
	Price Money
	// Wanted is how many sets the shopper chose.
	Wanted int64
	Items  []BundleItem
}

// AppliedBundle is what a bundle saves: Sets complete sets, Discount in all.
type AppliedBundle struct {
	Sets     int64
	Discount Money
}

// ApplyBundles works out what the bundles save on the lines, in the order given. A
// piece counts for one bundle only, and a bundle that would not save anything uses
// none. perLine is the discount shared out over the lines; it adds up to the
// discounts of the bundles and never exceeds what a line costs.
func ApplyBundles(lines []BundleLine, bundles []Bundle) (applied []AppliedBundle, perLine []Money) {
	left := make([]int64, len(lines))
	for i, line := range lines {
		left[i] = line.Qty
	}
	perLine = make([]Money, len(lines))
	applied = make([]AppliedBundle, len(bundles))
	for b, bundle := range bundles {
		sets := completeSets(lines, left, bundle)
		if sets == 0 {
			continue
		}
		used := make([]int64, len(lines))
		var worth Money
		for _, item := range bundle.Items {
			need := item.Qty * sets
			for i, line := range lines {
				if line.Key == item.Key && need > 0 {
					take := min(need, left[i]-used[i])
					used[i] += take
					need -= take
					worth += Money(take) * line.UnitPrice
				}
			}
		}
		discount := worth - Money(sets)*bundle.Price
		if discount <= 0 {
			continue
		}
		applied[b] = AppliedBundle{Sets: sets, Discount: discount}
		// Shared out in proportion; the last line that takes part gets the rest.
		rest, restWorth := discount, worth
		for i, line := range lines {
			if amount := Money(used[i]) * line.UnitPrice; amount > 0 {
				share := mulDiv(rest, amount, restWorth)
				perLine[i] += share
				rest -= share
				restWorth -= amount
			}
			left[i] -= used[i]
		}
	}
	return applied, perLine
}

func completeSets(lines []BundleLine, left []int64, bundle Bundle) int64 {
	if len(bundle.Items) == 0 {
		return 0
	}
	sets := bundle.Wanted
	for _, item := range bundle.Items {
		var have int64
		for i, line := range lines {
			if line.Key == item.Key {
				have += left[i]
			}
		}
		if item.Qty <= 0 {
			return 0
		}
		sets = min(sets, have/item.Qty)
	}
	return max(sets, 0)
}
