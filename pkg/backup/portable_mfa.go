package backup

import (
	"fmt"
	"math"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
)

// The columns of the table of TOTP factors that have a check.
const (
	portColTOTPID                  = "id"
	portColTOTPPersonID            = "person_id"
	portColTOTPSealed              = "sealed"
	portColTOTPPending             = "pending"
	portColTOTPPendingUntilMs      = "pending_until_ms"
	portColTOTPLastStep            = "last_step"
	portColTOTPFailures            = "failures"
	portColTOTPLockedUntilMs       = "locked_until_ms"
	portColTOTPDisabled            = "disabled"
	portColTOTPSignInFailures      = "sign_in_failures"
	portColTOTPSignInLockedUntilMs = "sign_in_locked_until_ms"
)

// The limits of the values of a TOTP factor row.
const (
	// totpIDPrefix is the prefix of the ID of a TOTP factor.
	totpIDPrefix = "tot-"
	// totpIDMax is the maximum length of the ID of a factor and of a person.
	totpIDMax = 128
	// totpSealedMax is the maximum length of the sealed secret, in bytes.
	totpSealedMax = 4096
	// totpFailureLimit is the highest count of wrong step-up codes: the
	// step-up disables the factor at this count and counts no more. A test
	// pins it to the disable limit of the step-up.
	totpFailureLimit = 100
	// totpSignInFailureCap is the highest count of failed sign-in checks. The
	// count grows by at most one for each lock, so a real count stays far
	// below it.
	totpSignInFailureCap = math.MaxInt32
	// totpLockDuration is the longest lock of a factor that the step-up and
	// the sign-in set.
	totpLockDuration = 15 * time.Minute
	// totpTimeMargin is the margin above the time of the restore that a time
	// of a factor row can have: it covers the clock skew between servers and
	// the lifetime of a pending factor.
	totpTimeMargin = 24 * time.Hour
	// totpStepSeconds is the length of one TOTP time step, in seconds.
	totpStepSeconds = 30
)

// portableMFATables is the portable description of the table of TOTP
// factors, in the order of Tables. The TOTP attempts, the recovery codes and
// the pending sign-ins are not in a backup.
func portableMFATables() []PortableTable {
	return []PortableTable{
		{
			Table:   TableTOTPFactors,
			OrderBy: []string{portColTOTPID},
			Columns: []Column{
				{Name: portColTOTPID, Kind: KindText},
				{Name: portColTOTPPersonID, Kind: KindText},
				{Name: portColTOTPSealed, Kind: KindBytes},
				{Name: portColTOTPPending, Kind: KindBool},
				{Name: portColTOTPPendingUntilMs, Kind: KindInteger},
				{Name: portColTOTPLastStep, Kind: KindInteger},
				{Name: portColTOTPFailures, Kind: KindInteger},
				{Name: portColTOTPLockedUntilMs, Kind: KindInteger},
				{Name: portColTOTPDisabled, Kind: KindBool},
				{Name: portColTOTPSignInFailures, Kind: KindInteger},
				{Name: portColTOTPSignInLockedUntilMs, Kind: KindInteger},
			},
		},
	}
}

// lastStepCap returns the highest time step that a restored factor row can
// hold at the time now: the step of now plus the margin.
func lastStepCap(now time.Time) int64 {
	return now.Add(totpTimeMargin).Unix() / totpStepSeconds
}

// lockEndCapMs returns the latest end of a lock that a restored factor row
// can hold at the time now, in Unix milliseconds: now plus the longest lock
// plus the margin.
func lockEndCapMs(now time.Time) int64 {
	return now.Add(totpLockDuration + totpTimeMargin).UnixMilli()
}

// pendingEndCapMs returns the latest end of the wait of a pending factor that
// a restored factor row can hold at the time now, in Unix milliseconds: now
// plus the margin, which covers the lifetime of a pending factor.
func pendingEndCapMs(now time.Time) int64 {
	return now.Add(totpTimeMargin).UnixMilli()
}

// checkMFAFactorValue runs the check of one column of the table of TOTP
// factors at the time of the call.
func checkMFAFactorValue(column string, value any) error {
	return checkMFAFactorValueAt(column, value, time.Now())
}

// checkMFAFactorValueAt refuses a value of a TOTP factor row that the store
// could not have written at the time now. Each refusal wraps ErrCorrupt with
// the text "mfa_totp_factors.<column>: <reason>". The text never holds the
// value: the log of the restore keeps the text.
//
// Defense in depth: the CHECK clauses of both schemas bound the same columns
// with fixed limits, and the adapters check each factor row that they read.
// This check stays so that a restored backup cannot bring in a value that is
// below the fixed limits but above the limits that depend on the time. It
// does not rely on the CHECK clauses or on the read check of the adapters.
func checkMFAFactorValueAt(column string, value any, now time.Time) error {
	switch column {
	case portColTOTPID:
		return checkTOTPID(value)
	case portColTOTPPersonID:
		return checkTOTPPersonID(value)
	case portColTOTPSealed:
		return checkTOTPSealed(value)
	case portColTOTPPending, portColTOTPDisabled:
		return checkTOTPFlag(column, value)
	case portColTOTPPendingUntilMs:
		return checkTOTPRange(column, value, pendingEndCapMs(now))
	case portColTOTPLastStep:
		return checkTOTPRange(column, value, lastStepCap(now))
	case portColTOTPLockedUntilMs, portColTOTPSignInLockedUntilMs:
		return checkTOTPRange(column, value, lockEndCapMs(now))
	case portColTOTPFailures:
		return checkTOTPRange(column, value, totpFailureLimit)
	case portColTOTPSignInFailures:
		return checkTOTPRange(column, value, totpSignInFailureCap)
	default:
		return totpRefusal(column, "the column is not known")
	}
}

// totpRefusal returns the refusal of a value of column for reason. The text
// names the table and the column, and never the value.
func totpRefusal(column, reason string) error {
	return fmt.Errorf("%s.%s: %s: %w", TableTOTPFactors, column, reason, ErrCorrupt)
}

// checkTOTPID refuses a factor ID that is not text, that does not start with
// the factor prefix, or that has a character outside the ID allowlist.
func checkTOTPID(value any) error {
	id, isText := value.(string)
	if !isText {
		return totpRefusal(portColTOTPID, "the value is not text")
	}

	if !strings.HasPrefix(id, totpIDPrefix) || !ident.Valid(id, totpIDMax) {
		return totpRefusal(portColTOTPID, "the value is not a valid factor ID")
	}

	return nil
}

// checkTOTPPersonID refuses a person ID that is not text or that has a
// character outside the ID allowlist.
func checkTOTPPersonID(value any) error {
	id, isText := value.(string)
	if !isText {
		return totpRefusal(portColTOTPPersonID, "the value is not text")
	}

	if !ident.Valid(id, totpIDMax) {
		return totpRefusal(portColTOTPPersonID, "the value is not a valid principal ID")
	}

	return nil
}

// checkTOTPSealed refuses a sealed secret that is not bytes, that is empty,
// or that is longer than the limit.
func checkTOTPSealed(value any) error {
	sealed, isBytes := value.([]byte)
	if !isBytes {
		return totpRefusal(portColTOTPSealed, "the value is not bytes")
	}

	if len(sealed) == 0 || len(sealed) > totpSealedMax {
		return totpRefusal(portColTOTPSealed, "the length of the sealed secret is not valid")
	}

	return nil
}

// checkTOTPFlag refuses a flag that is not 0 or 1: a null or any value that
// is not a boolean.
func checkTOTPFlag(column string, value any) error {
	if _, isBool := value.(bool); !isBool {
		return totpRefusal(column, "the value is not 0 or 1")
	}

	return nil
}

// checkTOTPRange refuses an integer that is not in the range 0 to upper.
func checkTOTPRange(column string, value any, upper int64) error {
	n, isInt := value.(int64)
	if !isInt {
		return totpRefusal(column, "the value is not an integer")
	}

	if n < 0 || n > upper {
		return totpRefusal(column, "the value is not in the range")
	}

	return nil
}
