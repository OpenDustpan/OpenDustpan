package dustpan

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/logsink"
	"opendustpan.org/opendustpan/pkg/secret"
)

// ownerLog records which owner did each kind of work.
type ownerLog struct {
	mu     sync.Mutex
	owners map[string]map[string]bool
}

func (l *ownerLog) note(what, owner string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.owners[what] == nil {
		l.owners[what] = map[string]bool{}
	}

	l.owners[what][owner] = true
}

// work returns the names of the work so far.
func (l *ownerLog) work() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Sorted(maps.Keys(l.owners))
}

// all returns the owners of all work so far.
func (l *ownerLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	all := map[string]bool{}
	for _, m := range l.owners {
		maps.Copy(all, m)
	}

	return slices.Sorted(maps.Keys(all))
}

// ownerOps records the owner of each claim and each heartbeat.
type ownerOps struct {
	*sqlite.DurableOperations

	log *ownerLog
}

func (o ownerOps) Claim(ctx context.Context, req durable.ClaimRequest) (durable.Operation, error) {
	for _, kind := range req.Kinds {
		o.log.note("claim "+string(kind), req.Owner)
	}

	return o.DurableOperations.Claim(ctx, req)
}

func (o ownerOps) Beat(ctx context.Context, owner string, lease time.Duration) error {
	o.log.note("heartbeat", owner)

	return o.DurableOperations.Beat(ctx, owner, lease)
}

// portOf gives the port P to the server.
type portOf[P any] struct{ port P }

// DurableOperationsPort returns the port.
func (p portOf[P]) DurableOperationsPort() P { return p.port }

// innerStore is the store below ownerStore. The method of portOf is less deep
// than the one of the store, so the server finds the port of portOf.
type innerStore struct{ *sqlite.Store }

// ownerStore is the store of a server that records the owners of its work.
type ownerStore struct {
	innerStore
	portOf[durable.Store]

	log *ownerLog
}

func (s ownerStore) AcquireSinkLease(
	ctx context.Context, sink, holder string, ttl time.Duration,
) (durable.Claim, error) {
	s.log.note("sink lease", holder)

	return s.Store.AcquireSinkLease(ctx, sink, holder, ttl)
}

// dropSink accepts every record.
type dropSink struct{}

func (dropSink) Write(context.Context, []logsink.Record) error { return nil }
func (dropSink) Close() error                                  { return nil }

// ownerWork lists the work of a worker that names an owner.
func ownerWork() []string {
	return []string{
		"claim audit-chain-migration", "claim backup", "claim inactivity-disable", "claim restore",
		"claim store-check", "heartbeat", "sink lease",
	}
}

// ownerServerOptions returns the options of a full server over store.
func ownerServerOptions(t *testing.T, store ownerStore) []Option {
	t.Helper()

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	authn, err := identity.NewStaticToken("admin", muxTestToken)
	if err != nil {
		t.Fatalf("authenticator: %v", err)
	}

	return []Option{
		WithInstallation("test"), WithNamespaceStore(store), WithStackStore(store), WithUpdateStore(store),
		WithCheckpointStore(store), WithEventStore(store), WithSecretKeyStore(store), WithSecretWrapper(wrapper),
		WithWorkspaceStore(store), WithStateStore(store), WithBlobStore(blobs), WithInventoryReader(store),
		WithAuthenticator(authn), WithListenAddr("127.0.0.1:0"), WithAuditChain(audit.ChainOn),
		WithSettings(store.SettingStore(), access.SettingDeclarations(), nil),
	}
}

// runForOwner runs a server with extra until each work of ownerWork ran, and
// returns the one owner of all of it.
func runForOwner(t *testing.T, extra ...Option) string {
	t.Helper()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	target, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open backup target: %v", err)
	}

	log := &ownerLog{mu: sync.Mutex{}, owners: map[string]map[string]bool{}}
	ops := ownerOps{DurableOperations: st.DurableOperations(), log: log}
	store := ownerStore{Store: st, port: ops, log: log}

	opts := append(ownerServerOptions(t, store),
		WithDurableStore(ops), WithBackupTarget(target, "dir:test"),
		WithAuditSinks(audit.ShipSink{
			Sink: dropSink{}, Name: "siem", Kind: "test", Interval: 10 * time.Millisecond,
		}))

	srv, err := NewServer(append(opts, extra...)...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- srv.Run(ctx) }()

	waitCtx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()

	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()

	for {
		work := log.work()

		missing := slices.DeleteFunc(ownerWork(), func(w string) bool { return slices.Contains(work, w) })
		if len(missing) == 0 {
			break
		}

		if waitCtx.Err() != nil {
			t.Errorf("work that did not run: %v; work that ran: %v", missing, work)

			break
		}

		select {
		case <-waitCtx.Done():
		case <-poll.C:
		}
	}

	cancel()

	if runErr := <-done; runErr != nil {
		t.Fatalf("run: %v", runErr)
	}

	owners := log.all()
	if len(owners) != 1 {
		t.Fatalf("owners of one process = %q, want one", owners)
	}

	return owners[0]
}

// TestOneOwnerForEachProcess proves that every runner, the heartbeat and the
// sink lease of one server use one owner: the instance ID of the program, or
// a random ID that differs between two servers.
func TestOneOwnerForEachProcess(t *testing.T) {
	t.Parallel()

	if got := runForOwner(t, WithInstanceID("ins-of-the-program")); got != "ins-of-the-program" {
		t.Errorf("owner = %q, want the instance ID of the program", got)
	}

	first, second := runForOwner(t), runForOwner(t, WithInstanceID(""))
	if !strings.HasPrefix(first, "ins-") || !strings.HasPrefix(second, "ins-") || first == second {
		t.Errorf("owners of two servers with no instance ID = %q and %q, want two random IDs", first, second)
	}
}
