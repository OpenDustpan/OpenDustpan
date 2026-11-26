package backup

import (
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
)

// The columns of the table of TOTP factors that have a check.
const (
	portColPersonID = "person_id"
	portColSealed   = "sealed"
)

// The limits of a row of the table of TOTP factors. The schema holds the same
// limits in CHECK clauses.
const (
	totpFactorIDPrefix = "tot-"
	maxTOTPFactorIDLen = 128
	maxSealedTOTPBytes = 4096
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
				{Name: "pending", Kind: KindBool},
				{Name: "pending_until_ms", Kind: KindInteger},
				{Name: "last_step", Kind: KindInteger},
				{Name: "failures", Kind: KindInteger},
				{Name: "locked_until_ms", Kind: KindInteger},
				{Name: "disabled", Kind: KindBool},
			},
		},
	}
}

// checkMFAFactorValue runs the check of the column of the table of TOTP
// factors that has one: the ID with its prefix and its length, the person, and
// the sealed secret with its size. It returns ErrCorrupt.
//
// Defense in depth: the CHECK clauses of the table refuse the same values when
// the rows go in. This check stays so that a restored backup is refused before
// any write, and it does not rely on the schema.
func checkMFAFactorValue(column string, value any) error {
	switch column {
	case "id":
		return checkMFAText(column, value, totpFactorIDPrefix)
	case portColPersonID:
		return checkMFAText(column, value, "")
	case portColSealed:
		sealed, isBytes := value.([]byte)
		if !isBytes || len(sealed) == 0 || len(sealed) > maxSealedTOTPBytes {
			return fmt.Errorf("TOTP factor row has a sealed secret out of its size: %w", ErrCorrupt)
		}

		return nil
	default:
		return nil
	}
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
