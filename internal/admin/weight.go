package admin

import (
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
)

const maxWeightGram = 100_000

// weightField is an optional weightGram: it tells a missing key (set is false)
// from null (set, no value) and from a number.
type weightField struct {
	set   bool
	value pgtype.Int4
}

func (f *weightField) UnmarshalJSON(data []byte) error {
	f.set, f.value = true, pgtype.Int4{}
	var grams *int32
	if err := json.Unmarshal(data, &grams); err != nil {
		return err
	}
	if grams != nil {
		f.value = pgtype.Int4{Int32: *grams, Valid: true}
	}
	return nil
}

func (f weightField) validate() error {
	if f.value.Valid && (f.value.Int32 < 1 || f.value.Int32 > maxWeightGram) {
		err := common.ErrBadRequest(fmt.Sprintf("weightGram must be between 1 and %d, or null", maxWeightGram))
		err.Details = map[string]any{"field": "weightGram"}
		return err
	}
	return nil
}

func (p productPayload) validateWeights() error {
	if err := p.WeightGram.validate(); err != nil {
		return err
	}
	for _, variant := range p.Variants {
		if err := variant.WeightGram.validate(); err != nil {
			return err
		}
	}
	return nil
}
