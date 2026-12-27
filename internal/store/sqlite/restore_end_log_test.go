package sqlite_test

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestRestoreEndLogsTheWaitOfAChainChange proves that the log says why the
// installation stays in maintenance mode after a restore.
func TestRestoreEndLogsTheWaitOfAChainChange(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	path := filepath.Join(t.TempDir(), "dustpan.db")
	s := openWith(t, path, sqlite.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))

	id := storetest.EndRestoreWhileAChangeWaits(t, s)

	want := "a change of the audit chain waits"
	if got := logs.String(); !strings.Contains(got, want) || !strings.Contains(got, "restore_id="+id.String()) {
		t.Fatalf("log = %q, want %q with the ID %s", got, want, id)
	}
}
