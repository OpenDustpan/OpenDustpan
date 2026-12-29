package stack_test

import (
	"errors"
	"strings"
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
				GateBasis:    "",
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
				GateBasis:    "",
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
				GateBasis:    "",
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

// TestStartByRejectsInvalidCLIVersion checks that StartBy refuses a CLI
// version that is not a release version, and that the refused start stores
// nothing: the update stays not started. A start with no version, or with a
// release version, starts and stores the value.
func TestStartByRejectsInvalidCLIVersion(t *testing.T) {
	t.Parallel()

	// A version of the right shape that is one byte over the limit: 33 bytes.
	longVersion := "1.2." + strings.Repeat("9", 29)

	tests := []struct {
		name       string
		cliVersion string
		wantErr    bool
		wantStored string
	}{
		{name: "no version is valid", cliVersion: "", wantErr: false, wantStored: ""},
		{name: "a release version is valid", cliVersion: "3.268.0", wantErr: false, wantStored: "3.268.0"},
		{name: "two parts", cliVersion: "3.268", wantErr: true, wantStored: ""},
		{name: "an empty middle part", cliVersion: "3..0", wantErr: true, wantStored: ""},
		{name: "an empty first part", cliVersion: ".3.0", wantErr: true, wantStored: ""},
		{name: "a leading v", cliVersion: "v3.268.0", wantErr: true, wantStored: ""},
		{name: "a pre-release", cliVersion: "3.268.0-rc1", wantErr: true, wantStored: ""},
		{name: "a build suffix", cliVersion: "3.268.0+x", wantErr: true, wantStored: ""},
		{name: "33 bytes", cliVersion: longVersion, wantErr: true, wantStored: ""},
		{name: "a carriage return", cliVersion: "3.2\r68.0", wantErr: true, wantStored: ""},
		{name: "a line feed", cliVersion: "3.2\n68.0", wantErr: true, wantStored: ""},
		{name: "a nul byte", cliVersion: "3.2\x0068.0", wantErr: true, wantStored: ""},
		{name: "a space", cliVersion: " 3.268.0", wantErr: true, wantStored: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if tc.wantErr {
				checkStartRefusesCLIVersion(t, tc.cliVersion)

				return
			}

			checkStartStoresCLIVersion(t, tc.cliVersion, tc.wantStored)
		})
	}
}

// checkStartRefusesCLIVersion starts one update with cliVersion and checks
// that the start answers ErrInvalidCLIVersion and stores nothing.
func checkStartRefusesCLIVersion(t *testing.T, cliVersion string) {
	t.Helper()

	svc, ref := newStartJournalFixture(t)

	ctx := t.Context()

	plan := stack.Plan{
		Kind:         stack.KindUpdate,
		DryRun:       false,
		CreatedBy:    "",
		RestoredFrom: 0,
		GitHead:      "",
		GateBasis:    "",
	}
	u, err := svc.Create(ctx, ref, plan)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	_, err = svc.StartBy(
		ctx, ref, u.ID,
		stack.StartedBy{TokenID: "", JobID: "", CLIVersion: cliVersion, GateRevision: ""}, 0,
	)
	if !errors.Is(err, stack.ErrInvalidCLIVersion) {
		t.Fatalf("start with CLI version %q = %v, want ErrInvalidCLIVersion", cliVersion, err)
	}

	got, getErr := svc.Get(ctx, ref, u.ID)
	if getErr != nil {
		t.Fatalf("get after a refused start: %v", getErr)
	}

	if got.Status != stack.StatusNotStarted {
		t.Fatalf("update status after a refused start = %q, want %q", got.Status, stack.StatusNotStarted)
	}
}

// checkStartStoresCLIVersion starts one update with cliVersion and checks
// that the start stores wantStored.
func checkStartStoresCLIVersion(t *testing.T, cliVersion, wantStored string) {
	t.Helper()

	svc, ref := newStartJournalFixture(t)

	ctx := t.Context()

	plan := stack.Plan{
		Kind:         stack.KindUpdate,
		DryRun:       false,
		CreatedBy:    "",
		RestoredFrom: 0,
		GitHead:      "",
		GateBasis:    "",
	}
	u, err := svc.Create(ctx, ref, plan)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	started, err := svc.StartBy(
		ctx, ref, u.ID,
		stack.StartedBy{TokenID: "", JobID: "", CLIVersion: cliVersion, GateRevision: ""}, 0,
	)
	if err != nil {
		t.Fatalf("start with CLI version %q: %v", cliVersion, err)
	}

	if started.Update.CLIVersion != wantStored {
		t.Fatalf("started CLI version = %q, want %q", started.Update.CLIVersion, wantStored)
	}

	got, err := svc.Get(ctx, ref, u.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if got.CLIVersion != wantStored {
		t.Fatalf("stored CLI version = %q, want %q", got.CLIVersion, wantStored)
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
		ctx, ref, u.ID, stack.StartedBy{TokenID: "", JobID: "", CLIVersion: "", GateRevision: ""}, offered,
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
		CheckpointSweep:    stacktest.CheckpointSweep(t),
		SupersededGrace:    nil,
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
		JobWrites:          nil,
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
