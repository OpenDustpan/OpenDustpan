package sourcesvc_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/source/sourcetest"
	"opendustpan.org/opendustpan/internal/sourcesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/housekeepingtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

const sweeper = "housekeeping:source-sweep"

// errBroken is an error of a port that fails.
var errBroken = errors.New("the port is broken")

// sweepWorld is a world with the ports of the sweep. The clocks are 8 days ahead, so
// everything that a test makes is older than the retention.
type sweepWorld struct {
	*world
	source.SweepStore

	log    *housekeepingtest.AuditLog
	grants *housekeepingtest.Grants
	// at is the time of both clocks, and skew what the clock of the database adds.
	at   time.Time
	skew time.Duration
	// deletes has the entries of the namespace.
	deletes []audit.Entry
	// retire, remove and appendErr give the errors of the ports for a snapshot.
	retire, remove, appendErr func(id string) error
	// work is the backup that runs, and leases the number of leases that a run took.
	work   blobguard.Work
	leases int
	// hungLease makes each take of a lease wait for the end of its context.
	hungLease bool
	// held is the number of leases that the run did not release, and waits the number of
	// refused ones.
	held, waits int
	// released is the number of releases with a context that is not at its end.
	released int
	// state is the state of the installation, and limit the limit of a run.
	state    maintenance.State
	stateErr error
	limit    time.Duration
	// list has the namespaces.
	list []namespace.Namespace
	// exist, when it is not nil, answers whether a snapshot has a record.
	exist func(id string) bool
	// befores has the time of each call of Retire.
	befores []time.Time
	// afterLease runs after each lease.
	afterLease func()
}

func newSweepWorld(t *testing.T) *sweepWorld {
	t.Helper()

	w := newWorld(t)

	st, ok := w.store.(source.SweepStore)
	if !ok {
		t.Fatal("the store has no sweep")
	}

	pass := func(string) error { return nil }

	return &sweepWorld{
		world:      w,
		SweepStore: st,
		log:        housekeepingtest.NewAuditLog(),
		grants:     housekeepingtest.Allowing(sweeper, identity.ActionServerSweepSource),
		at:         w.snapshot.CreatedAt.Add(8 * 24 * time.Hour),
		skew:       0,
		deletes:    nil,
		retire:     pass,
		remove:     pass,
		appendErr:  pass,
		work: blobguard.Work{
			Kind: "",
			ID:   "",
		},
		leases:     0,
		hungLease:  false,
		held:       0,
		waits:      0,
		released:   0,
		state:      maintenance.StateNormal,
		stateErr:   nil,
		limit:      0,
		list:       []namespace.Namespace{w.ns},
		exist:      nil,
		befores:    nil,
		afterLease: func() {},
	}
}

// List implements sourcesvc.SweepNamespaces.
func (w *sweepWorld) List(context.Context) ([]namespace.Namespace, error) {
	return slices.Clone(w.list), nil
}

// GetState implements sourcesvc.SweepModes.
func (w *sweepWorld) GetState(context.Context) (maintenance.State, error) { return w.state, w.stateErr }

// Retire implements source.SweepStore.
func (w *sweepWorld) Retire(ctx context.Context, id string, before time.Time, fence namespace.Fence) error {
	w.befores = append(w.befores, before)

	if err := w.retire(id); err != nil {
		return err
	}

	return w.SweepStore.Retire(ctx, id, before, fence)
}

// Exists implements source.SweepStore.
func (w *sweepWorld) Exists(ctx context.Context, id string) (bool, error) {
	if w.exist != nil {
		return w.exist(id), nil
	}

	return w.SweepStore.Exists(ctx, id)
}

// Delete implements source.SweepStore.
func (w *sweepWorld) Delete(ctx context.Context, id string, fence namespace.Fence) error {
	if err := w.remove(id); err != nil {
		return err
	}

	return w.SweepStore.Delete(ctx, id, fence)
}

// Append implements sourcesvc.SweepAudit.
func (w *sweepWorld) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, fmt.Errorf("append: %w", err)
	}

	if err := w.appendErr(e.Object); err != nil {
		return audit.Entry{}, err
	}

	if fence != w.fence() {
		return audit.Entry{}, namespace.ErrFenced
	}

	if err := e.Validate(); err != nil {
		return audit.Entry{}, fmt.Errorf("the entry: %w", err)
	}

	w.deletes = append(w.deletes, e)

	return e, nil
}

// AppendServer implements sourcesvc.SweepAudit.
func (w *sweepWorld) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	return w.log.AppendServer(ctx, e)
}

// DatabaseNow implements blob.DatabaseClock.
func (w *sweepWorld) DatabaseNow(context.Context) (time.Time, error) { return w.at.Add(w.skew), nil }

// TakeLease implements blobguard.Leases.
func (w *sweepWorld) TakeLease(ctx context.Context, _ string, _ time.Duration) (blobguard.Work, bool, error) {
	if w.hungLease {
		return w.work, false, hung(ctx)
	}

	if w.work.ID != "" {
		return w.work, true, nil
	}

	w.leases++
	w.held++
	w.afterLease()

	return w.work, false, nil
}

// ReleaseLease implements blobguard.Leases.
func (w *sweepWorld) ReleaseLease(ctx context.Context, _ string) error {
	w.held--

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("release the lease: %w", err)
	}

	w.released++

	return nil
}

// LiveLeases implements blobguard.Leases.
func (*sweepWorld) LiveLeases(context.Context) (int, error) { return 0, nil }

func (w *sweepWorld) config(t *testing.T) sourcesvc.SweepConfig {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed("source-sweep")
	if !ok {
		t.Fatal("no housekeeping purpose source-sweep")
	}

	return sourcesvc.SweepConfig{
		Store: w, Blobs: w.blobs(t), Namespaces: w, Modes: w, Guard: w,
		OnDeleteWait: func(blobguard.WaitReason) { w.waits++ }, Clock: w, Audit: w,
		Principal: principal.Housekeeping(purpose), Authorizer: w.grants, Logger: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return w.at }, Limit: w.limit,
	}
}

// sweep runs the sweep one time.
func (w *sweepWorld) sweep(t *testing.T) (sourcesvc.SweepResult, error) {
	t.Helper()

	s, err := sourcesvc.NewSweeper(w.config(t))
	if err != nil {
		t.Fatalf("NewSweeper: %v", err)
	}

	return s.Sweep(t.Context())
}

// must runs the sweep one time with no error.
func (w *sweepWorld) must(t *testing.T) sourcesvc.SweepResult {
	t.Helper()

	res, err := w.sweep(t)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}

	if w.held != 0 || w.released != w.leases {
		t.Errorf("the run took %d leases and released %d", w.leases, w.released)
	}

	return res
}

// put writes a blob of the snapshot id and returns its key.
func (w *sweepWorld) put(t *testing.T, id, name string) blob.Key {
	t.Helper()

	key := blob.Key("namespaces/" + w.ns.ID.String() + "/source/" + id + "/" + name)
	if err := w.files.Put(t.Context(), key, strings.NewReader("sealed")); err != nil {
		t.Fatalf("Put %s: %v", key, err)
	}

	return key
}

// recorded reports whether the snapshot id has a record.
func (w *sweepWorld) recorded(t *testing.T, id string) bool {
	t.Helper()

	ok, err := w.Exists(t.Context(), id)
	if err != nil {
		t.Fatalf("Exists: %v", err)
	}

	return ok
}

// runs returns the outcome and the reason of the entry of each run.
func (w *sweepWorld) runs(t *testing.T) []string {
	t.Helper()

	entries := w.log.Entries()
	out := make([]string, 0, len(entries))

	for i := range entries {
		e := &entries[i]
		if e.Subject != sweeper || e.Action != sourcesvc.SweepAction || e.Object != sourcesvc.SweepName {
			t.Errorf("the entry of a run = %+v", e)
		}

		out = append(out, string(e.Outcome)+": "+e.Reason)
	}

	return out
}

// wantBlobs checks the keys of the blob store.
func (w *sweepWorld) wantBlobs(t *testing.T, want ...blob.Key) {
	t.Helper()

	slices.Sort(want)

	if got := w.keys(t); !slices.Equal(got, want) {
		t.Errorf("the blobs = %q, want %q", got, want)
	}
}

// wantGone checks that the snapshot has no record.
func (w *sweepWorld) wantGone(t *testing.T) {
	t.Helper()

	if w.recorded(t, w.snapshot.ID) {
		t.Error("the record of the snapshot still exists")
	}
}

// wantDelete checks that the namespace has one entry, for the delete of id, whose reason
// has text.
func (w *sweepWorld) wantDelete(t *testing.T, id, text string) {
	t.Helper()

	if len(w.deletes) != 1 || w.deletes[0].Object != id || w.deletes[0].Subject != sweeper ||
		w.deletes[0].Action != sourcesvc.SweepAction || !strings.Contains(w.deletes[0].Reason, text) {
		t.Errorf("the entries of the namespace = %+v, want one for %s with %q", w.deletes, id, text)
	}
}

// TestSnapshotSweep proves that an old snapshot goes away with each of its blobs, and that
// the delete has an entry in its namespace.
func TestSnapshotSweep(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.at = w.snapshot.CreatedAt.Add(sourcesvc.Retention + time.Hour)
	w.put(t, w.snapshot.ID, source.NewPackBlob())
	w.put(t, w.snapshot.ID, source.NewPackBlob())
	w.put(t, w.snapshot.ID, "submodules/0/pack")
	// The ID of the neighbor starts with the ID of the snapshot. It is too young to go.
	neighbor := w.put(t, w.snapshot.ID+"x", "pack-1")
	w.files = &aged{Store: w.files, list: nil, change: func(o *blob.Object) {
		if o.Key == neighbor {
			o.ModifiedAt = w.at
		}
	}}

	other := blob.Key("namespaces/" + w.ns.ID.String() + "/jobs/job-1/blob")
	if err := w.files.Put(t.Context(), other, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}

	res := w.must(t)
	if res.Snapshots != 1 || res.Blobs != 3 || res.Failed != 0 ||
		!slices.Equal(res.SnapshotIDs, []string{w.snapshot.ID}) {
		t.Errorf("the result = %+v, want one snapshot with three blobs", res)
	}

	w.wantGone(t)
	w.wantBlobs(t, other, neighbor)
	w.wantDelete(t, w.snapshot.ID, "no job used")

	if runs := w.runs(t); len(runs) != 1 || !strings.HasPrefix(
		runs[0], "success: old code of runner jobs: 1 snapshots, 0 directories with no snapshot and 3 blobs deleted",
	) {
		t.Errorf("the entries of the runs = %q", runs)
	}

	if want := w.at.Add(-sourcesvc.Retention); !slices.Equal(w.befores, []time.Time{want}) {
		t.Errorf("the run ended the life of the snapshot with the times %v, want %s", w.befores, want)
	}

	if w.leases != 3 {
		t.Errorf("the run took %d leases, want one for each blob", w.leases)
	}
}

// TestSnapshotSweepYoung proves that a snapshot stays until the end of the retention.
func TestSnapshotSweepYoung(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	key := w.put(t, w.snapshot.ID, source.NewPackBlob())
	w.at = w.snapshot.CreatedAt.Add(sourcesvc.Retention - time.Second)

	if res := w.must(t); res.Snapshots != 0 || res.Blobs != 0 || !w.recorded(t, w.snapshot.ID) {
		t.Errorf("the result = %+v, want no delete", res)
	}

	w.wantBlobs(t, key)
}

// TestSweepUsedAgain proves that a job that starts after the read of the old snapshots
// keeps its snapshot.
func TestSweepUsedAgain(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	key := w.put(t, w.snapshot.ID, source.NewPackBlob())
	w.retire = func(string) error { return source.ErrConflict }

	if res := w.must(t); res.Snapshots != 0 || res.Failed != 0 || res.Blobs != 0 {
		t.Errorf("the result = %+v, want no delete and no failure", res)
	}

	if !w.recorded(t, w.snapshot.ID) || !slices.Equal(w.keys(t), []blob.Key{key}) || len(w.deletes) != 0 {
		t.Error("the sweep deleted a snapshot that a job uses again")
	}
}

// TestSweepCrash proves that the next run ends the work of a run that stopped after each
// step, and that no job gets the snapshot in between.
func TestSweepCrash(t *testing.T) {
	t.Parallel()

	fail := func(string) error { return errBroken }
	pass := func(string) error { return nil }

	for _, tc := range []struct {
		name       string
		stop, heal func(w *sweepWorld)
		blobs      int
		entries    int
	}{
		{
			"after the end of its life",
			func(w *sweepWorld) { w.work = blobguard.Work{Kind: blobguard.Backup, ID: "bkp-1"} },
			func(w *sweepWorld) { w.work.ID = "" },
			1, 1,
		},
		{
			"before the entry", func(w *sweepWorld) { w.appendErr = fail },
			func(w *sweepWorld) { w.appendErr = pass },
			1, 1,
		},
		{
			// The stop has an entry, and so has the delete of the next run.
			"after the blobs", func(w *sweepWorld) { w.remove = fail },
			func(w *sweepWorld) { w.remove = pass },
			0, 3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newSweepWorld(t)
			w.put(t, w.snapshot.ID, source.NewPackBlob())
			tc.stop(w)
			w.wantStopped(t, tc.blobs)
			tc.heal(w)
			w.wantEnded(t, tc.entries)
		})
	}
}

// wantStopped runs the sweep, which stops and leaves the number of blobs, and starts a
// job on the same commit.
func (w *sweepWorld) wantStopped(t *testing.T, blobs int) {
	t.Helper()

	if res := w.must(t); res.Snapshots != 0 || !w.recorded(t, w.snapshot.ID) || len(w.keys(t)) != blobs {
		t.Fatalf("the run that stops: %+v, blobs %q", res, w.keys(t))
	}

	if again := w.begin(t, sourcetest.Request(acme)); again.ID == w.snapshot.ID {
		t.Error("a job got a snapshot at the end of its life")
	}
}

// wantEnded runs the sweep, which deletes the snapshot, and checks the number of its
// entries.
func (w *sweepWorld) wantEnded(t *testing.T, entries int) {
	t.Helper()

	w.must(t)

	if w.recorded(t, w.snapshot.ID) || len(w.keys(t)) != 0 {
		t.Errorf("the next run left the record or the blobs %q", w.keys(t))
	}

	count := 0

	for i := range w.deletes {
		if w.deletes[i].Object == w.snapshot.ID {
			count++
		}
	}

	if count != entries {
		t.Errorf("the snapshot has %d entries, want %d", count, entries)
	}
}

// TestSweepPages proves that a full page of snapshots that the run cannot delete does not
// stop the ones after it.
func TestSweepPages(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	ids := append(make([]string, 0, 101), w.snapshot.ID)

	for i := range 100 {
		r := sourcetest.Request(acme)
		r.Commit = fmt.Sprintf("%040x", i+1)
		ids = append(ids, w.begin(t, r).ID)
	}

	slices.Sort(ids)
	last := ids[len(ids)-1]

	w.retire = func(id string) error {
		if id != last {
			return errBroken
		}

		return nil
	}

	res := w.must(t)
	if res.Failed != 100 || !slices.Equal(res.SnapshotIDs, []string{last}) || w.recorded(t, last) {
		t.Errorf("the result = %+v, want the delete of %s and 100 failures", res, last)
	}
}

// TestSweepOrphans proves that a directory with no record goes away when its newest blob
// is old, and that every other blob stays.
func TestSweepOrphans(t *testing.T) {
	t.Parallel()

	const (
		late  = "src-aaaaaaaaaaaaaaaaaaaa"
		young = "src-bbbbbbbbbbbbbbbbbbbb"
		undue = "src-cccccccccccccccccccc"
	)

	w := newSweepWorld(t)
	// The snapshot is still in use, and its blobs are old.
	w.retire = func(string) error { return source.ErrConflict }

	kept := []blob.Key{
		w.put(t, w.snapshot.ID, source.NewPackBlob()),
		w.put(t, young, "pack-1"), w.put(t, young, "pack-2"),
		w.put(t, undue, "pack-1"), w.put(t, "other", "pack-1"),
	}

	w.put(t, late, "pack-1")
	w.put(t, late, "submodules/0/pack")

	w.files = &aged{Store: w.files, list: nil, change: func(o *blob.Object) {
		switch {
		case strings.HasSuffix(o.Key.String(), young+"/pack-2"):
			o.ModifiedAt = w.at.Add(-sourcesvc.Retention + time.Second)
		case strings.Contains(o.Key.String(), undue):
			o.ModifiedAt = time.Time{}
		default:
		}
	}}

	res := w.must(t)
	if res.Orphans != 1 || res.Blobs != 2 || res.Unknown != 2 || res.Failed != 0 ||
		!slices.Equal(res.SnapshotIDs, []string{late}) {
		t.Errorf("the result = %+v, want one directory with two blobs, and two unknown blobs", res)
	}

	w.wantBlobs(t, kept...)
	w.wantDelete(t, late, "no snapshot names")
}

// aged is a blob store that changes what a listing says.
type aged struct {
	blob.Store

	change func(o *blob.Object)
	// list gets the prefix of each listing. It can be nil.
	list func(prefix string)
}

func (a *aged) ListPage(ctx context.Context, req blob.PageRequest) (blob.Page, error) {
	if a.list != nil {
		a.list(req.Prefix)
	}

	page, err := a.Store.ListPage(ctx, req)
	for i := range page.Objects {
		a.change(&page.Objects[i])
	}

	if err != nil {
		return page, fmt.Errorf("list: %w", err)
	}

	return page, nil
}

// TestSweepOrphanEntry proves that the blobs of a directory stay when the server cannot
// write the entry of their delete.
func TestSweepOrphanEntry(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.retire = func(string) error { return source.ErrConflict }
	key := w.put(t, "src-aaaaaaaaaaaaaaaaaaaa", "pack-1")
	w.appendErr = func(string) error { return errBroken }

	if res := w.must(t); res.Failed != 1 || res.Orphans != 0 || !slices.Equal(w.keys(t), []blob.Key{key}) {
		t.Errorf("the result = %+v, blobs %q; want one failure and the blob", res, w.keys(t))
	}
}

// TestSweepForeignKey proves that a run deletes nothing of another namespace when the blob
// store answers with one of its keys.
func TestSweepForeignKey(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.expectRefusal = true
	w.put(t, w.snapshot.ID, source.NewPackBlob())

	victim := blob.Key("namespaces/" + namespace.NewID().String() + "/source/" + w.snapshot.ID + "/pack-1")
	if err := w.files.Put(t.Context(), victim, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}

	w.files = &aged{Store: w.files, change: func(o *blob.Object) { o.Key = victim }, list: nil}

	if res := w.must(t); res.Failed != 2 || res.Blobs != 0 || res.Snapshots != 0 {
		t.Errorf("the result = %+v, want a failed snapshot and a failed namespace", res)
	}

	r, err := w.files.Get(t.Context(), victim)
	if err != nil {
		t.Fatalf("the blob of another namespace: %v", err)
	}

	if err = r.Close(); err != nil {
		t.Error(err)
	}

	if !slices.Contains(w.refused, "list") {
		t.Errorf("the refusals = %q, want one of the listing", w.refused)
	}
}

// TestSweepWithoutGrant proves that a run whose principal has no grant, or whose
// authorizer cannot decide, reads and deletes nothing and writes one denied entry.
func TestSweepWithoutGrant(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(w *sweepWorld, cfg *sourcesvc.SweepConfig){
		"no grant": func(w *sweepWorld, _ *sourcesvc.SweepConfig) {
			w.grants.Revoke(sweeper, identity.ActionServerSweepSource, identity.ServerObject())
		},
		"no answer": func(_ *sweepWorld, cfg *sourcesvc.SweepConfig) { cfg.Authorizer = undecided{Authorizer: nil} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newSweepWorld(t)
			key := w.put(t, w.snapshot.ID, source.NewPackBlob())
			w.retire = func(string) error {
				t.Error("a refused run changed a snapshot")

				return nil
			}

			cfg := w.config(t)
			change(w, &cfg)

			s, err := sourcesvc.NewSweeper(cfg)
			if err != nil {
				t.Fatal(err)
			}

			if _, err = s.Sweep(t.Context()); !errors.Is(err, identity.ErrDenied) {
				t.Errorf("Sweep = %v, want ErrDenied", err)
			}

			if !slices.Equal(w.keys(t), []blob.Key{key}) || len(w.deletes) != 0 {
				t.Error("a refused run deleted a blob")
			}

			if runs := w.runs(t); len(runs) != 1 || !strings.HasPrefix(runs[0], "denied: ") ||
				!strings.Contains(runs[0], sweeper) {
				t.Errorf("the entries of the runs = %q, want one denied entry", runs)
			}
		})
	}
}

// undecided is an authorizer that fails.
type undecided struct{ identity.Authorizer }

func (undecided) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errBroken
}

// TestSweepWaitsForBackup proves that a run deletes no blob after the start of a backup, and
// that the log says that it stopped.
func TestSweepWaitsForBackup(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.put(t, w.snapshot.ID, "pack-1")
	w.put(t, w.snapshot.ID, "pack-2")
	w.put(t, "src-aaaaaaaaaaaaaaaaaaaa", "pack-1")
	w.afterLease = func() { w.work = blobguard.Work{Kind: blobguard.Backup, ID: "bkp-1"} }

	res := w.must(t)
	if res.Blobs != 1 || res.Snapshots != 0 || res.Orphans != 0 || res.Failed != 0 || res.Skipped == "" ||
		w.waits != 1 {
		t.Errorf("the result = %+v with %d refused leases, want one blob and a run that stops", res, w.waits)
	}

	if len(w.keys(t)) != 2 || !w.recorded(t, w.snapshot.ID) {
		t.Errorf("after the start of a backup: blobs %q", w.keys(t))
	}

	if len(w.deletes) != 2 || w.deletes[0].Outcome != audit.OutcomeSuccess ||
		w.deletes[1].Outcome != audit.OutcomeFailure {
		t.Errorf("the entries of the namespace = %+v, want the delete and its stop", w.deletes)
	}
}

// TestSweepOrphanWaitsForBackup proves that a delete that did not start has no entry.
func TestSweepOrphanWaitsForBackup(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.retire = func(string) error { return source.ErrConflict }
	key := w.put(t, "src-aaaaaaaaaaaaaaaaaaaa", "pack-1")
	w.work = blobguard.Work{Kind: blobguard.Backup, ID: "bkp-1"}

	if res := w.must(t); res.Skipped == "" || res.Orphans != 0 || len(w.deletes) != 0 {
		t.Errorf("the result = %+v with the entries %+v, want no delete", res, w.deletes)
	}

	w.wantBlobs(t, key)
}

// broken is a blob store that cannot list one prefix, and that checks each delete.
type broken struct {
	blob.Store

	prefix string
	remove func(ctx context.Context) error
}

func (b *broken) ListPage(ctx context.Context, req blob.PageRequest) (blob.Page, error) {
	if b.prefix != "" && strings.HasPrefix(req.Prefix, b.prefix) {
		return blob.Page{}, errBroken
	}

	page, err := b.Store.ListPage(ctx, req)
	if err != nil {
		return page, fmt.Errorf("list: %w", err)
	}

	return page, nil
}

func (b *broken) Delete(ctx context.Context, key blob.Key) error {
	if err := b.remove(ctx); err != nil {
		return err
	}

	if err := b.Store.Delete(ctx, key); err != nil {
		return fmt.Errorf("delete: %w", err)
	}

	return nil
}

// TestSweepBrokenNamespace proves that a namespace whose blobs the server cannot list does
// not stop the others.
func TestSweepBrokenNamespace(t *testing.T) {
	t.Parallel()

	// The order of the namespaces is random, so one run proves little.
	for range 8 {
		w := newSweepWorld(t)
		w.retire = func(string) error { return source.ErrConflict }
		w.put(t, "src-aaaaaaaaaaaaaaaaaaaa", "pack-1")

		other := w.ns
		other.ID, other.Name = namespace.NewID(), "other"
		w.list = append(w.list, other)
		w.files = &broken{
			Store:  w.files,
			prefix: "namespaces/" + other.ID.String(),
			remove: func(context.Context) error { return nil },
		}

		if res := w.must(t); res.Failed != 1 || res.Orphans != 1 {
			t.Errorf("the result = %+v, want one failed namespace and one deleted directory", res)
		}

		if runs := w.runs(t); len(runs) != 1 || !strings.HasPrefix(runs[0], "failure: ") {
			t.Errorf("the entries of the runs = %q, want one failure", runs)
		}
	}
}

// TestSweepDeletesUnderLease proves that a delete ends with its lease, and that a blob
// that the store does not delete has an entry with the outcome failure.
func TestSweepDeletesUnderLease(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.limit = time.Hour
	w.put(t, w.snapshot.ID, "pack-1")

	// Two leases from now is before the end of the run and after the end of the lease.
	twice, cancel := context.WithTimeout(t.Context(), 2*blobguard.LeaseTTL)
	defer cancel()

	late, _ := twice.Deadline()

	w.files = &broken{Store: w.files, prefix: "", remove: func(ctx context.Context) error {
		if end, ok := ctx.Deadline(); !ok || !end.Before(late) {
			t.Errorf("the delete ends at %s, want the end of the lease, before %s", end, late)
		}

		return errBroken
	}}

	if res := w.must(t); res.Failed != 1 || res.Snapshots != 0 || !w.recorded(t, w.snapshot.ID) {
		t.Errorf("the result = %+v, want one failure", res)
	}

	if len(w.deletes) != 2 || w.deletes[1].Outcome != audit.OutcomeFailure {
		t.Errorf("the entries of the namespace = %+v, want a failure at the end", w.deletes)
	}
}

// hung is a delete that ends only with its context.
func hung(ctx context.Context) error {
	<-ctx.Done()

	return fmt.Errorf("delete: %w", ctx.Err())
}

// TestSweepHungSnapshot proves that a snapshot whose delete hangs does not stop the delete of
// the blobs with no snapshot, and that its failure has an entry and its lease a release
// after the end of its time.
func TestSweepHungSnapshot(t *testing.T) {
	t.Parallel()

	const orphan = "src-aaaaaaaaaaaaaaaaaaaa"

	w := newSweepWorld(t)
	w.limit = 2 * time.Second
	stays := w.put(t, w.snapshot.ID, "pack-1")
	w.put(t, orphan, "pack-1")

	files, calls := w.files, 0
	w.files = &broken{Store: files, prefix: "", remove: func(ctx context.Context) error {
		calls++
		if calls == 1 {
			return hung(ctx)
		}

		return nil
	}}

	res := w.must(t)
	if res.Orphans != 1 || res.Snapshots != 0 ||
		!strings.Contains(res.Skipped, "snapshots: the work reached its limit") {
		t.Errorf("the result = %+v, want the orphan deleted and a part that ended", res)
	}

	w.wantBlobs(t, stays)

	if len(w.deletes) < 2 || w.deletes[1].Object != w.snapshot.ID || w.deletes[1].Outcome != audit.OutcomeFailure {
		t.Errorf("the entries of the namespace = %+v, want the failure of the snapshot", w.deletes)
	}
}

// TestSweepBrokenStore proves that each part of a run ends after three deletes in a row that
// the blob store refuses.
func TestSweepBrokenStore(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.retire = func(string) error { return source.ErrConflict }

	for i := range 9 {
		w.put(t, fmt.Sprintf("src-aaaaaaaaaaaaaaaaaaa%c", 'b'+i), fmt.Sprintf("pack-%d", i))
	}

	w.files = &broken{Store: w.files, prefix: "", remove: func(context.Context) error { return errBroken }}

	res := w.must(t)
	if res.Failed != 3 || len(w.deletes) != 6 ||
		!strings.Contains(res.Skipped, "blobs with no snapshot: several deletes in a row") {
		t.Errorf("the result = %+v with %d entries, want three failures", res, len(w.deletes))
	}
}

// TestSweepSomeBroken proves that refused deletes with others between them do not end a part
// of a run.
func TestSweepSomeBroken(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.retire = func(string) error { return source.ErrConflict }

	for i := range 8 {
		w.put(t, fmt.Sprintf("src-%caaaaaaaaaaaaaaaaaaa", 'b'+i*2), fmt.Sprintf("pack-%d", i%2))
	}

	w.files = &refusing{Store: w.files, suffix: "/pack-1"}

	if res := w.must(t); res.Failed != 4 || res.Orphans != 4 || res.Skipped != "" {
		t.Errorf("the result = %+v, want four failures and four deletes", res)
	}
}

// refusing is a blob store that does not delete the keys with suffix.
type refusing struct {
	blob.Store

	suffix string
}

func (r *refusing) Delete(ctx context.Context, key blob.Key) error {
	if strings.HasSuffix(key.String(), r.suffix) {
		return errBroken
	}

	if err := r.Store.Delete(ctx, key); err != nil {
		return fmt.Errorf("delete: %w", err)
	}

	return nil
}

// TestSweepBrokenSnapshots proves that failed deletes of snapshots do not count against the
// blobs with no snapshot: these still get their three failures in a row.
func TestSweepBrokenSnapshots(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.put(t, w.snapshot.ID, "pack-1")

	for i := range 2 {
		r := sourcetest.Request(acme)
		r.Commit = fmt.Sprintf("%040x", i+1)
		w.put(t, w.begin(t, r).ID, "pack-1")
	}

	w.put(t, "src-baaaaaaaaaaaaaaaaaaa", "pack-1")
	w.put(t, "src-paaaaaaaaaaaaaaaaaaa", "pack-1")

	w.files = &broken{Store: w.files, prefix: "", remove: func(context.Context) error { return errBroken }}

	if res := w.must(t); res.Failed != 5 || !strings.Contains(res.Skipped, "snapshots: several deletes in a row") {
		t.Errorf("the result = %+v, want three failed snapshots and two failed directories", res)
	}
}

// TestSweepBrokenRecords proves that the part of the snapshots ends after three records in a
// row that the database does not delete, also when the blobs of each snapshot go.
func TestSweepBrokenRecords(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.remove = func(string) error { return errBroken }

	for i := range 5 {
		r := sourcetest.Request(acme)
		r.Commit = fmt.Sprintf("%040x", i+1)
		w.put(t, w.begin(t, r).ID, "pack-1")
	}

	if res := w.must(t); res.Failed != 3 || !strings.Contains(res.Skipped, "snapshots: several deletes in a row") {
		t.Errorf("the result = %+v, want three failures", res)
	}
}

// TestSweepSomeBrokenRecords proves that failures with deleted snapshots between them do not
// end the part.
func TestSweepSomeBrokenRecords(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	calls := 0
	w.remove = func(string) error {
		calls++
		if calls%2 != 0 {
			return errBroken
		}

		return nil
	}

	for i := range 5 {
		r := sourcetest.Request(acme)
		r.Commit = fmt.Sprintf("%040x", i+1)
		w.begin(t, r)
	}

	if res := w.must(t); res.Failed != 3 || res.Snapshots != 3 || res.Skipped != "" {
		t.Errorf("the result = %+v, want three failures and three deleted snapshots", res)
	}
}

// TestSweepRecordGone proves that a record that another run deleted is no failure and has no
// failure entry.
func TestSweepRecordGone(t *testing.T) {
	t.Parallel()

	for _, gone := range []error{source.ErrNotFound, source.ErrConflict} {
		w := newSweepWorld(t)
		w.put(t, w.snapshot.ID, "pack-1")
		w.remove = func(string) error { return gone }

		if res := w.must(t); res.Failed != 0 || res.Skipped != "" || len(w.deletes) != 1 ||
			w.deletes[0].Outcome != audit.OutcomeSuccess {
			t.Errorf("%v: the result = %+v with the entries %+v, want no failure", gone, res, w.deletes)
		}
	}
}

// TestSweepHungLease proves that a run whose time ends during the take of a lease does not
// say that a backup runs.
func TestSweepHungLease(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.limit = 50 * time.Millisecond
	w.put(t, w.snapshot.ID, "pack-1")
	w.hungLease = true

	if res := w.must(t); !strings.Contains(res.Skipped, "limit") || strings.Contains(res.Skipped, "backup") ||
		w.waits != 0 {
		t.Errorf("the result = %+v with %d refused leases, want a run at its limit", res, w.waits)
	}
}

// TestSweepStartsAnywhere proves that the snapshots, the namespaces and the directories have
// another order in another run. With a random order, 40 equal runs are very improbable.
func TestSweepStartsAnywhere(t *testing.T) {
	t.Parallel()

	first := map[string]map[string]bool{"snapshot": {}, "directory": {}, "namespace": {}}

	w := newSweepWorld(t)

	// The IDs of the snapshots are random, so a few of them can be close together.
	for i := range 10 {
		r := sourcetest.Request(acme)
		r.Commit = fmt.Sprintf("%040x", i+1)
		w.begin(t, r)
	}

	for _, id := range []namespace.ID{"ns-baaaaaaaaaaaaaaaaaaa", "ns-paaaaaaaaaaaaaaaaaaa"} {
		other := w.ns
		other.ID, other.Name = id, namespace.Name(id)
		w.list = append(w.list, other)
	}

	w.put(t, "src-baaaaaaaaaaaaaaaaaaa", "pack-1")
	w.put(t, "src-paaaaaaaaaaaaaaaaaaa", "pack-1")

	var seen map[string]bool

	note := func(kind, id string) {
		if !seen[kind] {
			seen[kind], first[kind][id] = true, true
		}
	}

	w.retire = func(id string) error {
		note("snapshot", id)

		return source.ErrConflict
	}
	w.appendErr = func(id string) error {
		note("directory", id)

		return errBroken
	}
	w.files = &aged{
		Store:  w.files,
		change: func(*blob.Object) {},
		list:   func(prefix string) { note("namespace", prefix) },
	}

	for range 40 {
		seen = map[string]bool{}

		w.must(t)
	}

	for kind, ids := range first {
		if len(ids) < 2 {
			t.Errorf("each run starts at the same %s: %v", kind, ids)
		}
	}
}

// shortList gives one blob in each page, and ends the list of all code of a namespace after
// two pages. So a run never reads the whole list.
type shortList struct {
	blob.Store

	left int
}

func (s *shortList) ListPage(ctx context.Context, req blob.PageRequest) (blob.Page, error) {
	if strings.HasSuffix(req.Prefix, "/source/") {
		s.left--
		if s.left < 0 {
			return blob.Page{}, errBroken
		}

		req.Limit = 1
	}

	page, err := s.Store.ListPage(ctx, req)
	if err != nil {
		return page, fmt.Errorf("list: %w", err)
	}

	return page, nil
}

// TestSweepPartsOfAList proves that several runs reach each directory of a namespace when
// one run reads only a small part of the list. The other directories have a snapshot, so
// they always stay before or after the one to delete. It is very improbable that none of
// 400 runs starts near it.
func TestSweepPartsOfAList(t *testing.T) {
	t.Parallel()

	ids := []string{
		"src-aaaaaaaaaaaaaaaaaaaa", "src-gaaaaaaaaaaaaaaaaaaa", "src-maaaaaaaaaaaaaaaaaaa",
		"src-saaaaaaaaaaaaaaaaaaa", "src-yaaaaaaaaaaaaaaaaaaa",
	}

	for _, gone := range ids {
		t.Run(gone, func(t *testing.T) {
			t.Parallel()

			w := newSweepWorld(t)
			w.retire = func(string) error { return source.ErrConflict }
			w.exist = func(id string) bool { return id != gone }

			for _, id := range ids {
				w.put(t, id, "pack-1")
			}

			files := w.files

			for range 400 {
				w.files = &shortList{Store: files, left: 2}

				if res := w.must(t); res.Orphans == 1 {
					break
				}
			}

			w.files = files

			if keys := w.keys(t); len(keys) != len(ids)-1 {
				t.Errorf("the blobs = %q, want all but those of %s", keys, gone)
			}
		})
	}
}

// TestSweepNoNamespace proves that a snapshot with no namespace is a failure.
func TestSweepNoNamespace(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.list = nil

	if res := w.must(t); res.Failed != 1 || !w.recorded(t, w.snapshot.ID) {
		t.Errorf("the result = %+v, want one failure", res)
	}
}

// oddStore answers each page with snapshots whose ID has another form.
type oddStore struct {
	source.SweepStore

	namespace namespace.ID
}

func (o oddStore) Expired(_ context.Context, _ time.Time, _ string, limit int) ([]source.Expired, error) {
	return slices.Repeat([]source.Expired{{ID: "src-", NamespaceID: o.namespace, Namespace: acme}}, limit), nil
}

// TestSweepOddID proves that a page of IDs that are not valid ends the walk, and that the
// blobs with no snapshot still go away.
func TestSweepOddID(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.put(t, "src-aaaaaaaaaaaaaaaaaaaa", "pack-1")
	cfg := w.config(t)
	cfg.Store = oddStore{SweepStore: w, namespace: w.ns.ID}

	s, err := sourcesvc.NewSweeper(cfg)
	if err != nil {
		t.Fatal(err)
	}

	res, err := s.Sweep(t.Context())
	if err != nil || res.Failed == 0 || res.Orphans != 1 || len(w.befores) != 0 {
		t.Errorf("Sweep = %+v, %v; want failures and one deleted directory", res, err)
	}
}

// TestSweepLimit proves that a run ends at its limit with no error, and says so.
func TestSweepLimit(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	key := w.put(t, w.snapshot.ID, "pack-1")
	w.limit = time.Nanosecond

	if res := w.must(t); !strings.Contains(res.Skipped, "limit") || res.Failed != 0 {
		t.Errorf("the result = %+v, want a run that stops at its limit", res)
	}

	w.wantBlobs(t, key)
}

// TestSweepCanceled proves that a server that stops ends the run with an error, and counts
// no failure.
func TestSweepCanceled(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	w.retire = func(string) error {
		cancel()

		return errBroken
	}

	s, err := sourcesvc.NewSweeper(w.config(t))
	if err != nil {
		t.Fatal(err)
	}

	if res, sweepErr := s.Sweep(ctx); !errors.Is(sweepErr, errBroken) || res.Failed != 0 {
		t.Errorf("Sweep = %+v, %v; want the error and no counted failure", res, sweepErr)
	}
}

// TestSweepClock proves that a run deletes nothing when the clocks do not agree.
func TestSweepClock(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.put(t, w.snapshot.ID, source.NewPackBlob())
	w.skew = time.Hour

	if res := w.must(t); res.Skipped == "" || res.Blobs != 0 || !w.recorded(t, w.snapshot.ID) || len(w.keys(t)) != 1 {
		t.Errorf("the result = %+v, want no delete", res)
	}
}

// TestSweepMaintenance proves that a run in maintenance mode does nothing and writes no
// entry, because the runner tries again and again.
func TestSweepMaintenance(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	key := w.put(t, w.snapshot.ID, "pack-1")
	w.state = maintenance.StateMaintenance

	if _, err := w.sweep(t); !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Errorf("Sweep = %v, want ErrInMaintenance", err)
	}

	if runs := w.runs(t); len(runs) != 0 || len(w.befores) != 0 {
		t.Errorf("the entries of the runs = %q, want none", runs)
	}

	w.wantBlobs(t, key)
}

// TestSweepMaintenanceStarts proves that a run stops when maintenance mode starts.
func TestSweepMaintenanceStarts(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)
	w.retire = func(string) error { return maintenance.ErrInMaintenance }

	if res, err := w.sweep(t); !errors.Is(err, maintenance.ErrInMaintenance) || res.Failed != 0 {
		t.Errorf("Sweep = %+v, %v; want ErrInMaintenance", res, err)
	}
}

// TestSweepMaintenanceUnderLease proves that no delete starts after the start of maintenance
// mode, also when the store of the snapshots and the audit log do not check it.
func TestSweepMaintenanceUnderLease(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(w *sweepWorld){
		"maintenance": func(w *sweepWorld) { w.state = maintenance.StateMaintenance },
		"no answer":   func(w *sweepWorld) { w.stateErr = errBroken },
	} {
		w := newSweepWorld(t)
		w.retire = func(string) error { return source.ErrConflict }
		key := w.put(t, "src-aaaaaaaaaaaaaaaaaaaa", "pack-1")
		w.afterLease = func() { change(w) }

		res, err := w.sweep(t)
		if errors.Is(err, maintenance.ErrInMaintenance) != (name == "maintenance") || res.Orphans != 0 ||
			len(w.deletes) != 0 || w.held != 0 {
			t.Errorf("%s: Sweep = %+v, %v with the entries %+v; want no delete", name, res, err, w.deletes)
		}

		w.wantBlobs(t, key)
	}
}

// TestSweepDeniedAgain proves that a denial is final only when the authorizer decided and the
// entry is stored.
func TestSweepDeniedAgain(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(cfg *sourcesvc.SweepConfig)
		final  bool
	}{
		{"a denial", func(*sourcesvc.SweepConfig) {}, true},
		{"no answer", func(cfg *sourcesvc.SweepConfig) { cfg.Authorizer = undecided{Authorizer: nil} }, false},
		{"no entry", func(cfg *sourcesvc.SweepConfig) { cfg.Audit = noServerLog{SweepAudit: cfg.Audit} }, false},
	} {
		w := newSweepWorld(t)
		w.grants.Revoke(sweeper, identity.ActionServerSweepSource, identity.ServerObject())

		cfg := w.config(t)
		tc.change(&cfg)

		s, err := sourcesvc.NewSweeper(cfg)
		if err != nil {
			t.Fatal(err)
		}

		res, err := s.Sweep(t.Context())
		if !strings.HasPrefix(res.Skipped, "denied: ") {
			t.Errorf("%s: the result = %+v, want the reason", tc.name, res)
		}

		if final := reflect.TypeOf(err) == reflect.TypeOf(durable.Permanent(errBroken)); final != tc.final ||
			!errors.Is(err, identity.ErrDenied) {
			t.Errorf("%s: Sweep = %v, final %v; want ErrDenied and final %v", tc.name, err, final, tc.final)
		}
	}
}

// noServerLog is an audit log that cannot store the entry of a run.
type noServerLog struct{ sourcesvc.SweepAudit }

func (noServerLog) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errBroken
}

// TestNewSweeper proves that each dependency is required.
func TestNewSweeper(t *testing.T) {
	t.Parallel()

	w := newSweepWorld(t)

	for name, change := range map[string]func(cfg *sourcesvc.SweepConfig){
		"store":      func(cfg *sourcesvc.SweepConfig) { cfg.Store = nil },
		"blobs":      func(cfg *sourcesvc.SweepConfig) { cfg.Blobs = nil },
		"namespaces": func(cfg *sourcesvc.SweepConfig) { cfg.Namespaces = nil },
		"modes":      func(cfg *sourcesvc.SweepConfig) { cfg.Modes = nil },
		"limit":      func(cfg *sourcesvc.SweepConfig) { cfg.Limit = -1 },
		"guard":      func(cfg *sourcesvc.SweepConfig) { cfg.Guard = nil },
		"clock":      func(cfg *sourcesvc.SweepConfig) { cfg.Clock = nil },
		"audit":      func(cfg *sourcesvc.SweepConfig) { cfg.Audit = nil },
		"principal":  func(cfg *sourcesvc.SweepConfig) { cfg.Principal.Subject = "" },
		"authorizer": func(cfg *sourcesvc.SweepConfig) { cfg.Authorizer = nil },
		"logger":     func(cfg *sourcesvc.SweepConfig) { cfg.Logger = nil },
		"now":        func(cfg *sourcesvc.SweepConfig) { cfg.Now = nil },
	} {
		cfg := w.config(t)
		change(&cfg)

		if _, err := sourcesvc.NewSweeper(cfg); !errors.Is(err, sourcesvc.ErrMissingDependency) {
			t.Errorf("NewSweeper with no %s = %v, want ErrMissingDependency", name, err)
		}
	}
}
