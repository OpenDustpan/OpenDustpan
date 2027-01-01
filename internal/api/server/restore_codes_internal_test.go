package server

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/backup"
)

// TestRestoreErrorCodesAreInTheCatalog proves that each code that a restore
// row can hold is in the error catalog, so a client finds its meaning.
func TestRestoreErrorCodesAreInTheCatalog(t *testing.T) {
	t.Parallel()

	for _, code := range backup.RestoreErrorCodes() {
		if _, ok := errcode.Lookup(string(code)); !ok {
			t.Errorf("restore error code %q is not in the catalog", code)
		}
	}
}

// TestRestoreAnswerCarriesTheErrorCode proves that the restore answer shows
// the code that the row stores, and no code for a row with no report.
func TestRestoreAnswerCarriesTheErrorCode(t *testing.T) {
	t.Parallel()

	var record backup.RestoreRecord

	if got := errorCodeOf(record); got != "" {
		t.Fatalf("errorCodeOf of a row with no report = %q, want empty", got)
	}

	report := backup.DevStripReport{
		LeftOutJobs:     nil,
		Principals:      nil,
		OtherPrincipals: 0,
		OtherCounts:     nil,
		Classes:         nil,
		Approvers:       nil,
		Warnings:        nil,
		PreBackupFound:  nil,
		NotHeld:         nil,
		UnprovenKey:     nil,
		HeldUnits:       nil, MoreHeldUnits: false,
		Runners:       nil,
		Shreds:        nil,
		IssuerKeys:    nil,
		Notifications: nil,
		Retractions:   nil,
		ErrorCode:     backup.CodeLiveBlobsMissing,
		Jobs:          nil,
	}
	record.DevReport = &report

	if got := errorCodeOf(record); got != string(backup.CodeLiveBlobsMissing) {
		t.Fatalf("errorCodeOf = %q, want %q", got, backup.CodeLiveBlobsMissing)
	}

	if got := summarizeRestore(record).ErrorCode; got != string(backup.CodeLiveBlobsMissing) {
		t.Fatalf("summary errorCode = %q, want %q", got, backup.CodeLiveBlobsMissing)
	}
}

// TestUncheckedRestoreAnswer shows the recovery code to an operator even
// when the stored report has the specific cause of the failure.
func TestUncheckedRestoreAnswer(t *testing.T) {
	t.Parallel()

	var record backup.RestoreRecord
	var report backup.DevStripReport

	record.State, record.DataUnchecked = backup.RestoreFailed, true
	report.ErrorCode = backup.CodeNoWorkingBreakGlass
	record.DevReport = &report

	if got := summarizeRestore(record).ErrorCode; got != errcode.RestoreDataUnchecked {
		t.Fatalf("summary errorCode = %q, want %q", got, errcode.RestoreDataUnchecked)
	}

	report.ErrorCode = backup.CodeDataNotChecked
	if got := summarizeRestore(record).ErrorCode; got != errcode.RestoreDataNotChecked {
		t.Fatalf("stopped restore errorCode = %q, want %q", got, errcode.RestoreDataNotChecked)
	}
}

// TestRestoreAnswerRefusesAHostileStoredCode sends stored codes that a
// restore never writes to the answer directly, as if the row came from
// another version or a changed report. Each answers the generic catalog
// code, and the stored string is not shown.
func TestRestoreAnswerRefusesAHostileStoredCode(t *testing.T) {
	t.Parallel()

	for _, stored := range []backup.RestoreErrorCode{
		"restore.made-up", "server.internal\r\nINFO forged", "<script>", "restore.live-blobs-damaged ",
	} {
		report := backup.DevStripReport{
			LeftOutJobs:     nil,
			Principals:      nil,
			OtherPrincipals: 0,
			OtherCounts:     nil,
			Classes:         nil,
			Approvers:       nil,
			Warnings:        nil,
			PreBackupFound:  nil,
			NotHeld:         nil,
			UnprovenKey:     nil,
			HeldUnits:       nil, MoreHeldUnits: false,
			Runners:       nil,
			Shreds:        nil,
			IssuerKeys:    nil,
			Notifications: nil,
			Retractions:   nil,
			ErrorCode:     stored,
			Jobs:          nil,
		}

		var record backup.RestoreRecord

		record.DevReport = &report

		if got := errorCodeOf(record); got != errcode.ServerInternal {
			t.Errorf("errorCodeOf of the stored code %q = %q, want %q", stored, got, errcode.ServerInternal)
		}

		if got := summarizeRestore(record).ErrorCode; got != errcode.ServerInternal {
			t.Errorf("summary errorCode of the stored code %q = %q, want %q", stored, got, errcode.ServerInternal)
		}
	}
}

// TestRestoreAnswerCarriesTheCleanupWaits proves that the restore answer
// shows the count and the reason of the cleanup waits that the row stores,
// with the effective limit, also for a row with no wait.
func TestRestoreAnswerCarriesTheCleanupWaits(t *testing.T) {
	t.Parallel()

	var record backup.RestoreRecord

	if got, err := cleanupOf(record); err != nil || got != (restoreCleanupJSON{Deferrals: 0, Limit: 10, LastWait: ""}) {
		t.Fatalf("cleanupOf of a row with no wait = %+v, %v, want 0 of 10", got, err)
	}

	record.CleanupDeferrals = 3
	record.CleanupWait = "a database session holds a lock on the old data"

	want := restoreCleanupJSON{Deferrals: 3, Limit: 10, LastWait: record.CleanupWait}
	if got, err := cleanupOf(record); err != nil || got != want {
		t.Fatalf("cleanupOf = %+v, %v, want %+v", got, err, want)
	}
}

// TestRestoreAnswerNamesTheLeftOutJobs proves that the answer of a restore names the
// jobs that the backup left out, and holds no list for a restore with none.
func TestRestoreAnswerNamesTheLeftOutJobs(t *testing.T) {
	t.Parallel()

	var (
		report backup.DevStripReport
		record backup.RestoreRecord
	)

	record.DevReport = &report

	if got, err := restoreAnswerOf(record); err != nil || got.LeftOutJobs != nil {
		t.Fatalf("restoreAnswerOf with no left out job = %+v, %v, want no list", got.LeftOutJobs, err)
	}

	var one backup.LeftOutJob

	one.ID, one.UnitID = "job-dmg1", "unt-1"
	report.LeftOutJobs = &backup.LeftOutJobs{Count: 1, Jobs: []backup.LeftOutJob{one}}

	got, err := restoreAnswerOf(record)
	if err != nil || got.LeftOutJobs == nil || got.LeftOutJobs.Count != 1 ||
		!slices.Equal(got.LeftOutJobs.Jobs, report.LeftOutJobs.Jobs) {
		t.Fatalf("restoreAnswerOf = %+v, %v, want the job job-dmg1", got.LeftOutJobs, err)
	}
}
