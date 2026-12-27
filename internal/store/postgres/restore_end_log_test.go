package postgres_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestRestoreEndLogsTheWaitOfAChainChange proves that the log says why the
// installation stays in maintenance mode after a restore.
func TestRestoreEndLogsTheWaitOfAChainChange(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	s, _ := openUnitStateStoreWithLogger(t, slog.New(slog.NewTextHandler(&logs, nil)))

	id := storetest.EndRestoreWhileAChangeWaits(t, s)

	want := "a change of the audit chain waits"
	if got := logs.String(); !strings.Contains(got, want) || !strings.Contains(got, "restore_id="+id.String()) {
		t.Fatalf("log = %q, want %q with the ID %s", got, want, id)
	}
}
