package sweep_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/registry/memholds"
	"opendustpan.org/opendustpan/internal/registry/sweep"
	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

const subject = "housekeeping:registry-sweep"

var errStore = errors.New("the store is down")

// start is the time of the world, on both clocks.
func start() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }

func hashOf(c string) string { return strings.Repeat(c, registry.SHA256Length) }

// world is a registry store, a blob store and the ports of the sweep in memory.
type world struct {
	memholds.Holds

	mu      sync.Mutex
	objects map[blob.Key]time.Time
	named   map[string]bool
	entries []audit.Entry
	refused []namespace.ID
	list    []namespace.Namespace
	// token is the token of the live claim.
	token int64
	now   time.Time
	dbNow time.Time
	visit map[blob.Key]int
	// bounded is true when the last run entry was written with a time limit.
	bounded bool
	// reads and takes count the calls of UnnamedBlobs and TakeBlobDelete.
	reads int
	takes int

	work      *blobguard.Work
	authErr   error
	deleteErr error
	listErr   func(req blob.PageRequest) error
	takeErr   error
	appendErr error
	recordErr error
	leaseErr  error
	placeErr  error
	// extra is a key that each listing of its directory adds.
	extra blob.Key
	// afterNames runs after each read of the names, and beforeDelete before
	// each delete of the blob store.
	afterNames   func()
	beforeDelete func(key blob.Key)
	afterDelete  func()
}

func newWorld(names ...string) *world {
	w := new(world)
	w.objects, w.named, w.visit = map[blob.Key]time.Time{}, map[string]bool{}, map[blob.Key]int{}
	w.token, w.now, w.dbNow = 1, start(), start()

	for _, n := range names {
		var ns namespace.Namespace

		ns.ID, ns.Name, ns.FailoverVersion = namespace.ID("ns-"+n), namespace.Name(n), 1
		w.list = append(w.list, ns)
	}

	w.Holds = memholds.Holds{
		Lock: &w.mu,
		Fence: func(f namespace.Fence) error {
			if f.FailoverVersion != 1 {
				return namespace.ErrFenced
			}

			return nil
		},
		ID:     func(ns namespace.Name) namespace.ID { return namespace.ID("ns-" + ns.String()) },
		Named:  func(id namespace.ID, hash string) bool { return w.named[id.String()+"/"+hash] },
		Live:   func(c durable.Claim) bool { return c.Token == w.token },
		Append: func(e audit.Entry) { w.entries = append(w.entries, e) },
	}

	return w
}

// UnnamedBlobs implements registry.BlobHolds.
func (w *world) UnnamedBlobs(ctx context.Context, id namespace.ID, hashes []string) ([]string, error) {
	w.reads++

	out, err := w.Holds.UnnamedBlobs(ctx, id, hashes)
	if w.afterNames != nil {
		w.afterNames()
	}

	if err != nil {
		return nil, fmt.Errorf("unnamed: %w", err)
	}

	return out, nil
}

// TakeBlobDelete implements registry.BlobHolds.
func (w *world) TakeBlobDelete(
	ctx context.Context, d registry.BlobDelete, f namespace.Fence, e audit.Entry,
) error {
	w.takes++

	if w.takeErr != nil {
		return w.takeErr
	}

	if err := w.Holds.TakeBlobDelete(ctx, d, f, e); err != nil {
		return fmt.Errorf("take: %w", err)
	}

	return nil
}

// EndBlobDelete models a store that checks cancellation before the write.
func (w *world) EndBlobDelete(ctx context.Context, d registry.BlobDelete, f namespace.Fence) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("end delete: %w", err)
	}

	if err := w.Holds.EndBlobDelete(ctx, d, f); err != nil {
		return fmt.Errorf("end delete: %w", err)
	}

	return nil
}

// SetSweepCursor implements registry.SweepCursors.
func (w *world) SetSweepCursor(ctx context.Context, claim durable.Claim, after blob.Key) error {
	if w.placeErr != nil {
		return w.placeErr
	}

	if err := w.Holds.SetSweepCursor(ctx, claim, after); err != nil {
		return fmt.Errorf("place: %w", err)
	}

	return nil
}

func (w *world) ListNamespaces(context.Context) ([]namespace.Namespace, error) {
	out := slices.Clone(w.list)
	// The order of the names is not the order of the IDs.
	slices.Reverse(out)

	return out, nil
}

func (w *world) DatabaseNow(context.Context) (time.Time, error) { return w.dbNow, nil }

func (w *world) TakeLease(ctx context.Context, _ string, _ time.Duration) (blobguard.Work, bool, error) {
	if w.work != nil {
		return *w.work, true, nil
	}

	var none blobguard.Work

	if err := ctx.Err(); err != nil {
		return none, false, fmt.Errorf("lease: %w", err)
	}

	return none, false, w.leaseErr
}

func (w *world) ReleaseLease(context.Context, string) error { return nil }

func (w *world) LiveLeases(context.Context) (int, error) { return 0, nil }

func (w *world) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return e, fmt.Errorf("append: %w", err)
	}

	_, w.bounded = ctx.Deadline()
	w.entries = append(w.entries, e)

	return e, w.appendErr
}

func (w *world) RecordOutOfScope(_ context.Context, ns namespace.ID, _ string, _ scopeaudit.Where) error {
	w.refused = append(w.refused, ns)

	return w.recordErr
}

func (w *world) Authorize(
	_ context.Context, p identity.Principal, a identity.Action, o identity.Object,
) error {
	if p.Subject != subject || a != identity.ActionServerSweepRegistry || o != identity.ServerObject() {
		return identity.ErrDenied
	}

	return w.authErr
}

func (*world) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, identity.ErrDenied
}

// blobs is the blob store of a world.
type blobs struct{ w *world }

func (b blobs) Put(_ context.Context, key blob.Key, _ io.Reader) error {
	b.w.objects[key] = b.w.dbNow

	return nil
}

func (blobs) Get(context.Context, blob.Key) (io.ReadCloser, error) {
	return io.NopCloser(&bytes.Buffer{}), nil
}

func (blobs) Ping(context.Context) error { return nil }

func (b blobs) Delete(ctx context.Context, key blob.Key) error {
	if b.w.beforeDelete != nil {
		b.w.beforeDelete(key)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("delete: %w", err)
	}

	if b.w.deleteErr != nil {
		return b.w.deleteErr
	}

	b.w.mu.Lock()
	defer b.w.mu.Unlock()

	delete(b.w.objects, key)
	if b.w.afterDelete != nil {
		b.w.afterDelete()
	}

	return nil
}

func (b blobs) ListPage(_ context.Context, req blob.PageRequest) (blob.Page, error) {
	if b.w.listErr != nil {
		if err := b.w.listErr(req); err != nil {
			return blob.Page{}, err
		}
	}

	var all []blob.Object

	for _, k := range slices.Sorted(maps.Keys(b.w.objects)) {
		if strings.HasPrefix(k.String(), req.Dir()) {
			all = append(all, blob.Object{Key: k, ModifiedAt: b.w.objects[k]})
		}
	}

	page := blob.PageOf(all, req)
	for _, o := range page.Objects {
		b.w.visit[o.Key]++
	}

	if b.w.extra != "" {
		page.Objects = append(page.Objects, blob.Object{Key: b.w.extra, ModifiedAt: start().Add(-48 * time.Hour)})
	}

	return page, nil
}

func (w *world) content(t *testing.T, ns, hash string, age time.Duration) blob.Key {
	t.Helper()

	key, err := registry.BlobKey(namespace.ID("ns-"+ns), hash)
	if err != nil {
		t.Fatalf("content key: %v", err)
	}

	w.objects[key] = w.dbNow.Add(-age)

	return key
}

func (w *world) staged(t *testing.T, ns string, n int, age time.Duration) blob.Key {
	t.Helper()

	token := []byte(strings.Repeat("a", 20))
	for i := len(token) - 1; n > 0; i, n = i-1, n/26 {
		token[i] = byte('a' + n%26)
	}

	key, err := registry.StagingKey(namespace.ID("ns-"+ns), string(token))
	if err != nil {
		t.Fatalf("staging key: %v", err)
	}

	w.objects[key] = w.dbNow.Add(-age)

	return key
}

func (w *world) has(key blob.Key) bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	_, ok := w.objects[key]

	return ok
}

func (w *world) config() sweep.Config {
	var by identity.Principal

	by.Subject = subject

	return sweep.Config{
		Store: w, Blobs: blobs{w}, Namespaces: w, Guard: w, OnDeleteWait: nil, Clock: w, Refusals: w, Audit: w,
		Principal: by, Authorizer: w, Logger: nil,
		Now: func() time.Time { return w.now },
	}
}

func (w *world) sweep(t *testing.T, token int64) (sweep.Result, error) {
	t.Helper()

	return w.sweepIn(t.Context(), t, token)
}

func (w *world) sweepIn(ctx context.Context, t *testing.T, token int64) (sweep.Result, error) {
	t.Helper()

	s, err := sweep.New(w.config())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return s.Sweep(ctx, durable.Claim{Operation: "op", Owner: "one", Token: token, ExpiresAt: time.Time{}})
}

func (w *world) mustSweep(t *testing.T) sweep.Result {
	t.Helper()

	res, err := w.sweep(t, w.token)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}

	return res
}

// deletes returns the objects of the delete entries of the namespace ns.
func (w *world) deletes(ns string) []string {
	var out []string

	for i := range w.entries {
		e := &w.entries[i]
		if e.Action == sweep.DeleteAuditAction && e.Namespace.String() == ns && e.Subject == subject {
			out = append(out, e.Object)
		}
	}

	return out
}

func (w *world) expect(t *testing.T, kept, gone []blob.Key) {
	t.Helper()

	for _, k := range kept {
		if !w.has(k) {
			t.Errorf("the sweep deleted %s", k)
		}
	}

	for _, k := range gone {
		if w.has(k) {
			t.Errorf("the sweep kept %s", k)
		}
	}
}

// expectRunEntry checks that the last entry is the entry of a run, with the
// outcome, and with reason in its reason.
func (w *world) expectRunEntry(t *testing.T, outcome audit.Outcome, reason string) {
	t.Helper()

	last := w.entries[len(w.entries)-1]
	if last.Namespace != audit.ServerScope || last.Action != sweep.AuditAction || last.Subject != subject ||
		last.Outcome != outcome || !strings.Contains(last.Reason, reason) {
		t.Errorf("run entry = %+v", last)
	}
}

func TestSweepRules(t *testing.T) {
	t.Parallel()

	const day = 24 * time.Hour

	w := newWorld("acme", "beta")
	named, unknownAge := w.content(t, "acme", hashOf("a"), 3*day), w.staged(t, "acme", 3, 0)
	w.objects[unknownAge] = time.Time{}
	w.named["ns-acme/"+hashOf("a")] = true
	odd := blob.Key("namespaces/ns-acme/registry/sha256/zz-not-a-hash")
	w.objects[odd] = start().Add(-3 * day)
	other := blob.Key("namespaces/ns-acme/stacks/" + hashOf("d"))
	w.objects[other] = start().Add(-3 * day)

	kept := []blob.Key{
		named, unknownAge, odd, other,
		w.content(t, "acme", hashOf("b"), time.Hour),
		w.content(t, "acme", hashOf("c"), day-time.Second),
		w.staged(t, "acme", 1, 23*time.Hour),
	}
	gone := []blob.Key{
		w.content(t, "acme", hashOf("d"), day), w.staged(t, "acme", 2, day),
		// The same hash as the named blob of acme.
		w.content(t, "beta", hashOf("a"), 2*day),
	}

	res := w.mustSweep(t)
	w.expect(t, kept, gone)

	if res.Content != 2 || res.Staged != 1 || res.Unknown != 2 || res.Namespaces != 2 || res.Failed != 0 ||
		res.InUse != 0 {
		t.Errorf("result = %+v", res)
	}

	if len(w.deletes("acme")) != 2 || !slices.Equal(w.deletes("beta"), []string{gone[2].String()}) {
		t.Errorf("delete entries = %v, %v", w.deletes("acme"), w.deletes("beta"))
	}

	w.expectRunEntry(t, audit.OutcomeSuccess, "1 staged files deleted, 2 content blobs deleted")
}

// TestSweepKeepsBlobOfPublish starts a publish between the read of the names
// and the delete: once with its hold, and once with its stored release.
func TestSweepKeepsBlobOfPublish(t *testing.T) {
	t.Parallel()

	for _, stored := range []bool{false, true} {
		w := newWorld("acme")
		key := w.content(t, "acme", hashOf("a"), 48*time.Hour)

		w.afterNames = func() {
			hold, err := registry.NewBlobHold([]string{hashOf("a")})
			if err != nil {
				t.Fatalf("NewBlobHold: %v", err)
			}

			if err := w.HoldBlobs(t.Context(), hold, w.list[0].Fence()); err != nil {
				t.Fatalf("HoldBlobs: %v", err)
			}

			if stored {
				w.named["ns-acme/"+hashOf("a")] = true
				w.Expire()
			}
		}

		if res := w.mustSweep(t); res.InUse != 1 || res.Content != 0 {
			t.Errorf("stored %v: result = %+v, want one blob in use", stored, res)
		}

		w.expect(t, []blob.Key{key}, nil)

		if n := len(w.deletes("acme")); n != 0 {
			t.Errorf("stored %v: %d delete entries for a kept blob", stored, n)
		}
	}
}

// TestSweepFailedDelete proves that a delete with an unknown end keeps a
// publish of the content back, and that a later run tries again.
func TestSweepFailedDelete(t *testing.T) {
	t.Parallel()

	w := newWorld("acme")
	key := w.content(t, "acme", hashOf("a"), 48*time.Hour)
	w.deleteErr = errStore

	if res := w.mustSweep(t); res.Failed != 1 || res.Content != 0 || res.Next != "" {
		t.Errorf("result = %+v, want one failed delete and a finished walk", res)
	}

	hold, err := registry.NewBlobHold([]string{hashOf("a")})
	if err != nil {
		t.Fatalf("NewBlobHold: %v", err)
	}

	if err := w.HoldBlobs(t.Context(), hold, w.list[0].Fence()); !errors.Is(err, registry.ErrBlobDeleting) {
		t.Errorf("HoldBlobs after a delete with an unknown end = %v, want ErrBlobDeleting", err)
	}

	w.deleteErr = nil
	w.mustSweep(t)
	w.expect(t, nil, []blob.Key{key})
}

// TestSweepStopsWhileHeld holds the deletes in three ways. The next run after
// the hold deletes the blob.
func TestSweepStopsWhileHeld(t *testing.T) {
	t.Parallel()

	backup := &blobguard.Work{Kind: blobguard.Backup, ID: "bak-1"}
	restore := &blobguard.Work{Kind: blobguard.Restore, ID: "rst-1"}

	for name, hold := range map[string]func(w *world){
		"backup":      func(w *world) { w.work = backup },
		"restore":     func(w *world) { w.work = restore },
		"maintenance": func(w *world) { w.takeErr = maintenance.ErrInMaintenance },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld("acme")
			key := w.content(t, "acme", hashOf("a"), 48*time.Hour)
			hold(w)

			if res := w.mustSweep(t); !res.Held || res.Skipped == "" || res.Next != "" || res.Failed != 0 {
				t.Errorf("result = %+v, want a held run with no new place", res)
			}

			w.expect(t, []blob.Key{key}, nil)
			w.expectRunEntry(t, audit.OutcomeSuccess, "holds the deletes")

			if n := len(w.deletes("acme")); n != 0 {
				t.Errorf("%d delete entries in a held run", n)
			}

			w.work, w.takeErr = nil, nil
			w.mustSweep(t)
			w.expect(t, nil, []blob.Key{key})
		})
	}
}

// TestSweepMaintenanceWithNothingToDelete starts the maintenance mode for a run
// that deletes nothing, so that only the write of the place meets it: once with
// a young file, and once with no file at all.
func TestSweepMaintenanceWithNothingToDelete(t *testing.T) {
	t.Parallel()

	for name, files := range map[string]int{"young files": 1, "no file": 0} {
		w := newWorld("acme", "beta")
		for i := range files {
			w.staged(t, "acme", i, time.Hour)
			w.staged(t, "beta", i, time.Hour)
		}

		w.placeErr = maintenance.ErrInMaintenance

		if res := w.mustSweep(t); !res.Held || res.Failed != 0 {
			t.Errorf("%s: result = %+v, want a held run with no failure", name, res)
		}

		w.expectRunEntry(t, audit.OutcomeSuccess, "holds the deletes")
	}
}

// TestSweepLeaseError makes the lease of a delete fail for another reason than a
// backup or a restore. The run is a failure and not a held run.
func TestSweepLeaseError(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		set  func(w *world)
		want error
	}{
		"database error": {set: func(w *world) { w.leaseErr = errStore }, want: errStore},
		"unknown work": {
			set:  func(w *world) { w.work = &blobguard.Work{Kind: "other", ID: "x"} },
			want: blobguard.ErrUnknown,
		},
	} {
		w := newWorld("acme")
		key := w.content(t, "acme", hashOf("a"), 48*time.Hour)
		tc.set(w)

		res, err := w.sweep(t, 1)
		if !errors.Is(err, tc.want) || res.Held || res.Skipped != "" || res.Failed != 1 {
			t.Errorf("%s: Sweep = %+v, %v, want a failed run that is not held", name, res, err)
		}

		w.expect(t, []blob.Key{key}, nil)
		w.expectRunEntry(t, audit.OutcomeFailure, "ended with an error")
	}
}

func TestSweepReleasesHoldAfterSuccessfulDelete(t *testing.T) {
	t.Parallel()
	w := newWorld("acme")
	key := w.content(t, "acme", hashOf("a"), 48*time.Hour)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w.afterDelete = cancel

	res, err := w.sweepIn(ctx, t, 1)
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}

	if res.Content != 1 || len(w.Rows("acme")) != 0 {
		t.Fatalf("deleted %d files, want one and no hold", res.Content)
	}

	w.expect(t, nil, []blob.Key{key})
}

// TestSweepCanceledRun cancels the run in its first namespace, as a shutdown
// does. The run stops there, and its audit entry is stored with a time limit.
func TestSweepCanceledRun(t *testing.T) {
	t.Parallel()

	w := newWorld("acme", "beta")
	kept := []blob.Key{
		w.content(t, "acme", hashOf("a"), 48*time.Hour), w.content(t, "beta", hashOf("a"), 48*time.Hour),
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	w.afterNames = cancel

	res, err := w.sweepIn(ctx, t, 1)
	if !errors.Is(err, context.Canceled) || !res.Stopped || res.Failed != 0 || w.reads != 1 {
		t.Fatalf("Sweep = %+v, %v after %d reads, want a stop in the first namespace", res, err, w.reads)
	}

	w.expect(t, kept, nil)

	if len(w.entries) != 1 || !w.bounded {
		t.Fatalf("entries = %+v, time limit %v, want one entry with a time limit", w.entries, w.bounded)
	}

	w.expectRunEntry(t, audit.OutcomeFailure, "ended with an error")
}

// TestSweepFailedNamespace makes one namespace fail in each run. The namespaces
// after it are swept, the run returns the error, and the next run tries the
// failed one again.
func TestSweepFailedNamespace(t *testing.T) {
	t.Parallel()

	w := newWorld("acme", "beta")
	bad := w.content(t, "acme", hashOf("a"), 48*time.Hour)
	good := w.content(t, "beta", hashOf("a"), 48*time.Hour)
	w.listErr = func(req blob.PageRequest) error {
		if strings.HasPrefix(req.Dir(), "namespaces/ns-acme/") {
			return errStore
		}

		return nil
	}

	for try, deleted := range []int{1, 0} {
		res, err := w.sweep(t, 1)
		if !errors.Is(err, errStore) || res.Failed != 1 || res.Content != deleted || res.From != "" || res.Next != "" {
			t.Errorf("try %d: Sweep = %+v, %v, want one failed namespace and %d deletes", try, res, err, deleted)
		}

		w.expect(t, []blob.Key{bad}, []blob.Key{good})
		w.expectRunEntry(t, audit.OutcomeFailure, "1 failed")
	}

	w.listErr = nil
	w.mustSweep(t)
	w.expect(t, nil, []blob.Key{bad})
}

// TestSweepBoundAfterFailedNamespace reaches the time bound after a namespace
// failed. The run ends with no error, and its entry says that it failed.
func TestSweepBoundAfterFailedNamespace(t *testing.T) {
	t.Parallel()

	w := newWorld("acme", "beta")
	w.content(t, "beta", hashOf("a"), 48*time.Hour)
	w.list[0].ID = "../acme"
	w.beforeDelete = func(blob.Key) { w.now = w.now.Add(sweep.RunBound) }

	if res := w.mustSweep(t); !res.Bounded || res.Failed != 1 || res.Content != 1 {
		t.Errorf("result = %+v, want a bounded run with one failed namespace", res)
	}

	w.expectRunEntry(t, audit.OutcomeFailure, "stopped at the time bound")
}

// TestSweepBoundWithoutFiles gives each listing a third of the time of a run. A
// listing that fails and a namespace with no file reach the time bound too, and
// the next run starts at the first namespace that the run did not reach.
func TestSweepBoundWithoutFiles(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err     error
		outcome audit.Outcome
		reached []string
	}{
		// A failed listing leaves the namespace, so each one gets one listing.
		"listings that fail": {
			err: errStore, outcome: audit.OutcomeFailure, reached: []string{"ns-n1", "ns-n2", "ns-n3"},
		},
		"no files": {err: nil, outcome: audit.OutcomeSuccess, reached: []string{"ns-n1", "ns-n2"}},
	} {
		w := newWorld("n1", "n2", "n3", "n4", "n5", "n6")

		var dirs []string

		w.listErr = func(req blob.PageRequest) error {
			dirs = append(dirs, strings.Split(req.Dir(), "/")[1])
			w.now = w.now.Add(sweep.RunBound / 3)

			return tc.err
		}

		res := w.mustSweep(t)
		if got := slices.Compact(slices.Clone(dirs)); !res.Bounded || !slices.Equal(got, tc.reached) {
			t.Errorf("%s: the run reached %v, %+v, want %v and the bound", name, got, res, tc.reached)
		}

		w.expectRunEntry(t, tc.outcome, "stopped at the time bound")

		last := slices.Max(tc.reached)
		dirs, w.now = nil, start()
		w.mustSweep(t)

		rest := slices.DeleteFunc(slices.Clone(dirs), func(d string) bool { return d == last })
		if len(rest) == 0 || slices.Min(rest) <= last {
			t.Errorf("%s: the next run read %v, want the namespaces after %s", name, dirs, last)
		}
	}
}

// TestSweepBoundKeepsThePlace reaches the time bound before the first delete
// after a stored place. The place does not move back to the namespace before it.
func TestSweepBoundKeepsThePlace(t *testing.T) {
	t.Parallel()

	w := newWorld("acme", "beta")
	place := w.content(t, "beta", hashOf("a"), 48*time.Hour)
	w.content(t, "beta", hashOf("b"), 48*time.Hour)
	w.Damage(place.String())
	w.afterNames = func() { w.now = w.now.Add(sweep.RunBound) }

	if res := w.mustSweep(t); !res.Bounded || res.From != place || res.Next != place || res.Content != 0 {
		t.Errorf("result = %+v, want the place %s", res, place)
	}
}

// TestSweepOrderOfKeys stops a run at its bound in one of two namespaces where
// the ID of one is the start of the other. The next run reaches the other one:
// the order of the walk is the order of the keys.
func TestSweepOrderOfKeys(t *testing.T) {
	t.Parallel()

	for _, longer := range []string{"a-b", "a.b", "ab"} {
		w := newWorld("a", longer)
		keys := []blob.Key{
			w.content(t, "a", hashOf("a"), 48*time.Hour), w.content(t, longer, hashOf("a"), 48*time.Hour),
		}
		w.beforeDelete = func(blob.Key) { w.now = w.now.Add(sweep.RunBound) }

		if res := w.mustSweep(t); !res.Bounded || res.Content != 1 {
			t.Errorf("%s: first run = %+v, want one delete and the bound", longer, res)
		}

		w.beforeDelete, w.now = nil, start()

		if res := w.mustSweep(t); res.Content != 1 {
			t.Errorf("%s: second run = %+v, want the file of the other namespace", longer, res)
		}

		w.expect(t, nil, keys)
	}
}

// TestSweepLostClaimAtTheEnd takes the claim over during the delete after which
// the time bound or a backup stops the run. The run returns the lost claim.
func TestSweepLostClaimAtTheEnd(t *testing.T) {
	t.Parallel()

	for name, stop := range map[string]func(w *world){
		"time bound": func(w *world) { w.now = w.now.Add(sweep.RunBound) },
		"backup":     func(w *world) { w.work = &blobguard.Work{Kind: blobguard.Backup, ID: "bak-1"} },
	} {
		w := newWorld("acme")
		first := w.content(t, "acme", hashOf("a"), 48*time.Hour)
		second := w.content(t, "acme", hashOf("b"), 48*time.Hour)
		w.beforeDelete = func(blob.Key) {
			w.token = 2

			stop(w)
		}

		res, err := w.sweep(t, 1)
		if !errors.Is(err, durable.ErrClaimLost) || !res.Stopped || res.Bounded || res.Held {
			t.Errorf("%s: Sweep = %+v, %v, want ErrClaimLost", name, res, err)
		}

		w.expect(t, []blob.Key{second}, []blob.Key{first})
		w.expectRunEntry(t, audit.OutcomeFailure, "ended with an error")
	}
}

// TestSweepBoundPlaceNotStored makes the store refuse the place at the time
// bound. The run returns the error.
func TestSweepBoundPlaceNotStored(t *testing.T) {
	t.Parallel()

	w := newWorld("acme", "beta")
	w.listErr = func(blob.PageRequest) error {
		w.now = w.now.Add(sweep.RunBound)

		return nil
	}
	w.placeErr = errStore

	if res, err := w.sweep(t, 1); !errors.Is(err, errStore) || res.Bounded || !res.Stopped {
		t.Errorf("Sweep = %+v, %v, want the error of the store", res, err)
	}
}

// TestSweepBoundAfterDamagedID reaches the time bound after a namespace with a
// damaged ID. The namespace before it gives the place.
func TestSweepBoundAfterDamagedID(t *testing.T) {
	t.Parallel()

	w := newWorld("acme", "beta", "zeta")
	w.list[1].ID = "ns-b/../x"
	w.content(t, "zeta", hashOf("a"), 48*time.Hour)
	w.afterNames = func() { w.now = w.now.Add(sweep.RunBound) }

	res := w.mustSweep(t)
	if !res.Bounded || res.Failed != 1 || !strings.HasPrefix(res.Next.String(), "namespaces/ns-acme/") {
		t.Errorf("result = %+v, want a place at the end of acme", res)
	}
}

// TestSweepCanceledBeforeTheGrant ends the context before the run asks for its
// grant. The entry is a failure and not a denial, and nothing is deleted.
func TestSweepCanceledBeforeTheGrant(t *testing.T) {
	t.Parallel()

	w := newWorld("acme")
	key := w.content(t, "acme", hashOf("a"), 48*time.Hour)
	w.authErr = context.Canceled

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if res, err := w.sweepIn(ctx, t, 1); !errors.Is(err, context.Canceled) || !res.Stopped || res.Skipped != "" {
		t.Errorf("Sweep = %+v, %v, want a stopped run", res, err)
	}

	w.expect(t, []blob.Key{key}, nil)

	if len(w.entries) != 1 {
		t.Fatalf("entries = %+v, want one", w.entries)
	}

	w.expectRunEntry(t, audit.OutcomeFailure, "ended with an error")
}

// TestSweepTakeover takes the claim over in the middle of a run. The old holder
// deletes nothing more and moves no place, and the new holder continues.
func TestSweepTakeover(t *testing.T) {
	t.Parallel()

	w := newWorld("acme", "beta")
	first := w.content(t, "acme", hashOf("a"), 48*time.Hour)
	second := w.content(t, "beta", hashOf("b"), 48*time.Hour)
	third := w.staged(t, "beta", 1, 48*time.Hour)

	w.afterNames = func() {
		if !w.has(first) {
			w.token = 2
		}
	}

	res, err := w.sweep(t, 1)
	if !errors.Is(err, durable.ErrClaimLost) || !res.Stopped || res.Failed != 0 {
		t.Fatalf("Sweep of a lost claim = %+v, %v, want ErrClaimLost", res, err)
	}

	w.expect(t, []blob.Key{second, third}, []blob.Key{first})

	w.visit = map[blob.Key]int{}
	next := w.mustSweep(t)
	w.expect(t, nil, []blob.Key{second, third})

	if next.From != first || next.Next != "" {
		t.Errorf("the new holder walked from %q to %q, want from %q", next.From, next.Next, first)
	}

	if len(w.visit) != 2 {
		t.Errorf("the new holder read %v, want only the two blobs after the place", w.visit)
	}
}

// TestSweepListingError fails the second page of a directory. The run returns
// the error, deletes nothing of that page, and the next try deletes the rest.
func TestSweepListingError(t *testing.T) {
	t.Parallel()

	w := newWorld("acme")
	for i := range blob.MaxPageLimit + 5 {
		w.staged(t, "acme", i, 48*time.Hour)
	}

	w.listErr = func(req blob.PageRequest) error {
		if req.After != "" {
			return errStore
		}

		return nil
	}

	res, err := w.sweep(t, 1)
	if !errors.Is(err, errStore) || res.Staged != blob.MaxPageLimit || len(w.objects) != 5 {
		t.Fatalf("Sweep = %d deleted, %v, with %d left; want the first page and the error",
			res.Staged, err, len(w.objects))
	}

	w.expectRunEntry(t, audit.OutcomeFailure, "ended with an error")
	w.listErr = nil

	if res := w.mustSweep(t); res.Staged != 5 {
		t.Errorf("the next try = %+v, want the 5 files that are left", res)
	}
}

func TestSweepManyKeys(t *testing.T) {
	t.Parallel()

	const n = 10_050

	w := newWorld("acme")
	for i := range n {
		w.staged(t, "acme", i, time.Duration(i%2)*48*time.Hour)
	}

	res := w.mustSweep(t)
	if res.Staged != n/2 || len(w.objects) != n/2 || !res.Truncated || len(res.DeletedKeys) != sweep.MaxListedKeys {
		t.Errorf("deleted %d, left %d, listed %d", res.Staged, len(w.objects), len(res.DeletedKeys))
	}

	if len(w.visit) != n {
		t.Errorf("the sweep read %d keys, want %d", len(w.visit), n)
	}

	for k, times := range w.visit {
		if times != 1 {
			t.Fatalf("the sweep read %s %d times", k, times)
		}
	}
}

// TestSweepReadsNamesOncePerPage sweeps old content blobs that releases name,
// with one that no release names. The store gets one read of the names, and one
// transaction for the blob that goes away: a kept blob costs no query.
func TestSweepReadsNamesOncePerPage(t *testing.T) {
	t.Parallel()

	w := newWorld("acme")

	for _, c := range []string{"0", "1", "2", "3", "4", "5", "6", "7"} {
		w.content(t, "acme", hashOf(c), 48*time.Hour)
		w.named["ns-acme/"+hashOf(c)] = c != "3"
	}

	if res := w.mustSweep(t); res.Content != 1 || w.reads != 1 || w.takes != 1 {
		t.Errorf("deleted %d blobs with %d reads of the names and %d transactions, want 1, 1 and 1",
			res.Content, w.reads, w.takes)
	}
}

// TestSweepPlace starts from a damaged place and from the place of a namespace
// that is gone.
func TestSweepPlace(t *testing.T) {
	t.Parallel()

	for place, want := range map[string]struct{ restarted, first bool }{
		"stacks/other/feature":                               {restarted: true, first: true},
		"namespaces/ns-axis/registry/sha256/" + hashOf("a"):  {restarted: false, first: false},
		"namespaces/ns-acme/registry/staging/" + "zzzzzzzzz": {restarted: true, first: true},
	} {
		w := newWorld("acme", "beta")
		first := w.content(t, "acme", hashOf("a"), 48*time.Hour)
		second := w.content(t, "beta", hashOf("a"), 48*time.Hour)
		w.Damage(place)

		if res := w.mustSweep(t); res.Restarted != want.restarted {
			t.Errorf("place %q: result = %+v", place, res)
		}

		if w.has(first) == want.first || w.has(second) {
			t.Errorf("place %q: first there %v, second there %v", place, w.has(first), w.has(second))
		}
	}
}

func TestSweepDenied(t *testing.T) {
	t.Parallel()

	for name, authErr := range map[string]error{"denied": identity.ErrDenied, "undecided": errStore} {
		w := newWorld("acme")
		key := w.content(t, "acme", hashOf("a"), 48*time.Hour)
		w.authErr = authErr

		if _, err := w.sweep(t, 1); !errors.Is(err, identity.ErrDenied) {
			t.Errorf("%s: Sweep = %v, want ErrDenied", name, err)
		}

		w.expect(t, []blob.Key{key}, nil)

		if len(w.entries) != 1 || w.entries[0].Outcome != audit.OutcomeDenied || w.entries[0].Subject != subject ||
			!strings.Contains(w.entries[0].Reason, string(identity.ActionServerSweepRegistry)) {
			t.Errorf("%s: entries = %+v, want one denied entry", name, w.entries)
		}
	}
}

// TestSweepClock moves the clock of the instance: the age comes from the clock
// of the database, and a run with two clocks that do not agree deletes nothing.
func TestSweepClock(t *testing.T) {
	t.Parallel()

	w := newWorld("acme")
	key := w.content(t, "acme", hashOf("a"), 24*time.Hour-time.Minute)
	w.now = start().Add(90 * time.Second)
	w.mustSweep(t)
	w.expect(t, []blob.Key{key}, nil)

	w.objects[key] = start().Add(-48 * time.Hour)
	w.now = start().Add(time.Hour)

	if res := w.mustSweep(t); res.Skipped == "" {
		t.Errorf("result = %+v, want a skipped run", res)
	}

	w.expectRunEntry(t, audit.OutcomeFailure, "clock")

	w.expect(t, []blob.Key{key}, nil)
}

// TestSweepForeignListing lists a key of zeta under acme and beta.
func TestSweepForeignListing(t *testing.T) {
	t.Parallel()

	w := newWorld("acme", "beta")
	own := w.content(t, "acme", hashOf("a"), 48*time.Hour)
	foreign := w.content(t, "zeta", hashOf("f"), 48*time.Hour)
	w.extra = foreign

	if res := w.mustSweep(t); res.Failed != 4 || res.Content != 0 {
		t.Errorf("result = %+v, want 4 refused directories", res)
	}

	w.expect(t, []blob.Key{own, foreign}, nil)

	if len(w.refused) != 4 {
		t.Errorf("recorded refusals = %v, want 4", w.refused)
	}
}

func TestSweepEntryRefused(t *testing.T) {
	t.Parallel()

	w := newWorld("acme")
	key := w.content(t, "acme", hashOf("a"), 48*time.Hour)
	w.takeErr = audit.ErrInvalidEntry

	if _, err := w.sweep(t, 1); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Errorf("Sweep = %v, want the error of the entry", err)
	}

	w.expect(t, []blob.Key{key}, nil)
}

// TestSweepRunEntryFails makes the audit store fail at the entry of a run that
// swept, and of a run that stopped at its clock.
func TestSweepRunEntryFails(t *testing.T) {
	t.Parallel()

	for _, ahead := range []time.Duration{0, time.Hour} {
		w := newWorld("acme")
		w.now = start().Add(ahead)
		w.appendErr = errStore

		if _, err := w.sweep(t, 1); !errors.Is(err, errStore) {
			t.Errorf("clock %s ahead: Sweep = %v, want the error of the audit store", ahead, err)
		}
	}
}

// TestSweepRefusalNotRecorded makes the record of a refused listing fail. The run
// ends with that error, so that no refusal goes by without a record.
func TestSweepRefusalNotRecorded(t *testing.T) {
	t.Parallel()

	w := newWorld("acme")
	w.extra = w.content(t, "zeta", hashOf("f"), 48*time.Hour)
	w.recordErr = errStore

	if res, err := w.sweep(t, 1); !errors.Is(err, errStore) || res.Failed != 1 {
		t.Errorf("Sweep = %d failed, %v, want one failure and the error of the record", res.Failed, err)
	}
}

// TestSweepBound lets the first delete take the whole time of the run.
func TestSweepBound(t *testing.T) {
	t.Parallel()

	w := newWorld("acme")
	first := w.content(t, "acme", hashOf("a"), 48*time.Hour)
	second := w.content(t, "acme", hashOf("b"), 48*time.Hour)
	w.beforeDelete = func(blob.Key) { w.now = w.now.Add(sweep.RunBound) }

	if res := w.mustSweep(t); !res.Bounded || res.Next != first || res.Failed != 0 {
		t.Errorf("result = %+v, want a run that stopped at its bound after %s", res, first)
	}

	w.expect(t, []blob.Key{second}, []blob.Key{first})

	w.beforeDelete, w.now = nil, start()
	w.mustSweep(t)
	w.expect(t, nil, []blob.Key{second})
}

func TestSweepFencedNamespace(t *testing.T) {
	t.Parallel()

	w := newWorld("acme", "beta")
	w.list[0].FailoverVersion = 9
	kept := w.content(t, "acme", hashOf("a"), 48*time.Hour)
	gone := w.content(t, "beta", hashOf("a"), 48*time.Hour)

	if res := w.mustSweep(t); res.Failed != 1 {
		t.Errorf("result = %+v, want one failed namespace", res)
	}

	w.expect(t, []blob.Key{kept}, []blob.Key{gone})
}

func TestNewNeedsEachPart(t *testing.T) {
	t.Parallel()

	var nobody identity.Principal

	for name, drop := range map[string]func(c *sweep.Config){
		"store":      func(c *sweep.Config) { c.Store = nil },
		"blobs":      func(c *sweep.Config) { c.Blobs = nil },
		"namespaces": func(c *sweep.Config) { c.Namespaces = nil },
		"guard":      func(c *sweep.Config) { c.Guard = nil },
		"clock":      func(c *sweep.Config) { c.Clock = nil },
		"refusals":   func(c *sweep.Config) { c.Refusals = nil },
		"audit":      func(c *sweep.Config) { c.Audit = nil },
		"principal":  func(c *sweep.Config) { c.Principal = nobody },
		"authorizer": func(c *sweep.Config) { c.Authorizer = nil },
	} {
		c := newWorld().config()
		drop(&c)

		if _, err := sweep.New(c); !errors.Is(err, sweep.ErrInvalid) {
			t.Errorf("New with no %s = %v, want ErrInvalid", name, err)
		}
	}
}
