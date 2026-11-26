package backup

import (
	"errors"
	"math"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/stepup"
)

// TestMaxTOTPFailuresMatchesStepUp pins the failure limit of a restored TOTP
// factor to the disable limit of the step-up, which is the highest count that
// the store can write.
func TestMaxTOTPFailuresMatchesStepUp(t *testing.T) {
	t.Parallel()

	if maxTOTPFailures != stepup.TOTPDisableLimit {
		t.Fatalf("maxTOTPFailures = %d, want stepup.TOTPDisableLimit %d", maxTOTPFailures, stepup.TOTPDisableLimit)
	}
}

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
		{column: "failures", value: int64(0)},
		{column: "failures", value: int64(maxTOTPFailures)},
		{column: "last_step", value: int64(0)},
		{column: "last_step", value: int64(59_000_000)},
		{column: "locked_until_ms", value: int64(0)},
		{column: "locked_until_ms", value: int64(1_790_000_000_000)},
		{column: "pending_until_ms", value: int64(0)},
		{column: "pending_until_ms", value: int64(1_790_000_000_000)},
		{column: "locked_until_ms", value: int64(maxTOTPEndMs)},
		{column: "pending_until_ms", value: int64(maxTOTPEndMs)},
		{column: "pending", value: true},
		{column: "disabled", value: false},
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
		{name: "a negative failure count", column: "failures", value: int64(-1)},
		{name: "a failure count above the disable limit", column: "failures", value: int64(maxTOTPFailures + 1)},
		{name: "a failure count that is the lowest integer", column: "failures", value: int64(math.MinInt64)},
		{name: "a failure count that is text", column: "failures", value: "3"},
		{name: "a failure count that is null", column: "failures", value: nil},
		{name: "a negative last step", column: "last_step", value: int64(-1)},
		{name: "a last step that is text", column: "last_step", value: "1"},
		{name: "a negative lock end", column: "locked_until_ms", value: int64(-1)},
		{name: "a lock end that is the lowest integer", column: "locked_until_ms", value: int64(math.MinInt64)},
		{name: "a lock end that is a boolean", column: "locked_until_ms", value: true},
		{name: "a negative pending end", column: "pending_until_ms", value: int64(-1)},
		{name: "a pending end that is null", column: "pending_until_ms", value: nil},
		{name: "a lock end above the highest", column: "locked_until_ms", value: int64(maxTOTPEndMs + 1)},
		{name: "a lock end that is the highest integer", column: "locked_until_ms", value: int64(math.MaxInt64)},
		{name: "a pending end above the highest", column: "pending_until_ms", value: int64(maxTOTPEndMs + 1)},
		{name: "a pending end that is the highest integer", column: "pending_until_ms", value: int64(math.MaxInt64)},
		{name: "a pending flag that is a number", column: "pending", value: int64(1)},
		{name: "a pending flag that is null", column: "pending", value: nil},
		{name: "a disabled flag that is a number", column: "disabled", value: int64(1)},
		{name: "a disabled flag that is text", column: "disabled", value: "true"},
	}

	for _, c := range hostile {
		if err := checkMFAFactorValue(c.column, c.value); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: err = %v, want ErrCorrupt", c.name, err)
		}
	}
}
