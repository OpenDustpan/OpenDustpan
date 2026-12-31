package dustpan

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// notifyWiringSettings returns the settings of a server with a SQLite store
// that serves the sinks, the principals and the audit entries, and the
// authorizer that denies all but administrators.
func notifyWiringSettings(t *testing.T) *settings {
	t.Helper()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})

	cfg := defaultSettings()
	cfg.logger = slog.New(slog.DiscardHandler)
	cfg.namespaceStore = st
	cfg.sinks.store = st.Notifications()
	cfg.authorizer = identity.AdminOnly{}

	return cfg
}

// TestProductionNotifyReaderStartsTheDispatcher checks that a server with a
// sink store and no WithNotifyReader builds its own Reader from the principal
// store, the namespace service, the authorizer and the shared denial limiter,
// and starts the dispatcher with it. The server does not start the dispatcher
// when it has no sink store.
func TestProductionNotifyReaderStartsTheDispatcher(t *testing.T) {
	t.Parallel()

	t.Run("the server builds the reader", checkServerBuildsReader)
	t.Run("a Reader that the caller set stays", checkCallerReaderStays)
	t.Run("no sink store gives no dispatcher", checkNoSinkStoreNoDispatcher)
	t.Run("no authorizer is a start error", checkNoAuthorizerFails)
}

// notifyWiringMetrics returns the metrics of a wiring test.
func notifyWiringMetrics() *metrics.ServerMetrics {
	return metrics.NewServerMetrics("test", time.Unix(1_700_000_000, 0))
}

func checkServerBuildsReader(t *testing.T) {
	t.Parallel()

	var svc services

	cfg := notifyWiringSettings(t)

	out, err := assembleWorkers(cfg, svc, notifyWiringMetrics())
	if err != nil {
		t.Fatalf("assembleWorkers = %v", err)
	}

	if out.notifier == nil {
		t.Fatal("notifier = nil, want the dispatcher of the production reader")
	}

	if _, ok := cfg.sinks.reader.(*notifyReader); !ok {
		t.Fatalf("reader = %T, want the production *notifyReader", cfg.sinks.reader)
	}
}

func checkCallerReaderStays(t *testing.T) {
	t.Parallel()

	var svc services

	cfg := notifyWiringSettings(t)
	cfg.sinks.reader = stubReader{}

	if _, err := assembleWorkers(cfg, svc, notifyWiringMetrics()); err != nil {
		t.Fatalf("assembleWorkers = %v", err)
	}

	if _, ok := cfg.sinks.reader.(stubReader); !ok {
		t.Fatalf("reader = %T, want the Reader that the caller set", cfg.sinks.reader)
	}
}

func checkNoSinkStoreNoDispatcher(t *testing.T) {
	t.Parallel()

	var svc services

	cfg := notifyWiringSettings(t)
	cfg.sinks.store = nil

	out, err := assembleWorkers(cfg, svc, notifyWiringMetrics())
	if err != nil {
		t.Fatalf("assembleWorkers = %v", err)
	}

	if out.notifier != nil || cfg.sinks.reader != nil {
		t.Fatalf("notifier = %v, reader = %v; want none without a sink store", out.notifier, cfg.sinks.reader)
	}
}

func checkNoAuthorizerFails(t *testing.T) {
	t.Parallel()

	var svc services

	cfg := notifyWiringSettings(t)
	cfg.authorizer = nil

	if _, err := assembleWorkers(cfg, svc, notifyWiringMetrics()); !errors.Is(err, errNilAuthorizer) {
		t.Fatalf("assembleWorkers without authorizer = %v, want errNilAuthorizer", err)
	}
}

// countingRunner counts the calls of Run.
type countingRunner struct {
	mu   sync.Mutex
	runs int
	done chan struct{}
}

func (c *countingRunner) Run(ctx context.Context) {
	c.mu.Lock()
	c.runs++
	c.mu.Unlock()

	close(c.done)
	<-ctx.Done()
}

func (c *countingRunner) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.runs
}

// TestNotifyDispatcherStartsInTheWorkerOnly checks that a process with only the
// api component does not run the dispatcher, and that a process with the
// worker component does.
func TestNotifyDispatcherStartsInTheWorkerOnly(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		components Components
		wantRuns   int
	}{
		"the api component only":    {components: Components{api: true, worker: false}, wantRuns: 0},
		"the worker component only": {components: Components{api: false, worker: true}, wantRuns: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			runner := &countingRunner{mu: sync.Mutex{}, runs: 0, done: make(chan struct{})}
			ctx, cancel := context.WithCancel(t.Context())

			srv := sweepChainServer(t, &bytes.Buffer{}, nil, nil, nil)
			srv.notifyDispatcher = runner
			srv.components = tc.components

			var sweeps sync.WaitGroup

			if err := srv.startBackground(ctx, &sweeps); err != nil {
				t.Fatalf("startBackground = %v", err)
			}

			if tc.wantRuns > 0 {
				<-runner.done
			}

			cancel()
			sweeps.Wait()

			if got := runner.count(); got != tc.wantRuns {
				t.Fatalf("dispatcher runs = %d, want %d", got, tc.wantRuns)
			}
		})
	}
}

// TestNotifyDenialsWriteTheEntryOfARefusal checks that the denial writer of the
// production reader writes one denied entry for each reason that names the principal, the
// action and the object, in the scope of the installation, and never the
// server as the subject. Layer: the adapter of the shared denial recorder.
// Remove the Record call of Deny and this test fails.
func TestNotifyDenialsWriteTheEntryOfARefusal(t *testing.T) {
	t.Parallel()

	cfg := notifyWiringSettings(t)

	store, ok := cfg.namespaceStore.(*sqlite.Store)
	if !ok {
		t.Fatalf("namespace store = %T, want *sqlite.Store", cfg.namespaceStore)
	}

	rec, err := refusal.New(nil, store, nil, cfg.logger, nil)
	if err != nil {
		t.Fatalf("refusal.New = %v", err)
	}

	denials := notifyDenials{rec: rec.WithLimiter(cfg.denialLimiter).WithSurface(notifyReaderSurface)}

	who := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: "prn-reader", DisplayName: "",
		Admin: false, TokenID: "", TokenExpiresAt: time.Time{}, Kind: identity.KindPerson, Credential: "",
		JobID: "",
	}

	if err = denials.Deny(t.Context(), who, "notification:read", identity.ServerObject(), reasonNoGrant); err != nil {
		t.Fatalf("Deny = %v", err)
	}

	if err = denials.Deny(t.Context(), who, "notification:read", identity.ServerObject(), reasonAddress); err != nil {
		t.Fatalf("Deny for the allowlist = %v", err)
	}

	mine := entriesOf(t, store, "prn-reader")
	if len(mine) != 2 || mine[0].Reason == mine[1].Reason {
		t.Fatalf("entries of prn-reader = %+v, want one denied entry for each reason", mine)
	}

	for _, e := range mine {
		if e.Outcome != audit.OutcomeDenied || e.Action != "notification:read" ||
			e.Object != identity.ServerObject().String() {
			t.Fatalf("entry = %+v, want a denied entry of prn-reader for notification:read on the installation", e)
		}
	}
}

// entriesOf returns the audit entries of the installation whose subject is
// subject.
func entriesOf(t *testing.T, store *sqlite.Store, subject string) []audit.Entry {
	t.Helper()

	got, err := store.List(t.Context(), audit.ServerScope, audit.Page{Size: 10, Before: 0})
	if err != nil {
		t.Fatalf("List = %v", err)
	}

	var out []audit.Entry

	for i := range got.Entries {
		if got.Entries[i].Subject == subject {
			out = append(out, got.Entries[i])
		}
	}

	return out
}
