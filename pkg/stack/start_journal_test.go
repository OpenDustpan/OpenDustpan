package stack_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/stack/stacktest"
)

// TestStartByPreviewStoresJournalVersionZero checks that StartBy stores and
// returns journal version 0 for a preview and a dry run, and keeps the
// offered version for a mutating update.
func TestStartByPreviewStoresJournalVersionZero(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		plan           stack.Plan
		offeredVersion int64
		wantVersion    int64
	}{
		{
			name: "a preview stores journal version 0",
			plan: stack.Plan{
				Kind:         stack.KindPreview,
				DryRun:       false,
				CreatedBy:    "",
				RestoredFrom: 0,
				GitHead:      "",
			},
			offeredVersion: 2,
			wantVersion:    0,
		},
		{
			name: "a dry run update stores journal version 0",
			plan: stack.Plan{
				Kind:         stack.KindUpdate,
				DryRun:       true,
				CreatedBy:    "",
				RestoredFrom: 0,
				GitHead:      "",
			},
			offeredVersion: 2,
			wantVersion:    0,
		},
		{
			name: "a mutating update keeps the offered journal version",
			plan: stack.Plan{
				Kind:         stack.KindUpdate,
				DryRun:       false,
				CreatedBy:    "",
				RestoredFrom: 0,
				GitHead:      "",
			},
			offeredVersion: 2,
			wantVersion:    2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkStartJournalVersion(t, tc.plan, tc.offeredVersion, tc.wantVersion)
		})
	}
}

// checkStartJournalVersion creates an update from plan, starts it with the
// offered version, and checks that the started and the stored update carry
// the wanted journal version.
func checkStartJournalVersion(t *testing.T, plan stack.Plan, offered, want int64) {
	t.Helper()

	svc, ref := newStartJournalFixture(t)

	ctx := t.Context()

	u, err := svc.Create(ctx, ref, plan)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	started, err := svc.StartBy(
		ctx, ref, u.ID, stack.StartedBy{TokenID: "", JobID: ""}, offered,
	)
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	if started.Update.JournalVersion != want {
		t.Fatalf("started journal version = %d, want %d", started.Update.JournalVersion, want)
	}

	got, err := svc.Get(ctx, ref, u.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if got.JournalVersion != want {
		t.Fatalf("stored journal version = %d, want %d", got.JournalVersion, want)
	}
}

// newStartJournalFixture returns an Updates service with one stack.
func newStartJournalFixture(t *testing.T) (*stack.Updates, stack.Ref) {
	t.Helper()

	now := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	clk := &clock{now: now, mu: sync.Mutex{}}
	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           now,
		Name:                "acme",
		PrimaryInstallation: "local",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	nsStore := &memNamespaces{ns: ns, reads: atomic.Int64{}}
	namespaces, err := namespace.NewService(
		namespace.Config{Store: nsStore, Now: clk.Now, Installation: "local"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	store := newMemUpdates()
	store.dbNow = clk.Now
	blobs := newMemBlob(clk)

	svc, err := stack.NewUpdates(stack.UpdatesConfig{
		Membership:         stacktest.PlacedAll(),
		Updates:            store,
		Checkpoints:        store,
		Events:             store,
		Namespaces:         namespaces,
		Stacks:             store,
		Blobs:              blobs,
		Refusals:           stacktest.NewRefusals(),
		Now:                clk.Now,
		MaxCheckpointBytes: 1024,
		Journal:            nil,
		Replayer:           nil,
		Sealer:             secrettest.NewMemorySealer(),
		BlobGuard:          blobguardtest.None{},
		ManualLocks:        nil,
		Tokens:             nil,
		OnDeleteWait:       nil,
		Logger:             nil,
	})
	if err != nil {
		t.Fatalf("new updates: %v", err)
	}

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("parse ref: %v", err)
	}

	store.nsID = ns.ID
	store.addStack(ref, "stk-test")

	return svc, ref
}
