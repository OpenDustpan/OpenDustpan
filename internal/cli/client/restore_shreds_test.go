package client_test

import (
	"bytes"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli/client"
)

// TestRestorePrintsTheShreds proves that the command prints what the restore
// purged and redacted again, and the records of the backup that it stopped. The
// test sets the admin token, so it cannot run in parallel.
func TestRestorePrintsTheShreds(t *testing.T) {
	t.Setenv(client.AdminTokenEnvVar, "test-token")

	const (
		again = "removed again after the restore: 1 stacks and workspaces (purged), " +
			"2 file sets, plans and log versions (redacted)"
		stopped = "that have no effect: 3\nThe server removes nothing for them."
	)

	cases := []struct{ name, more, want, not string }{
		{name: "none", more: "", want: "", not: "again after"},
		{
			name: "again", want: again, not: "that have no effect:",
			more: `,"shreds":{"purgedUnits":1,"redactedItems":2,"stoppedRecords":0}`,
		},
		{
			name: "stopped", want: stopped, not: "again after",
			more: `,"shreds":{"purgedUnits":0,"redactedItems":0,"stoppedRecords":3}`,
		},
	}

	for _, tc := range cases {
		srv := serveRestoreAnswer(t, "succeeded", tc.more)

		var stdout, stderr bytes.Buffer

		err := client.RestoreCommand(
			t.Context(),
			[]string{"--server", srv.URL, "--backup", "bkp-aaa"},
			&stdout,
			&stderr,
		)
		if err != nil {
			t.Fatalf("%s: restore = %v", tc.name, err)
		}

		if !strings.Contains(stdout.String(), tc.want) || strings.Contains(stdout.String(), tc.not) {
			t.Errorf("%s: output = %q, want %q and not %q", tc.name, stdout.String(), tc.want, tc.not)
		}
	}
}
