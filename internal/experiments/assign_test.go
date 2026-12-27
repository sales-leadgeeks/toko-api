package experiments

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
)

func store(n byte) pgtype.UUID { return pgtype.UUID{Bytes: [16]byte{15: n}, Valid: true} }

func visitor(n int) Subject { return Guest(fmt.Sprintf("visitor-%d", n)) }

// These answers must never change: they decide what visitors of running experiments
// see. A failure here means that a release would move them. They were computed apart
// from this code: SHA-256 of the store's 16 bytes, the kind, a NUL byte, the key, a
// NUL byte and the subject; its first 8 bytes, big-endian, modulo 10,000 for a flag
// and modulo the sum of the weights for an experiment.
func TestAssignmentVectors(t *testing.T) {
	const account = "01020304-0506-0708-090a-0b0c0d0e0f10"
	customer := Customer(pgtype.UUID{Bytes: [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, Valid: true})
	variants := []Variant{{"a", 20}, {"b", 30}, {"c", 50}}
	for _, v := range []struct {
		store   byte
		key     string
		subject Subject
		// flagAt is the first rollout, in basis points, that includes the subject.
		flagAt  int32
		variant string
	}{
		{1, "new-product-card", visitor(1), 6611, "b"},
		{1, "new-product-card", visitor(2), 5823, "a"},
		{1, "checkout-cta", visitor(1), 8646, "c"},
		{2, "checkout-cta", visitor(1), 2703, "a"},
		{1, "checkout-cta", customer, 4916, "c"},
		{1, "checkout-cta", Guest(account), 4214, "c"},
	} {
		name := fmt.Sprintf("%d %s %s", v.store, v.key, v.subject.id)
		before, _ := flagOn(store(v.store), v.key, true, v.flagAt-1, v.subject)
		at, _ := flagOn(store(v.store), v.key, true, v.flagAt, v.subject)
		require.Equal(t, []bool{false, true}, []bool{before, at}, name)
		require.Equal(t, v.variant, assign(store(v.store), v.key, variants, v.subject), name)
	}
}

func TestFlagWithoutAVisitor(t *testing.T) {
	for _, c := range []struct {
		enabled   bool
		rollout   int32
		on, known bool
	}{
		{false, 10_000, false, true}, {false, 5000, false, true}, {true, 0, false, true}, {true, 10_000, true, true}, {true, 1, false, false}, {true, 9999, false, false},
	} {
		on, known := flagOn(store(1), "flag", c.enabled, c.rollout, Subject{})
		require.Equal(t, []bool{c.on, c.known}, []bool{on, known}, "%+v", c)
	}
	require.Empty(t, assign(store(1), "exp", []Variant{{"a", 1}, {"b", 1}}, Subject{}))
	require.Equal(t, Subject{}, Guest(""))
	require.Equal(t, Subject{}, Customer(pgtype.UUID{}))
}

const population = 100_000

// shares counts how the visitors are divided. With this many visitors a share is
// within half a percentage point: more than three standard deviations.
func shares(pick func(Subject) string) map[string]float64 {
	out := map[string]float64{}
	for n := range population {
		out[pick(visitor(n))] += 100.0 / population
	}
	return out
}

func TestVariantsFollowTheirWeights(t *testing.T) {
	for _, variants := range [][]Variant{
		{{"a", 50}, {"b", 50}}, {{"a", 1}, {"b", 1}}, {{"a", 1}, {"b", 9}},
		{{"a", 20}, {"b", 30}, {"c", 50}}, {{"a", 3}, {"b", 3}, {"c", 3}, {"d", 3}, {"e", 3}, {"f", 3}, {"g", 3}, {"h", 3}, {"i", 3}, {"j", 3}},
	} {
		total := 0
		for _, v := range variants {
			total += v.Weight
		}
		got := shares(func(s Subject) string { return assign(store(1), "checkout-cta", variants, s) })
		for _, v := range variants {
			require.InDelta(t, 100*float64(v.Weight)/float64(total), got[v.Key], 0.5, "%v: %s", variants, v.Key)
		}
	}
	for n := range 1000 {
		require.Equal(t, "a", assign(store(1), "x", []Variant{{"b", 0}, {"a", 1}}, visitor(n)), "no weight, no visitors")
	}
}

func TestRolloutOnlyAddsVisitors(t *testing.T) {
	on := func(bps int32, s Subject) bool {
		on, _ := flagOn(store(1), "new-product-card", true, bps, s)
		return on
	}
	steps := []int32{0, 1, 1000, 2000, 5000, 9999, 10_000}
	counts := make([]float64, len(steps))
	for n := range population {
		s, before := visitor(n), false
		for i, bps := range steps {
			now := on(bps, s)
			require.False(t, before && !now, "%s lost the flag at %d", s.id, bps)
			if before = now; now {
				counts[i] += 100.0 / population
			}
		}
	}
	for i, bps := range steps {
		require.InDelta(t, float64(bps)/100, counts[i], 0.5, "rollout %d", bps)
	}
}

// Being in one variant says nothing about another experiment, a flag with the same
// key, or another store.
func TestDecisionsAreIndependent(t *testing.T) {
	halves := []Variant{{"a", 50}, {"b", 50}}
	first := func(s Subject) string { return assign(store(1), "checkout-cta", halves, s) }
	for name, second := range map[string]func(Subject) string{
		"another experiment": func(s Subject) string { return assign(store(1), "checkout-cta-2", halves, s) },
		"another store":      func(s Subject) string { return assign(store(2), "checkout-cta", halves, s) },
		"a flag of this key": func(s Subject) string {
			on, _ := flagOn(store(1), "checkout-cta", true, 5000, s)
			return map[bool]string{true: "a", false: "b"}[on]
		},
	} {
		got := shares(func(s Subject) string { return first(s) + second(s) })
		for _, both := range []string{"aa", "ab", "ba", "bb"} {
			require.InDelta(t, 25, got[both], 0.5, "%s: %s", name, both)
		}
	}
}
