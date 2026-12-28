// Package experiments decides who gets a feature flag or a variant of an experiment,
// and counts who saw which variant.
//
// Nothing is stored to decide: a hash of the store, the key and the visitor gives
// each visitor a fixed position per flag and experiment. So
//
//   - the same visitor always gets the same answer;
//   - a flag that is rolled out further keeps everybody who had it, because it is on
//     for the positions below the rollout;
//   - two flags or experiments divide the visitors independently of each other, and so
//     do two stores.
//
// A change to this file moves visitors of running experiments. The vectors in the test
// guard against it.
package experiments

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/jackc/pgx/v5/pgtype"
)

// fullRollout is a rollout of 100% in basis points.
const fullRollout = 10_000

// Subject is who a flag or an experiment is decided for. The zero value is somebody
// unknown.
type Subject struct {
	id       string
	customer pgtype.UUID // valid for a signed-in customer
}

// Customer is a signed-in customer.
func Customer(user pgtype.UUID) Subject {
	if !user.Valid {
		return Subject{}
	}
	return Subject{id: "customer:" + user.String(), customer: user}
}

// Guest is a visitor who is known by the anonId of the storefront only.
func Guest(anonID string) Subject {
	if anonID == "" {
		return Subject{}
	}
	return Subject{id: "guest:" + anonID}
}

// Variant is one answer of an experiment. Weights are shares: 50 and 50 split the
// visitors in halves, like 1 and 1.
type Variant struct {
	Key    string `json:"key"`
	Weight int    `json:"weight"`
}

// position spreads subjects evenly over 64 bits. A key holds no NUL byte, so two
// different inputs never look the same.
func position(tenantID pgtype.UUID, kind, key string, s Subject) uint64 {
	input := append([]byte{}, tenantID.Bytes[:]...)
	input = append(input, kind+"\x00"+key+"\x00"+s.id...)
	sum := sha256.Sum256(input)
	return binary.BigEndian.Uint64(sum[:])
}

// flagOn decides a flag. known is false when the answer depends on a subject nobody
// knows.
func flagOn(tenantID pgtype.UUID, key string, enabled bool, rolloutBps int32, s Subject) (on, known bool) {
	switch {
	case !enabled || rolloutBps <= 0:
		return false, true
	case rolloutBps >= fullRollout:
		return true, true
	case s == Subject{}:
		return false, false
	}
	return position(tenantID, "flag", key, s)%fullRollout < uint64(rolloutBps), true
}

// assign picks the variant of a subject, or "" for a subject nobody knows.
func assign(tenantID pgtype.UUID, key string, variants []Variant, s Subject) string {
	total := 0
	for _, v := range variants {
		total += max(v.Weight, 0)
	}
	if total == 0 || s == (Subject{}) {
		return ""
	}
	at := int(position(tenantID, "experiment", key, s) % uint64(total))
	for _, v := range variants {
		if at -= max(v.Weight, 0); at < 0 {
			return v.Key
		}
	}
	return ""
}
