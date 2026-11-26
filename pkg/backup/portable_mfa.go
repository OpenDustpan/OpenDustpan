package backup

import (
	"fmt"
	"math"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
)

// The columns of the table of TOTP factors that have a check.
const (
	portColPersonID     = "person_id"
	portColSealed       = "sealed"
	portColPending      = "pending"
	portColPendingUntil = "pending_until_ms"
	portColLastStep     = "last_step"
	portColFailures     = "failures"
	portColLockedUntil  = "locked_until_ms"
	portColDisabled     = "disabled"
)

// The limits of a row of the table of TOTP factors. The schema holds the same
// limits in CHECK clauses, except maxTOTPFailures.
const (
	totpFactorIDPrefix = "tot-"
	maxTOTPFactorIDLen = 128
	maxSealedTOTPBytes = 4096
	// maxTOTPFailures is the disable limit of the step-up. The store counts a
	// wrong code only while the count is below this limit, so no stored
	// count is above it. A test pins it to that limit.
	maxTOTPFailures = 100
	// maxTOTPEndMs is the highest lock end and pending end of a restored
	// factor: 2100-01-01T00:00:00Z in Unix milliseconds. The store writes an
	// end time as the time of the write plus the lock duration of 15 minutes
	// or the wait of a pending factor, so each stored value is near the time
	// of the backup. The check has no clock, so this fixed horizon is far
	// above any such value, with a margin of decades. A value above it is
	// refused, never reduced: a lock end that is far in the future would lock
	// the person out for good.
	maxTOTPEndMs = 4_102_444_800_000
)

// portableMFATables is the portable description of the table of TOTP factors,
// in the order of Tables. The recovery codes, the pending sign-ins and the TOTP
// attempts are not in a backup.
func portableMFATables() []PortableTable {
	return []PortableTable{
		{
			Table:   TableMFATOTPFactors,
			OrderBy: []string{"id"},
			Columns: []Column{
				{Name: "id", Kind: KindText},
				{Name: portColPersonID, Kind: KindText},
				{Name: portColSealed, Kind: KindBytes},
				{Name: portColPending, Kind: KindBool},
				{Name: portColPendingUntil, Kind: KindInteger},
				{Name: portColLastStep, Kind: KindInteger},
				{Name: portColFailures, Kind: KindInteger},
				{Name: portColLockedUntil, Kind: KindInteger},
				{Name: portColDisabled, Kind: KindBool},
			},
		},
	}
}

// checkMFAFactorValue runs the check of the column of the table of TOTP
// factors: the ID with its prefix and its length, the person, the sealed
// secret with its size, the failure count from 0 to the disable limit, the
// last step and the two end times from 0, and the two flags as booleans. It
// returns ErrCorrupt.
//
// Defense in depth: the CHECK clauses of the table refuse the same values when
// the rows go in. This check stays so that a restored backup is refused before
// any write, and it does not rely on the schema.
func checkMFAFactorValue(column string, value any) error {
	if highest, isInteger := mfaIntegerHighest(column); isInteger {
		return checkMFAInteger(column, value, highest)
	}

	switch column {
	case "id":
		return checkMFAText(column, value, totpFactorIDPrefix)
	case portColPersonID:
		return checkMFAText(column, value, "")
	case portColSealed:
		return checkMFASealed(value)
	case portColPending, portColDisabled:
		return checkMFABool(column, value)
	default:
		return nil
	}
}

// mfaIntegerHighest returns the highest value of an integer column of the
// table of TOTP factors, and false for a column that is not an integer. The
// lowest value of each is 0.
func mfaIntegerHighest(column string) (int64, bool) {
	switch column {
	case portColFailures:
		// Defense in depth: the CHECK clause of the table refuses a negative
		// count too. This check stays so that a restored backup cannot bring
		// in a count that the store never writes, and it does not rely on the
		// schema. The schema has no upper limit, so this check is the only
		// layer that refuses a count above the disable limit.
		return maxTOTPFailures, true
	case portColLastStep:
		// The schema has no CHECK clause on the last step. A TOTP step counts
		// from the Unix epoch, so it is never negative.
		return math.MaxInt64, true
	case portColLockedUntil, portColPendingUntil:
		// Defense in depth: the CHECK clauses of the table refuse a negative
		// lock end and a negative pending end too. This check stays so that a
		// restored backup is refused before any write, and it does not rely
		// on the schema. The schema has no upper limit, so this check is the
		// only layer that refuses an end time above maxTOTPEndMs.
		return maxTOTPEndMs, true
	default:
		return 0, false
	}
}

// checkMFASealed refuses a TOTP factor row whose sealed secret is not bytes
// of 1 to maxSealedTOTPBytes.
func checkMFASealed(value any) error {
	sealed, isBytes := value.([]byte)
	if !isBytes || len(sealed) == 0 || len(sealed) > maxSealedTOTPBytes {
		return fmt.Errorf("TOTP factor row has a sealed secret out of its size: %w", ErrCorrupt)
	}

	return nil
}

// checkMFABool refuses a TOTP factor row whose flag is not a boolean.
//
// Defense in depth: the reader decodes a boolean column to a bool, and the
// CHECK clauses of the table refuse a value that is not 0 or 1. This check
// stays so that a new caller cannot skip the reader.
func checkMFABool(column string, value any) error {
	if _, isBool := value.(bool); !isBool {
		return fmt.Errorf("TOTP factor row has a %s that is not a boolean: %w", column, ErrCorrupt)
	}

	return nil
}

// checkMFAInteger refuses a TOTP factor row whose integer value is not an
// integer from 0 to highest.
func checkMFAInteger(column string, value any, highest int64) error {
	n, isInteger := value.(int64)
	if !isInteger || n < 0 || n > highest {
		return fmt.Errorf("TOTP factor row has a %s out of its range 0 to %d: %w", column, highest, ErrCorrupt)
	}

	return nil
}

// checkMFAText refuses a TOTP factor row whose text value is not an
// identifier of at most maxTOTPFactorIDLen characters with the prefix.
func checkMFAText(column string, value any, prefix string) error {
	text, isText := value.(string)
	if !isText || !strings.HasPrefix(text, prefix) || !ident.Valid(text, maxTOTPFactorIDLen) {
		return fmt.Errorf("TOTP factor row has an invalid %s: %w", column, ErrCorrupt)
	}

	return nil
}
