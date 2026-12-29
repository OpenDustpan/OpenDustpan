package backup

import (
	"encoding/json"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// White-box: exercise the portable decoder before a row reaches staging.
func TestPreviewExemptionPortable(t *testing.T) {
	t.Parallel()
	for _, table := range portableSpec() {
		if table.Table != TablePreviewExemptions {
			continue
		}
		var row map[string]json.RawMessage
		err := json.Unmarshal(
			[]byte(
				`{"id":"pex-abcdefghijklmnopqrst","namespace_id":"`+string(
					namespace.NewID(),
				)+`","unit_id":"ws-net","rule_id":"Rule","class_id":"Class","revision":"v1","principal_id":"prn-Reader","creator_id":"prn-Writer","reason":"protected Canary","expiry":"dated","created_at_ms":100,"end_ms":200,"revoked_at_ms":150}`,
			),
			&row,
		)
		if err != nil {
			t.Fatal("fixture")
		}
		if _, err := portableRowValues(table, row); err != nil {
			t.Fatal("valid snapshot refused")
		}
		for field, raw := range map[string]string{"reason": "null", "principal_id": `"Canary"`, "expiry": `"NO_EXPIRY"`, "revoked_at_ms": "99", "end_ms": "100"} {
			original := row[field]
			row[field] = json.RawMessage(raw)
			if values, err := portableRowValues(table, row); !errors.Is(err, ErrCorrupt) || values != nil {
				t.Fatal("bad snapshot accepted or disclosed", field)
			}
			row[field] = original
		}
		return
	}
	t.Fatal("missing table")
}
