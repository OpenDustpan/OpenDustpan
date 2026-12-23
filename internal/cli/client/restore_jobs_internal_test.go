package client

import (
	"strings"
	"testing"
)

// TestWriteRestoredJobs proves what the command prints for the jobs that a
// restore ended, and that it names the next step for a locked workspace.
func TestWriteRestoredJobs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		jobs *RestoredJobs
		want string
	}{
		{"none", nil, ""},
		{
			"no lock", &RestoredJobs{Canceled: 2, Failed: 0, LockedWorkspaces: 0},
			"jobs that the restore ended: 2 before their change began, 0 after it began\n",
		},
		{
			"a lock", &RestoredJobs{Canceled: 0, Failed: 1, LockedWorkspaces: 1},
			"jobs that the restore ended: 0 before their change began, 1 after it began\n" +
				"workspaces locked by a restore: 1. Examine the resources of each one, then force-unlock it.\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var out strings.Builder
			if err := writeRestoredJobs(&out, tc.jobs); err != nil {
				t.Fatalf("write: %v", err)
			}

			if out.String() != tc.want {
				t.Fatalf("output = %q, want %q", out.String(), tc.want)
			}
		})
	}
}
