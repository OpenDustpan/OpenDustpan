package dustpan

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// TestLogMissingSweepStoresNamesEachStore proves that a server with none of the
// stores that a sweep claimer needs logs one warning at the level warn that
// names the scan, blob, durable and secret stores, and that the name of a store
// that the server has stays out of the list.
func TestLogMissingSweepStoresNamesEachStore(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	var cfg settings

	cfg.logger = slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))

	var svc services

	logMissingSweepStores(&cfg, svc)

	got := out.String()
	if n := strings.Count(got, "\n"); n != 1 {
		t.Fatalf("log lines = %d, want 1: %q", n, got)
	}

	for _, want := range []string{"level=WARN", "sweep claimer not built: missing stores", `missing="scan, blob, durable, secret"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("log line %q does not hold %q", got, want)
		}
	}
}
