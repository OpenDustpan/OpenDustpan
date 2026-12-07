package workspace

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestCheckBaseSerialHostileBase sends a damaged base document straight to
// checkBaseSerial, with the serial of the base row at 0. Serial 0 is valid, so
// a reader that turns an unreadable serial into 0 would let the document pass.
func TestCheckBaseSerialHostileBase(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		doc  string
		want error
	}{
		{name: "no serial", doc: `{"lineage":"l1"}`, want: ErrInvalidState},
		{name: "serial is a string", doc: `{"serial":"x","lineage":"l1"}`, want: ErrInvalidState},
		{name: "serial is null", doc: `{"serial":null,"lineage":"l1"}`, want: ErrInvalidState},
		{name: "serial is a fraction", doc: `{"serial":0.5,"lineage":"l1"}`, want: ErrInvalidState},
		{name: "serial differs from the row", doc: `{"serial":3,"lineage":"l1"}`, want: ErrBaseSuperseded},
		{name: "serial 0 equals the row", doc: `{"serial":0,"lineage":"l1"}`, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dec := json.NewDecoder(strings.NewReader(tc.doc))
			dec.UseNumber()
			var doc map[string]any
			if err := dec.Decode(&doc); err != nil {
				t.Fatalf("decode: %v", err)
			}

			var cm claimMerge // the base row has serial 0
			err := checkBaseSerial(cm, doc)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("checkBaseSerial = %v, want %v", err, tc.want)
			}
		})
	}
}
