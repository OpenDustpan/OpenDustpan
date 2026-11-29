package backup_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
)

// TestRestoreMFAEntries checks the audit entries of the second-factor rows
// that a restore does not keep: each entry is valid in the scope @server, it
// names the count, and an empty record writes none.
func TestRestoreMFAEntries(t *testing.T) {
	t.Parallel()

	attempts := backup.DroppedTOTPAttempts{Count: 3}
	codes := backup.ClearedRecoveryCodes{Count: 7}
	locks := backup.EndedTOTPLocks{Count: 2}

	cases := []struct {
		name   string
		entry  audit.Entry
		action string
		want   string
	}{
		{
			name:   "dropped attempts",
			entry:  attempts.Entry(droppedAt()),
			action: backup.ActionDroppedTOTPAttempts,
			want:   "3 TOTP attempts",
		},
		{
			name:   "cleared recovery codes",
			entry:  codes.Entry(droppedAt()),
			action: backup.ActionClearedRecoveryCodes,
			want:   "7 recovery codes",
		},
		{
			name:   "ended locks",
			entry:  locks.Entry(droppedAt()),
			action: backup.ActionEndedTOTPLocks,
			want:   "2 locked TOTP factors",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			if err := c.entry.Validate(); err != nil {
				t.Fatalf("the entry is not valid: %v", err)
			}

			if c.entry.Namespace != audit.ServerScope || c.entry.Action != c.action ||
				!strings.Contains(c.entry.Object, c.want) {
				t.Fatalf("entry = %+v, want the scope @server, the action %q and %q in the object", c.entry,
					c.action, c.want)
			}
		})
	}

	if !(backup.DroppedTOTPAttempts{Count: 0}).Empty() || !(backup.ClearedRecoveryCodes{Count: 0}).Empty() {
		t.Fatal("a record of no row is not empty")
	}

	if attempts.Empty() || codes.Empty() {
		t.Fatal("a record of rows is empty")
	}

	if got := codes.Entry(droppedAt()).Reason; !strings.Contains(got, "not valid again") {
		t.Fatalf("the reason of the recovery code entry is %q, want the reason", got)
	}

	if got := attempts.Entry(droppedAt()).Reason; !strings.Contains(got, "does not hold the factor") {
		t.Fatalf("the reason of the TOTP attempt entry is %q, want the reason", got)
	}
}

// TestCarriedTOTPDisableEntry checks the entry of a restored factor that the
// restore changes from enabled to disabled: it is valid in the scope @server,
// its object names the factor ID and no person, and its reason says why.
func TestCarriedTOTPDisableEntry(t *testing.T) {
	t.Parallel()

	const factorID = "tot-carried"

	e := backup.CarriedTOTPDisable{FactorID: factorID}.Entry(droppedAt())

	if err := e.Validate(); err != nil {
		t.Fatalf("the entry is not valid: %v", err)
	}

	if e.Namespace != audit.ServerScope || e.Action != backup.ActionCarriedTOTPDisable {
		t.Fatalf("entry = %+v, want the scope @server and the action %q", e, backup.ActionCarriedTOTPDisable)
	}

	if !strings.Contains(e.Object, factorID) || strings.Contains(e.Object, "prn-") {
		t.Fatalf("the object is %q, want the factor ID %q and no person", e.Object, factorID)
	}

	if !strings.Contains(e.Reason, "the live factor of this person is disabled") {
		t.Fatalf("the reason is %q, want the reason", e.Reason)
	}
}

// TestEndedTOTPDisableEntry checks the entry of a live disabled factor whose
// person has no factor in the restored data: it is valid in the scope @server,
// its object names the factor ID and no person, and its reason says why.
func TestEndedTOTPDisableEntry(t *testing.T) {
	t.Parallel()

	const factorID = "tot-ended"

	e := backup.EndedTOTPDisable{FactorID: factorID}.Entry(droppedAt())

	if err := e.Validate(); err != nil {
		t.Fatalf("the entry is not valid: %v", err)
	}

	if e.Namespace != audit.ServerScope || e.Action != backup.ActionEndedTOTPDisable {
		t.Fatalf("entry = %+v, want the scope @server and the action %q", e, backup.ActionEndedTOTPDisable)
	}

	if !strings.Contains(e.Object, factorID) || strings.Contains(e.Object, "prn-") {
		t.Fatalf("the object is %q, want the factor ID %q and no person", e.Object, factorID)
	}

	if !strings.Contains(e.Reason, "holds no factor of this person") {
		t.Fatalf("the reason is %q, want the reason", e.Reason)
	}
}

// TestEndedTOTPLocksRecord checks the empty rule and the reason of the entry
// of the locks that a restore ends.
func TestEndedTOTPLocksRecord(t *testing.T) {
	t.Parallel()

	if !(backup.EndedTOTPLocks{Count: 0}).Empty() {
		t.Fatal("a record of no lock is not empty")
	}

	locks := backup.EndedTOTPLocks{Count: 2}

	if locks.Empty() {
		t.Fatal("a record of locks is empty")
	}

	if got := locks.Entry(droppedAt()).Reason; !strings.Contains(got, "does not hold the factor") {
		t.Fatalf("the reason of the ended lock entry is %q, want the reason", got)
	}
}
