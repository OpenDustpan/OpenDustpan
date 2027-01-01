package client_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli/client"
	"opendustpan.org/opendustpan/pkg/backup"
)

// TestRestorePrintsHeldUnits checks a completed swap, including one whose
// cleanup failed. The test sets the admin token, so it cannot run in parallel.
func TestRestorePrintsHeldUnits(t *testing.T) {
	t.Setenv(client.AdminTokenEnvVar, "test-token")

	const fields = `,"heldUnits":["stk-1","ws-2"]`
	full := `,"heldUnits":[` + strings.Repeat(`"ws-1",`, backup.MaxHeldUnits-1) + `"ws-2"],"moreHeldUnits":true`

	for _, tc := range []struct {
		state, fields, want, absent string
		err                         error
	}{
		{state: "succeeded", fields: "", want: "restore rst-test", absent: "open change hold", err: nil},
		{state: "succeeded", fields: fields, want: "units with an open change hold: stk-1, ws-2", absent: "omitted", err: nil},
		{state: "failed", fields: fields, want: "stk-1, ws-2", absent: "omitted", err: client.ErrRestoreFailed},
		{state: "succeeded", fields: full, want: "ws-2 (more held units omitted)", absent: "unknown", err: nil},
		{state: "succeeded", fields: `,"heldUnits":["unsafe\\ntext"]`, want: "restore rst-test", absent: "unsafe", err: client.ErrRestoreRead},
	} {
		srv := serveRestoreAnswer(t, tc.state, tc.fields)
		var stdout, stderr bytes.Buffer
		err := client.RestoreCommand(
			t.Context(),
			[]string{"--server", srv.URL, "--backup", "bkp-aaa"},
			&stdout,
			&stderr,
		)
		if !errors.Is(err, tc.err) || !strings.Contains(stdout.String(), tc.want) ||
			strings.Contains(stdout.String(), tc.absent) {
			t.Errorf("want %q and error %v, got %q and %v", tc.want, tc.err, stdout.String(), err)
		}
	}
}
