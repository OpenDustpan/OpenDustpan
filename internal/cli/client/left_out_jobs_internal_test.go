package client

import (
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestWriteLeftOutJobsPrintsCleanLines proves that the output names each job,
// that no job prints no line, and that a hostile answer adds no line and no
// control character to the terminal.
func TestWriteLeftOutJobsPrintsCleanLines(t *testing.T) {
	t.Parallel()

	one := backup.LeftOutJob{
		ID: "job-1", Namespace: "acme", UnitID: "ws-1", State: "failed", Reason: "the body is not JSON",
		CreatedAt: time.Time{}, EndedAt: time.UnixMilli(1_700_000_000_000),
	}
	hostile := one
	hostile.ID, hostile.Reason = "job-2\r\n\x1b[2J", "x); job job-real of unit ws-9 (y"

	for name, tt := range map[string]struct {
		left *backup.LeftOutJobs
		want string
	}{
		"no list": {nil, ""},
		"two jobs": {
			&backup.LeftOutJobs{Count: 2, Jobs: []backup.LeftOutJob{one, hostile}},
			leftOutHead + "job job-1 of unit ws-1 in namespace acme, failed at 2023-11-14T22:13:20Z " +
				"(the body is not JSON); job job-2????2J of unit ws-1 in namespace acme, failed at " +
				"2023-11-14T22:13:20Z (" + backup.ReasonNotKnown + ")\n",
		},
	} {
		var out strings.Builder

		if err := writeLeftOutJobs(&out, tt.left); err != nil || out.String() != tt.want {
			t.Errorf("%s: writeLeftOutJobs = %v with %q, want %q", name, err, out.String(), tt.want)
		}
	}
}

// TestRestoreOutputNamesTheLeftOutJobs proves that the output of a restore holds the
// lines of the jobs that the backup left out.
func TestRestoreOutputNamesTheLeftOutJobs(t *testing.T) {
	t.Parallel()

	var (
		out strings.Builder
		doc RestoreStatusResponse
		one backup.LeftOutJob
	)

	one.ID, one.UnitID, one.Namespace, one.State = "job-dmg1", "unt-1", "acme", "failed"
	doc.LeftOutJobs = &backup.LeftOutJobs{Count: 1, Jobs: []backup.LeftOutJob{one}}

	err := writeRestoreWarnings(&out, nil, doc)
	if err != nil || !strings.Contains(out.String(), leftOutHead+"job job-dmg1 of unit unt-1") {
		t.Fatalf("writeRestoreWarnings = %v with %q, want the job job-dmg1", err, out.String())
	}
}
