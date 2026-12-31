package job_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// sweepUnstored is an UnstoredRetention that returns fixed items and records
// each purge.
type sweepUnstored struct {
	items    []job.UnstoredExpired
	listErr  error
	purgeErr map[string]error
	results  map[string]job.UnstoredReceipt

	listCalls  int
	listNow    time.Time
	listLimit  int
	purged     []job.UnstoredExpired
	fences     []namespace.Fence
	onPurge    func(context.Context, job.UnstoredExpired)
	purgeCalls int
}

func (u *sweepUnstored) ListExpiredUnstoredStates(
	_ context.Context, now time.Time, limit int,
) ([]job.UnstoredExpired, error) {
	u.listCalls++
	u.listNow, u.listLimit = now, limit
	if u.listErr != nil {
		return nil, u.listErr
	}

	return u.items, nil
}

func (u *sweepUnstored) PurgeExpiredUnstoredState(
	ctx context.Context, fence namespace.Fence, item job.UnstoredExpired,
) (job.UnstoredReceipt, error) {
	u.purgeCalls++
	u.purged = append(u.purged, item)
	u.fences = append(u.fences, fence)
	if u.onPurge != nil {
		u.onPurge(ctx, item)
	}
	if err := u.purgeErr[item.Receipt.Invocation]; err != nil {
		return job.UnstoredReceipt{}, err
	}
	if rec, ok := u.results[item.Receipt.Invocation]; ok {
		return rec, nil
	}

	return item.Receipt, nil
}

type sweepExpiredFixture struct {
	kept    job.UnstoredExpired
	lost    job.UnstoredExpired
	keptKey blob.Key
	lostKey blob.Key
}

func newSweepExpiredFixture(t *testing.T) sweepExpiredFixture {
	t.Helper()
	key, err := job.UnstoredStateBlobKey(sweepJob, "att-aaaa", "inv-aaaa", "ustw-aaaa")
	if err != nil {
		t.Fatalf("UnstoredStateBlobKey = %v", err)
	}
	lostKey, err := job.UnstoredStateBlobKey(sweepJob, "att-bbbb", "inv-bbbb", "ustw-bbbb")
	if err != nil {
		t.Fatalf("UnstoredStateBlobKey = %v", err)
	}
	size := int64(12)
	kept := job.UnstoredExpired{
		Namespace: "acme",
		Fence:     namespace.Fence{Namespace: "acme", FailoverVersion: 1},
		Receipt: job.UnstoredReceipt{
			NamespaceID: sweepNS, Job: sweepJob, Attempt: "att-aaaa", Invocation: "inv-aaaa",
			Step: "apply", Result: job.UnstoredKept, BlobKey: key.String(), SHA256: strings.Repeat("a", 64),
			Size: &size, ItemKey: "ik-kept", WorkspaceID: "", SessionID: "", ClaimID: "", Timing: "",
			Reason: "", StoredMD5: "", StoredSize: 0, ReceivedAt: time.Time{}, StoredAt: time.Time{},
			ExpiresAt: time.Time{}, Reconciled: time.Time{}, StoredVersionID: "", StoredBy: "",
		},
	}
	lost := job.UnstoredExpired{
		Namespace: "acme",
		Fence:     namespace.Fence{Namespace: "acme", FailoverVersion: 1},
		Receipt: job.UnstoredReceipt{
			NamespaceID: sweepNS, Job: sweepJob, Attempt: "att-bbbb", Invocation: "inv-bbbb",
			Step: "apply", Result: job.UnstoredLost, BlobKey: lostKey.String(), Reason: job.UnstoredTooLarge,
			WorkspaceID: "", SessionID: "", ClaimID: "", Timing: "", ItemKey: "", StoredMD5: "",
			StoredSize: 0, SHA256: "", Size: nil, ReceivedAt: time.Time{}, StoredAt: time.Time{},
			ExpiresAt: time.Time{}, Reconciled: time.Time{}, StoredVersionID: "", StoredBy: "",
		},
	}

	return sweepExpiredFixture{kept: kept, lost: lost, keptKey: key, lostKey: lostKey}
}

func newUnstoredSweepRig(t *testing.T, fake *sweepUnstored) *sweepRig {
	t.Helper()

	return newSweepRig(t, sweepSetup{
		names:    sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: nil},
		ahead:    0,
		instance: 0,
		step:     0,
		wrap:     nil,
		jobs:     nil,
		ops:      nil,
		at:       time.Time{},
		guard:    nil,
		wait:     nil,
		unstored: fake,
	})
}

func putSweepBlob(t *testing.T, r *sweepRig, key blob.Key, text string) {
	t.Helper()
	if err := r.store.Put(t.Context(), blob.Key(sweepPrefix()+key.String()), strings.NewReader(text)); err != nil {
		t.Fatalf("Put %s = %v", key, err)
	}
}

// TestSweepPurgesExpiredRecoveryFiles checks that the sweep lists expired
// recovery files at the database clock, purges each under a blob delete lease,
// deletes the kept blob, and lists its full path in the result.
func TestSweepPurgesExpiredRecoveryFiles(t *testing.T) {
	t.Parallel()
	fx := newSweepExpiredFixture(t)
	fake := &sweepUnstored{
		items: []job.UnstoredExpired{fx.kept, fx.lost}, listErr: nil,
		purgeErr: map[string]error{}, results: map[string]job.UnstoredReceipt{
			fx.kept.Receipt.Invocation: fx.kept.Receipt, fx.lost.Receipt.Invocation: fx.lost.Receipt,
		},
		listCalls: 0, listNow: time.Time{}, listLimit: 0, purged: nil, fences: nil, onPurge: nil, purgeCalls: 0,
	}
	var r *sweepRig
	var leaseCounts []int
	fake.onPurge = func(ctx context.Context, _ job.UnstoredExpired) {
		live, liveErr := r.leases.LiveLeases(ctx)
		if liveErr != nil {
			t.Errorf("LiveLeases = %v", liveErr)
		}
		leaseCounts = append(leaseCounts, live)
	}
	r = newUnstoredSweepRig(t, fake)
	putSweepBlob(t, r, fx.keptKey, "sealed")
	putSweepBlob(t, r, fx.lostKey, "sealed lost")
	res, err := r.s.Sweep(t.Context())
	if err != nil {
		t.Fatalf("Sweep = %v", err)
	}
	checkSweepExpiredCalls(t, fake, &fx)
	checkSweepExpiredLeases(t, r, leaseCounts)
	checkSweepExpiredBlobs(t, r, &fx, res)
}

func checkSweepExpiredCalls(t *testing.T, fake *sweepUnstored, fx *sweepExpiredFixture) {
	t.Helper()
	if fake.listCalls != 1 || fake.listLimit != 200 || fake.listNow.IsZero() {
		t.Fatalf("list calls = %d now = %v limit = %d, want one list at the database clock",
			fake.listCalls, fake.listNow, fake.listLimit)
	}
	if fake.purgeCalls != 2 || !slices.Equal(fake.purged, []job.UnstoredExpired{fx.kept, fx.lost}) {
		t.Fatalf("purged = %+v, want both items", fake.purged)
	}
	if !slices.Equal(fake.fences, []namespace.Fence{fx.kept.Fence, fx.lost.Fence}) {
		t.Fatalf("fences = %+v, want each item fence", fake.fences)
	}
}

func checkSweepExpiredLeases(t *testing.T, r *sweepRig, leaseCounts []int) {
	t.Helper()
	if len(leaseCounts) != 2 || leaseCounts[0] != 1 || leaseCounts[1] != 1 {
		t.Fatalf("live delete leases during purges = %v, want one for each", leaseCounts)
	}
	if live, liveErr := r.leases.LiveLeases(t.Context()); liveErr != nil || live != 0 {
		t.Fatalf("live leases after sweep = %d, %v; want none", live, liveErr)
	}
}

func checkSweepExpiredBlobs(t *testing.T, r *sweepRig, fx *sweepExpiredFixture, res job.ArtifactSweepResult) {
	t.Helper()
	wantKey := sweepPrefix() + fx.keptKey.String()
	if res.Deleted != 1 || !slices.Equal(res.DeletedKeys, []string{wantKey}) || res.Failed != 0 || res.Skipped != "" {
		t.Fatalf("Sweep = %+v, want the kept blob deleted and listed", res)
	}
	if _, getErr := r.store.Get(t.Context(), blob.Key(wantKey)); !errors.Is(getErr, blob.ErrNotFound) {
		t.Fatalf("Get of the deleted recovery blob = %v, want ErrNotFound", getErr)
	}
	if _, getErr := r.store.Get(t.Context(), blob.Key(sweepPrefix()+fx.lostKey.String())); getErr != nil {
		t.Fatalf("lost blob was deleted: %v", getErr)
	}
}

// TestSweepSkipsHeldAndCountsFailedPurges checks that a purge refused because
// a hold opened after the list is skipped, a failed purge is counted and does
// not stop the next item, and the lease of every item is released.
func TestSweepSkipsHeldAndCountsFailedPurges(t *testing.T) {
	t.Parallel()
	heldItem := sweepLostExpired("att-cccc", "inv-cccc")
	failedItem := sweepLostExpired("att-dddd", "inv-dddd")
	okItem := sweepLostExpired("att-eeee", "inv-eeee")
	fake := &sweepUnstored{
		items: []job.UnstoredExpired{heldItem, failedItem, okItem}, listErr: nil,
		purgeErr: map[string]error{
			heldItem.Receipt.Invocation:   job.ErrUnstoredNotReady,
			failedItem.Receipt.Invocation: errNamesRead,
		},
		results:   map[string]job.UnstoredReceipt{},
		listCalls: 0, listNow: time.Time{}, listLimit: 0, purged: nil, fences: nil, onPurge: nil, purgeCalls: 0,
	}
	r := newUnstoredSweepRig(t, fake)
	res, err := r.s.Sweep(t.Context())
	if err != nil {
		t.Fatalf("Sweep = %v", err)
	}
	if fake.purgeCalls != 3 {
		t.Fatalf("purge calls = %d, want 3", fake.purgeCalls)
	}
	if res.Failed != 1 || res.Deleted != 0 || res.Held || res.Skipped != "" {
		t.Fatalf("Sweep = %+v, want one failed purge and no deletion", res)
	}
	if live, liveErr := r.leases.LiveLeases(t.Context()); liveErr != nil || live != 0 {
		t.Fatalf("live leases after sweep = %d, %v; want none", live, liveErr)
	}
}

func sweepLostExpired(attempt, invocation string) job.UnstoredExpired {
	return job.UnstoredExpired{
		Namespace: "acme",
		Fence:     namespace.Fence{Namespace: "acme", FailoverVersion: 1},
		Receipt: job.UnstoredReceipt{
			NamespaceID: sweepNS, Job: sweepJob, Attempt: attempt, Invocation: invocation,
			Step: "apply", Result: job.UnstoredLost, Reason: job.UnstoredTooLarge,
			WorkspaceID: "", SessionID: "", ClaimID: "", Timing: "", ItemKey: "", BlobKey: "",
			StoredMD5: "", StoredSize: 0, SHA256: "", Size: nil, ReceivedAt: time.Time{},
			StoredAt: time.Time{}, ExpiresAt: time.Time{}, Reconciled: time.Time{},
			StoredVersionID: "", StoredBy: "",
		},
	}
}

// TestSweepHoldsRecoveryPurgeDuringBackup checks that a running backup stops
// the purge before the store or the blob changes.
func TestSweepHoldsRecoveryPurgeDuringBackup(t *testing.T) {
	t.Parallel()
	fake := &sweepUnstored{
		items:   []job.UnstoredExpired{sweepLostExpired("att-ffff", "inv-ffff")},
		listErr: nil, purgeErr: map[string]error{}, results: map[string]job.UnstoredReceipt{},
		listCalls: 0, listNow: time.Time{}, listLimit: 0, purged: nil, fences: nil, onPurge: nil, purgeCalls: 0,
	}
	r := newUnstoredSweepRig(t, fake)
	r.leases.Start(blobguard.Work{Kind: blobguard.Backup, ID: "bkp-recovery"})
	res, err := r.s.Sweep(t.Context())
	if err != nil {
		t.Fatalf("Sweep = %v", err)
	}
	if !res.Held || res.Skipped == "" || fake.purgeCalls != 0 || r.leases.Takes() == 0 {
		t.Fatalf("Sweep = %+v, purge calls = %d; want held before purge", res, fake.purgeCalls)
	}
	if live, liveErr := r.leases.LiveLeases(t.Context()); liveErr != nil || live != 0 {
		t.Fatalf("live leases after held sweep = %d, %v; want none", live, liveErr)
	}
}
