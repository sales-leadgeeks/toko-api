package pricing

import "math/bits"

// mulDiv returns a*b/c rounded down, for 0 <= a <= c and b <= c, without
// overflowing in between.
func mulDiv(a, b, c Money) Money {
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	quotient, _ := bits.Div64(hi, lo, uint64(c))
	return Money(quotient)
}
