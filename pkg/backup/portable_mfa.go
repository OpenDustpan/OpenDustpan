package backup

import (
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/mfa"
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

	portColSignInFailures    = "sign_in_failures"
	portColSignInLockedUntil = "sign_in_locked_until_ms"
)

// The limits of a row of the table of TOTP factors. The schema holds the same
// limits in CHECK clauses.
const (
	totpFactorIDPrefix = "tot-"
	maxTOTPFactorIDLen = 128
	maxSealedTOTPBytes = 4096
	// maxTOTPFailures is the disable limit of the step-up. The store counts a
	// wrong code only while the count is below this limit, so no stored
	// count is above it. A test pins it to that limit.
	maxTOTPFailures = 100
	// totpEndMargin is the one margin that the end caps add to the time of the
	// check and the lifetime. It covers the age of the backup, a clock that is
	// not exact, and a wait of a pending factor that is longer than
	// mfa.PendingLifetime.
	totpEndMargin = 24 * time.Hour
	// totpPeriod is the length of one TOTP step (the default period of the
	// TOTP standard). A step counts periods from the Unix epoch.
	totpPeriod = 30 * time.Second
)

// lockEndCapMs is the highest lock end of a restored factor in Unix
// milliseconds: the time of the check, plus the lock duration of the step-up,
// plus totpEndMargin. The end time of a stored factor is the time of a write
// plus the lock duration, so it is never above this cap, because the backup is
// not newer than the check. A value above the cap is refused, never reduced: a
// lock end far in the future would lock the person out for good.
func lockEndCapMs(now time.Time) int64 {
	return now.Add(stepup.TOTPLockDuration + totpEndMargin).UnixMilli()
}

// pendingEndCapMs is the highest pending end of a restored factor in Unix
// milliseconds: the time of the check, plus mfa.PendingLifetime, plus
// totpEndMargin. A value above it is refused, never reduced.
//
// No constant sets the wait of a pending TOTP factor: the caller of
// stepup.TOTPStore.EnrollTOTP sets PendingUntil. The cap assumes that this wait
// is not longer than mfa.PendingLifetime plus totpEndMargin (about 24 hours).
// A backup with a pending factor that waits longer fails closed: the check
// refuses the value as ErrCorrupt, and the whole restore fails. When a
// constant for the wait comes, derive this cap from it.
func pendingEndCapMs(now time.Time) int64 {
	return now.Add(mfa.PendingLifetime + totpEndMargin).UnixMilli()
}

// lastStepCap is the highest TOTP step of a restored factor: the lock end cap
// in milliseconds divided by the TOTP period in milliseconds. A step is a time
// divided by the period, so a step above this cap is later than the end cap
// allows. A value above it is refused, never reduced.
func lastStepCap(now time.Time) int64 {
	return lockEndCapMs(now) / totpPeriod.Milliseconds()
}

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
				{Name: portColSignInFailures, Kind: KindInteger},
				{Name: portColSignInLockedUntil, Kind: KindInteger},
			},
		},
	}
}

// checkMFAFactorValue runs the check of the column of the table of TOTP
// factors: the ID with its prefix and its length, the person, the sealed
// secret with its size, the failure count from 0 to the disable limit, the
// last step and the two end times from 0, and the two flags as booleans. It
// returns ErrCorrupt. The end caps and the step cap come from now, the time
// that the restore reads for the check: the reader has no creation time of the
// backup.
//
// Defense in depth: the CHECK clauses of the table refuse the same values when
// the rows go in. This check stays so that a restored backup is refused before
// any write, and it does not rely on the schema.
func checkMFAFactorValue(column string, value any, now time.Time) error {
	if highest, isInteger := mfaIntegerHighest(column, now); isInteger {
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
		// Fail closed: each column of the table has a check above, so a column
		// with no check is not valid.
		return fmt.Errorf("%s.%s: the column has no check: %w", TableMFATOTPFactors, column, ErrCorrupt)
	}
}

// mfaIntegerHighest returns the highest value of an integer column of the
// table of TOTP factors, and false for a column that is not an integer. The
// lowest value of each is 0.
func mfaIntegerHighest(column string, now time.Time) (int64, bool) {
	switch column {
	case portColFailures:
		// Defense in depth: the CHECK clause of the table refuses a count below
		// 0 or above the disable limit too. This check stays so that a
		// restored backup cannot bring in a count that the store never writes,
		// and it does not rely on the schema.
		return maxTOTPFailures, true
	case portColLastStep:
		// Defense in depth: the CHECK clause of the table refuses a negative
		// step too. This check stays so that a restored backup is refused
		// before any write, and it does not rely on the schema. lastStepCap
		// depends on the time of the restore, so a fixed CHECK clause cannot
		// hold it. This check is the only layer that refuses a step above the
		// cap; the pull request of the table reports this gap to the PM for a
		// decision. A step above the cap makes the store refuse each code of
		// the factor until a reset, so it does not let a code through.
		return lastStepCap(now), true
	case portColSignInFailures:
		// Defense in depth: the CHECK clause of the table refuses a count below
		// 0 or above stepup.TOTPSignInMaxFailures too. The store keeps the
		// count in that range. This check stays so that a restored backup
		// cannot bring in a count that the store never writes, and it does not
		// rely on the schema.
		return stepup.TOTPSignInMaxFailures, true
	case portColLockedUntil, portColSignInLockedUntil:
		// Defense in depth: the CHECK clause of the table refuses a negative
		// lock end too. This check stays so that a restored backup is refused
		// before any write, and it does not rely on the schema. lockEndCapMs
		// depends on the time of the restore, so a fixed CHECK clause cannot
		// hold it. This check is the only layer that refuses a lock end above
		// the cap; the pull request of the table reports this gap to the PM
		// for a decision. A lock end above the cap makes the store
		// refuse the factor for longer, so it does not let a code through.
		return lockEndCapMs(now), true
	case portColPendingUntil:
		// Defense in depth: the CHECK clause of the table refuses a negative
		// pending end too. This check stays so that a restored backup is
		// refused before any write, and it does not rely on the schema.
		// pendingEndCapMs depends on the time of the restore, so a fixed CHECK
		// clause cannot hold it. This check is the only layer that refuses a
		// pending end above the cap; the pull request of the table reports
		// this gap to the PM for a decision. A pending end above the cap lets a
		// confirm with a valid code occur later than the enroll set.
		return pendingEndCapMs(now), true
	default:
		return 0, false
	}
}

// checkMFASealed refuses a TOTP factor row whose sealed secret is not bytes
// of 1 to maxSealedTOTPBytes.
//
// Defense in depth: the CHECK clause of the sealed column of
// mfa_totp_factors refuses the same sizes when the restore writes the row.
// This check stays so that a restore refuses the backup before any write,
// and does not rely on the schema of the target database.
func checkMFASealed(value any) error {
	sealed, isBytes := value.([]byte)
	if !isBytes || len(sealed) == 0 || len(sealed) > maxSealedTOTPBytes {
		return fmt.Errorf("%s.%s: the secret is not 1 to %d bytes: %w",
			TableMFATOTPFactors, portColSealed, maxSealedTOTPBytes, ErrCorrupt)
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
		return fmt.Errorf("%s.%s: the flag is not a boolean: %w", TableMFATOTPFactors, column, ErrCorrupt)
	}

	return nil
}

// checkMFAInteger refuses a TOTP factor row whose integer value is not an
// integer from 0 to highest.
func checkMFAInteger(column string, value any, highest int64) error {
	n, isInteger := value.(int64)
	if !isInteger || n < 0 || n > highest {
		return fmt.Errorf("%s.%s: the value is not an integer from 0 to %d: %w",
			TableMFATOTPFactors, column, highest, ErrCorrupt)
	}

	return nil
}

// checkMFAText refuses a TOTP factor row whose text value is not an
// identifier of at most maxTOTPFactorIDLen characters with the prefix.
//
// Defense in depth: the CHECK clause of the id column of mfa_totp_factors
// refuses an ID with no prefix or a long ID when the restore writes the row,
// and the foreign key refuses a person that does not exist. This check stays
// so that a restore refuses the backup before any write, does not rely on the
// schema of the target database, and also refuses a control character that
// the schema does not check.
func checkMFAText(column string, value any, prefix string) error {
	text, isText := value.(string)
	if !isText || !strings.HasPrefix(text, prefix) || !ident.Valid(text, maxTOTPFactorIDLen) {
		return fmt.Errorf("%s.%s: the value is not an allowed identifier: %w", TableMFATOTPFactors, column, ErrCorrupt)
	}

	return nil
}
