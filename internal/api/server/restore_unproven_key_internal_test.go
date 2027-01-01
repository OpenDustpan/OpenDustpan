package server

import (
	"encoding/json"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestRestoreAnswerNamesTheUnprovenKey proves that the restore answer names the
// key-encryption key that the restore could not prove, and leaves the field out
// for a restore that proved it.
func TestRestoreAnswerNamesTheUnprovenKey(t *testing.T) {
	t.Parallel()

	var record backup.RestoreRecord

	if got := unprovenKeyOf(record); got != nil {
		t.Errorf("unproven key of a row with no report = %+v, want none", got)
	}

	report := backup.DevStripReport{
		Principals: nil, OtherPrincipals: 0, OtherCounts: nil, Classes: nil, Approvers: nil, Warnings: nil,
		PreBackupFound: nil, NotHeld: nil, UnprovenKey: nil, ErrorCode: "",
		HeldUnits: nil, MoreHeldUnits: false,
		Jobs: nil, LeftOutJobs: nil, Runners: nil, Shreds: nil, IssuerKeys: nil, Notifications: nil, Retractions: nil,
	}
	record.DevReport = &report

	if got := unprovenKeyOf(record); got != nil {
		t.Errorf("unproven key of a restore that proved it = %+v, want none", got)
	}

	report.UnprovenKey = &backup.UnprovenKey{WrapperID: "kek-1", ItemKeys: 2}

	got, err := json.Marshal(unprovenKeyOf(record))
	if err != nil {
		t.Fatalf("encode the unproven key: %v", err)
	}

	if want := `{"wrapperID":"kek-1","itemKeys":2}`; string(got) != want {
		t.Errorf("unproven key = %s, want %s", got, want)
	}
}
