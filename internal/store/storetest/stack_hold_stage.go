package storetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/pulumijournal"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/stack/stacktest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const heldUpdateID = "up-1"

// JournalWriterFixture supplies the stores of the journaled stack and a scoped release.
type JournalWriterFixture struct {
	Namespaces namespace.Store
	Rows       stack.JournalStore
	Store      HoldServiceStore
	Backup     bool
}

// CheckHeldJournalWriter stages a real journal build through the scoped
// filesystem writer, then reads the committed checkpoint through Export.
func CheckHeldJournalWriter(
	t *testing.T,
	f StackHoldFixture,
	cfg *stack.UpdatesConfig,
	fixture JournalWriterFixture,
) {
	t.Helper()
	in := seedHeldJournal(t, f.Seed)
	f.Seed("UPDATE updates SET version = 2, lease_expires_at_ms = 9999999999999 WHERE id = 'up-1'")
	f.Seed("INSERT INTO collections(id,namespace,name_key,name,created_at_ms) VALUES ('col-a','acme','web','web',1)")
	f.Seed(
		"INSERT INTO collection_members(unit_id,namespace,collection_key,assigned_at_ms) VALUES ('stk-a','acme','web',1)",
	)
	guard := blobguardtest.NewLeases(time.Now)
	configureHeldReplay(t, cfg, fixture.Namespaces, fixture.Rows, guard)
	batch := seedHeldBlob(t, cfg.Blobs, f.Seed)
	ctx := t.Context()
	ref, err := in.StackTarget()
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := stack.NewUpdates(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	checkUnboundReplay(t, ordinary, ref)
	service := heldWriterService(t, fixture.Store, in, cfg)
	refused := service.Release(stack.WithJob(ctx, releaseJob), in)
	if !errors.Is(refused, stack.ErrJobWrite) {
		t.Fatalf("job replay: %v", refused)
	}
	f.Fault(true)
	err = service.Release(ctx, in)
	f.Fault(false)
	if err == nil || !strings.Contains(err.Error(), "injected fault") {
		t.Fatalf("publication rollback: %v", err)
	}
	assertVisibleHolds(t, fixture.Store, seededHolds)
	checkBatchBlob(t, cfg.Blobs, batch, nil)
	if _, readErr := cfg.Checkpoints.CheckpointByUpdate(ctx, ref, heldUpdateID); !errors.Is(readErr, stack.ErrNoState) {
		t.Fatalf("checkpoint after failure: %v", readErr)
	}
	if fixture.Backup {
		guard.Start(blobguard.Work{Kind: blobguard.Backup, ID: "bkp-1"})
		defer guard.End()
	}
	checkReleaseKey(t, f.Keys, func(ctx context.Context) error { return service.Release(ctx, in) })
	assertVisibleHolds(t, fixture.Store, 0)
	want := blob.ErrNotFound
	if fixture.Backup {
		want = nil
	}
	checkBatchBlob(t, cfg.Blobs, batch, want)
	checkReplayExport(t, ordinary, ref)
}

func configureHeldReplay(
	t *testing.T,
	cfg *stack.UpdatesConfig,
	ns namespace.Store,
	rows stack.JournalStore,
	guard blobguard.Leases,
) {
	t.Helper()
	bl, err := fs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := bl.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	cfg.Blobs = bl
	cfg.BlobGuard = guard
	cfg.CheckpointSweep = stacktest.CheckpointSweep(t)
	cfg.Membership = stacktest.PlacedAll()
	cfg.Sealer = secrettest.NewMemorySealer()
	cfg.Refusals = stacktest.NewRefusals()
	cfg.Namespaces, err = namespace.NewService(namespace.Config{Store: ns, Now: nil, Installation: "eu-west"})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Journal, err = stack.NewJournalEntries(bl, rows, pulumijournal.Verifier{}, 0, cfg.Refusals)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Replayer = pulumijournal.NewReplayer(time.Now, "")
}

func seedHeldBlob(t *testing.T, bl blob.Store, seed func(string, ...any)) blob.Key {
	t.Helper()
	const key blob.Key = "namespaces/ns-a/pulumi/stk-a/up-1/journal/1-attempta"
	data := []byte(
		`{"entries":[{"version":1,"kind":0,"sequenceID":1,"operationID":1,"removeOld":null,"removeNew":null},{"version":1,"kind":1,"sequenceID":2,"operationID":1,"removeOld":null,"removeNew":null,"state":{"urn":"urn:pulumi:dev::web::t:mod:T::a","custom":true,"type":"t:mod:T","id":"a"}}]}`,
	)
	if err := bl.Put(t.Context(), key, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	seed(
		"UPDATE update_journal SET size = $1, sha256 = $2, sequence_ids = '[1,2]' WHERE arrival = 1",
		len(data),
		sum[:],
	)
	return key
}

func checkBatchBlob(t *testing.T, bl blob.Store, key blob.Key, want error) {
	t.Helper()
	r, err := bl.Get(t.Context(), key)
	if err == nil {
		_, readErr := io.Copy(io.Discard, r)
		if closeErr := r.Close(); closeErr != nil || readErr != nil {
			t.Fatal(errors.Join(readErr, closeErr))
		}
	}
	if !errors.Is(err, want) {
		t.Fatalf("read journal blob = %v, want %v", err, want)
	}
}

func checkUnboundReplay(t *testing.T, ordinary *stack.Updates, ref stack.Ref) {
	t.Helper()
	denied := ordinary.FenceHeldUnit(t.Context(), ref, stack.ID(idleStackID))
	if !errors.Is(denied, stack.ErrMissingDependency) {
		t.Fatalf("unbound journal writer: %v", denied)
	}
}

func checkReplayExport(t *testing.T, ordinary *stack.Updates, ref stack.Ref) {
	t.Helper()
	saved, err := ordinary.Export(t.Context(), ref)
	if err != nil || saved.Update != heldUpdateID ||
		!bytes.Contains(saved.Deployment, []byte("urn:pulumi:dev::web::t:mod:T::a")) {
		t.Fatalf("export after publication: %v", err)
	}
}

func heldWriterService(
	t *testing.T,
	store HoldServiceStore,
	in *changehold.Release,
	cfg *stack.UpdatesConfig,
) *changeholdsvc.AuthorizedService {
	t.Helper()
	var ws workspace.Config
	guard := changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: store}
	svc := changeholdsvc.NewReleaseServiceWithJournal(guard, &ws, store, cfg)
	in.Principal.Admin = false
	if err := svc.Release(t.Context(), in); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("unprivileged replay: %v", err)
	}
	in.Principal.Admin = true
	missing := changeholdsvc.NewReleaseService(guard, &ws, store)
	if err := missing.Release(t.Context(), in); !errors.Is(err, stack.ErrUpdateConflict) {
		t.Fatalf("release without writer: %v", err)
	}
	assertVisibleHolds(t, store, seededHolds)
	// The service owns its configuration, even if the caller reuses cfg.
	cfg.Journal = nil
	return svc
}

// CheckDirectStackWithWriter verifies that configuring replay does not
// require blob access for an active update with no pending batches.
func CheckDirectStackWithWriter(t *testing.T, s HoldServiceStore, f StackHoldFixture) {
	t.Helper()
	in := SeedIdleStack(t, f.Seed)
	f.Seed("UPDATE updates SET status = 'running', version = 2, ended_at_ms = 0, journal_version = 1 WHERE id = 'up-1'")
	in.Principal.Admin = true
	var ws workspace.Config
	var writer stack.UpdatesConfig
	service := changeholdsvc.NewReleaseServiceWithJournal(
		changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: s},
		&ws,
		s,
		&writer,
	)
	checkReleaseKey(t, f.Keys, func(ctx context.Context) error { return service.Release(ctx, in) })
	ref, err := in.StackTarget()
	if err != nil {
		t.Fatal(err)
	}
	checkCanceledWriter(t, s, ref)
	checkStackReleaseCounts(t, s, 0, 1)
}
