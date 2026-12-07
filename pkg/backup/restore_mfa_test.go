package backup_test

import (
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
)

// mfaEntryAt is the time of the entries of the second-factor records.
func mfaEntryAt() time.Time {
	return time.Date(2026, time.November, 20, 9, 30, 0, 0, time.UTC)
}

// TestRestoreMFAEntries checks the action, the object, the reason and the
// scope of each audit entry of the second-factor steps of a restore.
func TestRestoreMFAEntries(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		entry  audit.Entry
		action string
		object string
		reason string
	}{
		{
			name: "dropped attempts", entry: backup.DroppedTOTPAttempts{Attempts: 3}.Entry(mfaEntryAt()),
			action: backup.ActionDroppedTOTPAttempts, object: "restore deleted 3 TOTP attempts",
			reason: "does not hold the factor",
		},
		{
			name: "ended locks", entry: backup.EndedTOTPLocks{Factors: 2}.Entry(mfaEntryAt()),
			action: backup.ActionEndedTOTPLocks, object: "restore ended the lock of 2 locked TOTP factors",
			reason: "does not hold the factor",
		},
		{
			name: "cleared codes", entry: backup.ClearedRecoveryCodes{Codes: 1}.Entry(mfaEntryAt()),
			action: backup.ActionClearedRecoveryCodes,
			object: "restore removed 1 recovery code: each person must make new codes", reason: "recovery codes",
		},
		{
			name: "carried locks", entry: backup.CarriedTOTPLocks{Factors: 1}.Entry(mfaEntryAt()),
			action: backup.ActionCarriedTOTPLocks, object: "restore kept the live lock state in 1 restored TOTP factor",
			reason: "older lock state",
		},
		{
			name:   "carried disable",
			entry:  backup.CarriedTOTPDisable{FactorID: "tot-1", PersonID: "prn-1"}.Entry(mfaEntryAt()),
			action: backup.ActionCarriedTOTPDisable,
			object: "restore kept the disable of TOTP factor tot-1 of principal prn-1", reason: "enabled",
		},
		{
			name:   "ended disable",
			entry:  backup.EndedTOTPDisable{FactorID: "tot-2", PersonID: "prn-2"}.Entry(mfaEntryAt()),
			action: backup.ActionEndedTOTPDisable,
			object: "restore ended the disable of TOTP factor tot-2 of principal prn-2",
			reason: "does not hold the factor",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := tc.entry
			if e.Action != tc.action || e.Object != tc.object || !strings.Contains(e.Reason, tc.reason) {
				t.Fatalf("entry = %q %q (reason %q), want %q %q with %q", e.Action, e.Object, e.Reason,
					tc.action, tc.object, tc.reason)
			}

			if e.Subject != "@server" || e.Namespace != audit.ServerScope || !e.At.Equal(mfaEntryAt()) {
				t.Fatalf("entry = %+v, want the server at %v in the scope @server", e, mfaEntryAt())
			}

			if err := e.Validate(); err != nil {
				t.Fatalf("entry does not validate: %v", err)
			}
		})
	}
}

// TestEndedTOTPLocksRecord checks the singular and the plural object text of
// the ended locks, and Empty of the three count records.
func TestEndedTOTPLocksRecord(t *testing.T) {
	t.Parallel()

	if got := (backup.EndedTOTPLocks{Factors: 1}).Object(); got != "restore ended the lock of 1 locked TOTP factor" {
		t.Errorf("object of 1 = %q", got)
	}

	if got := (backup.EndedTOTPLocks{Factors: 2}).Object(); !strings.Contains(got, "2 locked TOTP factors") {
		t.Errorf("object of 2 = %q, want the plural text", got)
	}

	empties := []struct {
		name  string
		empty bool
		full  bool
	}{
		{"ended locks", backup.EndedTOTPLocks{Factors: 0}.Empty(), backup.EndedTOTPLocks{Factors: 1}.Empty()},
		{
			"dropped attempts",
			backup.DroppedTOTPAttempts{Attempts: 0}.Empty(),
			backup.DroppedTOTPAttempts{Attempts: 1}.Empty(),
		},
		{"cleared codes", backup.ClearedRecoveryCodes{Codes: 0}.Empty(), backup.ClearedRecoveryCodes{Codes: 1}.Empty()},
	}

	for _, e := range empties {
		if !e.empty || e.full {
			t.Errorf("%s: Empty of 0 = %t and of 1 = %t, want true and false", e.name, e.empty, e.full)
		}
	}
}

// TestMFARestoreRecordEntries checks that a record writes no entry when it is
// empty, and one entry for each count and each disable otherwise.
func TestMFARestoreRecordEntries(t *testing.T) {
	t.Parallel()

	var none backup.MFARestore
	if !none.Empty() || len(none.Entries(mfaEntryAt())) != 0 {
		t.Fatal("an empty record writes entries")
	}

	full := backup.MFARestore{
		Carried: backup.CarriedTOTPLocks{Factors: 1}, Ended: backup.EndedTOTPLocks{Factors: 1},
		Dropped: backup.DroppedTOTPAttempts{Attempts: 1}, Cleared: backup.ClearedRecoveryCodes{Codes: 1},
		CarriedDisables: []backup.CarriedTOTPDisable{{FactorID: "tot-1", PersonID: "prn-1"}},
		EndedDisables: []backup.EndedTOTPDisable{
			{FactorID: "tot-2", PersonID: "prn-2"}, {FactorID: "tot-3", PersonID: "prn-3"},
		},
	}

	if full.Empty() || len(full.Entries(mfaEntryAt())) != 7 {
		t.Fatalf("entries of a full record = %d, want 7", len(full.Entries(mfaEntryAt())))
	}
}
