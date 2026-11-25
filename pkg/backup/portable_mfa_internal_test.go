package backup

import (
	"errors"
	"strings"
	"testing"
)

// TestCheckMFAFactorValue sends hostile values of a restored backup straight
// to the check of the table of TOTP factors, as if the schema did not refuse
// them. Each is ErrCorrupt.
func TestCheckMFAFactorValue(t *testing.T) {
	t.Parallel()

	good := []struct {
		column string
		value  any
	}{
		{column: "id", value: "tot-1"},
		{column: portColPersonID, value: "prn-1"},
		{column: portColSealed, value: []byte("sealed")},
		{column: "failures", value: int64(3)},
	}

	for _, c := range good {
		if err := checkMFAFactorValue(c.column, c.value); err != nil {
			t.Errorf("a good %s: %v", c.column, err)
		}
	}

	hostile := []struct {
		name   string
		column string
		value  any
	}{
		{name: "an ID with no prefix", column: "id", value: "x-1"},
		{name: "an ID with a quote", column: "id", value: "tot-1'; DROP TABLE x; --"},
		{name: "an ID with a newline", column: "id", value: "tot-1\nx"},
		{name: "an ID that is too long", column: "id", value: "tot-" + strings.Repeat("a", maxTOTPFactorIDLen)},
		{name: "an ID that is not text", column: "id", value: int64(1)},
		{name: "an empty person", column: portColPersonID, value: ""},
		{name: "a person with a space", column: portColPersonID, value: "prn 1"},
		{name: "an empty secret", column: portColSealed, value: []byte{}},
		{name: "a secret that is too big", column: portColSealed, value: make([]byte, maxSealedTOTPBytes+1)},
		{name: "a secret that is text", column: portColSealed, value: "sealed"},
	}

	for _, c := range hostile {
		if err := checkMFAFactorValue(c.column, c.value); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: err = %v, want ErrCorrupt", c.name, err)
		}
	}
}
