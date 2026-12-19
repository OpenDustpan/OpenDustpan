package dustpan_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/logsink/file"
)

// postgresProbeClock controls the probe time without moving the worker lease clock.
type postgresProbeClock struct {
	*postgres.Store

	now time.Time
}

func (s *postgresProbeClock) DatabaseNow(ctx context.Context) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, fmt.Errorf("read probe clock: %w", err)
	}
	return s.now, nil
}

// TestReadinessAfterPostgresWorker checks that a second server can clear the
// backlog while the API is unready. Only the database is shared.
func TestReadinessAfterPostgresWorker(t *testing.T) {
	t.Parallel()
	base := os.Getenv(postgresURLEnv)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL case", postgresURLEnv)
	}
	database := isolatedPostgresURL(t, base)
	st, err := postgres.Open(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	entries, err := st.After(t.Context(), audit.ServerScope, 0, 100)
	if err != nil || len(entries) == 0 {
		t.Fatalf("installation entries: %d, %v", len(entries), err)
	}
	start := entries[0].At.Add(301 * time.Second)
	clock := &postgresProbeClock{Store: st, now: start}
	opts := append(builtinServerOptions(t),
		dustpan.WithNamespaceStore(clock), dustpan.WithStackStore(st), dustpan.WithUpdateStore(st),
		dustpan.WithCheckpointStore(st), dustpan.WithEventStore(st), dustpan.WithSecretKeyStore(st),
		dustpan.WithWorkspaceStore(st), dustpan.WithStateStore(st), dustpan.WithInventoryReader(st),
		dustpan.WithSettings(st.SettingStore(), access.SettingDeclarations(), nil),
		dustpan.WithListener(openTestListener(t)), postgresFileSink(t))
	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := srv.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	handler := startedHandler(t, srv)

	// The start wrote the entry of the first session key: read the scope
	// again, so the worker clears each entry.
	entries = serverEntries(t, st)
	check := func(elapsed time.Duration, want int) {
		t.Helper()
		clock.now = start.Add(elapsed)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/health/ready/api", http.NoBody)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want ||
			(want == http.StatusServiceUnavailable && !strings.Contains(rec.Body.String(), `"failed":["sink-lag"]`)) {
			t.Fatalf("after %v: got %d %s, want %d", elapsed, rec.Code, rec.Body, want)
		}
	}
	check(0, http.StatusServiceUnavailable)
	runPostgresSinkWorker(t, database, len(entries))
	cursor, err := st.SinkCursor(t.Context(), "shared", audit.ServerScope)
	if err != nil || cursor != entries[len(entries)-1].Sequence {
		t.Fatalf("shared cursor = %d, %v, want %d", cursor, err, entries[len(entries)-1].Sequence)
	}
	check(time.Second, http.StatusServiceUnavailable)
	check(30*time.Second, http.StatusServiceUnavailable)
	check(31*time.Second, http.StatusOK)
}

// serverEntries returns the entries of the installation scope of st.
func serverEntries(t *testing.T, st *postgres.Store) []audit.Entry {
	t.Helper()

	entries, err := st.After(t.Context(), audit.ServerScope, 0, 100)
	if err != nil {
		t.Fatalf("installation entries: %v", err)
	}

	return entries
}

func postgresFileSink(t *testing.T) dustpan.Option {
	t.Helper()
	sink, err := file.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := sink.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	return dustpan.WithAuditSinks(
		audit.ShipSink{Sink: sink, Name: "shared", Kind: "file", Interval: 10 * time.Millisecond},
	)
}

func runPostgresSinkWorker(t *testing.T, database string, count int) {
	t.Helper()
	st, err := dustpan.OpenStore(t.Context(), database, dustpan.WithStoreInsecureTransport())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	opts := append(builtinServerOptions(t), dustpan.WithBuiltinStore(st),
		dustpan.WithSettings(st.SettingStore(), access.SettingDeclarations(), nil),
		dustpan.WithListener(openTestListener(t)), postgresFileSink(t))
	worker, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := runServer(ctx, worker)
	defer func() {
		cancel()
		if runErr := <-done; runErr != nil {
			t.Error(runErr)
		}
	}()
	waitForMetric(t, worker, `dustpan_audit_sink_entries_total{sink="shared"} `+strconv.Itoa(count))
}
