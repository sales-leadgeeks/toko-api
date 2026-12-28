package admin

import (
	"encoding/json"
	"testing"
)

func TestWeightField(t *testing.T) {
	for body, want := range map[string]struct {
		set, valid, ok bool
		grams          int32
	}{
		`{}`:                    {ok: true},
		`{"weightGram":null}`:   {set: true, ok: true},
		`{"weightGram":1}`:      {set: true, valid: true, ok: true, grams: 1},
		`{"weightGram":100000}`: {set: true, valid: true, ok: true, grams: 100000},
		`{"weightGram":0}`:      {set: true, valid: true},
		`{"weightGram":100001}`: {set: true, valid: true, grams: 100001},
		`{"variants":[{"id":"x","weightGram":-5}]}`: {},
	} {
		var p productPayload
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		got := p.WeightGram
		if got.set != want.set || got.value.Valid != want.valid || got.value.Int32 != want.grams || (p.validateWeights() == nil) != want.ok {
			t.Errorf("%s: %+v, err %v; want %+v", body, got, p.validateWeights(), want)
		}
	}
	var p productPayload
	if json.Unmarshal([]byte(`{"weightGram":"1kg"}`), &p) == nil {
		t.Error("a text weight must be refused")
	}
}
