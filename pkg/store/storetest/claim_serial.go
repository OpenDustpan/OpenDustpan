package storetest

import (
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Client serials of the cases. They run ahead of the serials of the server.
const (
	claimSerialHigh = 9
	claimSerialNext = claimSerialHigh + 1
	// noClientSerial stands for a claim with no last client serial.
	noClientSerial = -1
)

// claimSerials names the client serial and the server serial of one upload.
type claimSerials struct {
	client int64
	server int64
}

// declareFor creates a pending version of job with the client serial n.client
// and returns it as the merge finalizes it, with the server serial n.server.
func (w *claimFinalizeWorld) declareFor(
	t *testing.T, s ClaimFinalizeStore, job string, n claimSerials, force bool,
) workspace.StateVersion {
	t.Helper()

	in := newPendingVersion(t, w.ws, w.ws.Lock.ID, pendingInput{
		lineage: "lin-1", content: "v", serial: n.client, force: force,
	})
	in.Origin = identity.StateOrigin{Job: job, Commit: ""}
	sv := finalizedVersion(createPendingVersion(t, s, w.ns, in), now().Add(time.Hour), "v")
	sv.Serial = n.server

	return sv
}

// commitAfter finalizes sv under the claim claimID after the current version.
func (w *claimFinalizeWorld) commitAfter(
	t *testing.T, s ClaimFinalizeStore, claimID string, sv workspace.StateVersion, current workspace.StateVersionID,
) error {
	t.Helper()

	commit := w.claimAt(claimID)
	commit.Expect = current

	return finalizeForClaim(t, s, w.ns.Fence(), sv, commit)
}

// mustCommitAfter is commitAfter for a finalize that must commit.
func (w *claimFinalizeWorld) mustCommitAfter(
	t *testing.T, s ClaimFinalizeStore, claimID string, sv workspace.StateVersion, current workspace.StateVersionID,
) {
	t.Helper()

	if err := w.commitAfter(t, s, claimID, sv, current); err != nil {
		t.Fatalf("finalize the server serial %d under %s: %v", sv.Serial, claimID, err)
	}
}

// assertLastSerial fails t unless the claim id holds the last client serial
// want, or none when want is noClientSerial.
func assertLastSerial(t *testing.T, s ClaimFinalizeStore, ws workspace.ID, id string, want int64) {
	t.Helper()

	claims, err := s.ListClaims(t.Context(), ws)
	if err != nil {
		t.Fatalf("list claims: %v", err)
	}

	for i := range claims {
		if claims[i].ID != id {
			continue
		}

		got := int64(noClientSerial)
		if last := claims[i].LastClientSerial; last != nil {
			got = *last
		}

		if got != want {
			t.Fatalf("last client serial of %s = %d, want %d", id, got, want)
		}

		return
	}

	t.Fatalf("claim %s is not in the list", id)
}

// wantStaleClient fails t unless err is the stale client serial refusal that
// names the serial last.
func wantStaleClient(t *testing.T, err error, last int64) {
	t.Helper()

	stale, ok := errors.AsType[*workspace.StaleClientSerialError](err)
	if !ok || !errors.Is(err, workspace.ErrStaleSerial) || stale.Last != last {
		t.Fatalf("err = %v, want a stale client serial after %d", err, last)
	}
}

// testClaimSerialReplay proves that the commit checks the client serial that
// the version was declared with, not the server serial, against the last one of
// the claim, and that it records the serial of each commit.
func testClaimSerialReplay(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	assertLastSerial(t, s, w.ws.ID, w.claimID, noClientSerial)

	first := w.declareFor(t, s, "job-a", claimSerials{client: claimSerialHigh, server: 2}, false)
	same := w.declareFor(t, s, "job-a", claimSerials{client: claimSerialHigh, server: 3}, false)
	older := w.declareFor(t, s, "job-a", claimSerials{client: claimSerialHigh - 1, server: 3}, false)
	next := w.declareFor(t, s, "job-a", claimSerials{client: claimSerialNext, server: 3}, false)

	w.mustCommitAfter(t, s, w.claimID, first, w.base.ID)

	// The last client serial outlives the process that recorded it.
	if reopener, ok := s.(ClaimFinalizeReopener); ok {
		reopener.Reopen(t)
	}

	last := int64(claimSerialHigh)

	for _, sv := range []*workspace.StateVersion{&same, &older} {
		wantStaleClient(t, w.commitAfter(t, s, w.claimID, *sv, first.ID), last)
		w.assertPendingAndCurrent(t, s, sv.ID, first.ID)
		assertLastSerial(t, s, w.ws.ID, w.claimID, last)
	}

	w.mustCommitAfter(t, s, w.claimID, next, first.ID)

	last = claimSerialNext
	assertLastSerial(t, s, w.ws.ID, w.claimID, last)
}

// testClaimSerialFirstUpload proves that the first upload of a claim follows
// the serial of its base: the serial of the base is refused, and a serial that
// another claim already moved the workspace to commits.
func testClaimSerialFirstUpload(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	insertJobClaim(t, s, w.ns.Fence(), w.ws.ID, jobClaim{
		id: "clm-b", job: "job-b", base: w.base.ID, lease: time.Time{}, strict: workspace.StrictNone,
	})

	atBase := w.declareFor(t, s, "job-a", claimSerials{client: w.base.Serial, server: 2}, false)
	wantStaleClient(t, w.commitAfter(t, s, w.claimID, atBase, w.base.ID), w.base.Serial)
	w.assertNothingWritten(t, s, atBase.ID)

	a := w.declareFor(t, s, "job-a", claimSerials{client: 2, server: 2}, false)
	b := w.declareFor(t, s, "job-b", claimSerials{client: 2, server: 3}, false)

	w.mustCommitAfter(t, s, w.claimID, a, w.base.ID)
	assertLastSerial(t, s, w.ws.ID, "clm-b", noClientSerial)
	w.mustCommitAfter(t, s, "clm-b", b, a.ID)

	stored, err := s.CurrentStateVersion(t.Context(), w.ws.ID)
	if err != nil || stored.ID != b.ID || stored.Serial != b.Serial {
		t.Fatalf("current = %s serial %d, %v; want %s serial %d", stored.ID, stored.Serial, err, b.ID, b.Serial)
	}
}

// testClaimSerialNoBase proves that a first upload fails closed when the base
// of the claim is missing, is a version of another workspace or is still
// pending.
func testClaimSerialNoBase(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	otherLocked := lockTestWorkspace(t, s, w.ns, w.other, "alice")
	foreign := finalizedVersion(createPendingVersion(t, s, w.ns, newPendingVersion(
		t, otherLocked, otherLocked.Lock.ID, stateInput("lin-1", "other", 1),
	)), now().Add(time.Minute), "other")

	if err := finalizeRecorded(t, s, w.ns.Fence(), foreign); err != nil {
		t.Fatalf("finalize the version of the other workspace: %v", err)
	}

	for job, base := range map[string]workspace.StateVersionID{
		"job-missing": "sv-missing", "job-foreign": foreign.ID, "job-pending": w.version.ID,
	} {
		insertJobClaim(t, s, w.ns.Fence(), w.ws.ID, jobClaim{
			id: "clm-" + job, job: job, base: base, lease: time.Time{}, strict: workspace.StrictNone,
		})

		sv := w.declareFor(t, s, job, claimSerials{client: claimSerialHigh, server: 2}, false)
		if err := w.commitAfter(t, s, "clm-"+job, sv, w.base.ID); !errors.Is(err, workspace.ErrBaseSuperseded) {
			t.Fatalf("finalize under the claim of %s: err = %v, want ErrBaseSuperseded", job, err)
		}

		w.assertNothingWritten(t, s, sv.ID)
	}
}

// testClaimSerialForced proves that a forced version commits with a lower
// client serial, and that the next upload follows that serial.
func testClaimSerialForced(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	first := w.declareFor(t, s, "job-a", claimSerials{client: claimSerialHigh, server: 2}, false)
	forced := w.declareFor(t, s, "job-a", claimSerials{client: 0, server: 3}, true)
	same := w.declareFor(t, s, "job-a", claimSerials{client: 0, server: 4}, false)
	next := w.declareFor(t, s, "job-a", claimSerials{client: 1, server: 4}, false)

	w.mustCommitAfter(t, s, w.claimID, first, w.base.ID)
	w.mustCommitAfter(t, s, w.claimID, forced, first.ID)

	var last int64

	assertLastSerial(t, s, w.ws.ID, w.claimID, last)
	wantStaleClient(t, w.commitAfter(t, s, w.claimID, same, forced.ID), last)
	w.mustCommitAfter(t, s, w.claimID, next, forced.ID)
}

// testClaimSerialDirectWrite proves that a write of the job of a strict claim
// that does not merge under the claim counts as its last client serial. A later
// upload with an older document is refused, a lower direct serial does not lower
// the last one, and a forced write sets it.
func testClaimSerialDirectWrite(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	const (
		claimID = "clm-s"
		job     = "job-s"
		ahead   = claimSerialNext + 10
	)

	w := newClaimFinalizeWorld(t, s)
	insertJobClaim(t, s, w.ns.Fence(), w.ws.ID, jobClaim{
		id: claimID, job: job, base: w.base.ID, lease: time.Time{}, strict: workspace.StrictDataSource,
	})

	direct := func(serial int64, force bool, want int64) workspace.StateVersion {
		t.Helper()

		sv := w.declareFor(t, s, job, claimSerials{client: serial, server: serial}, force)
		if err := finalizeRecorded(t, s, w.ns.Fence(), sv); err != nil {
			t.Fatalf("direct write of serial %d: %v", serial, err)
		}

		assertLastSerial(t, s, w.ws.ID, claimID, want)

		return sv
	}

	written := direct(claimSerialHigh, false, claimSerialHigh)

	older := w.declareFor(t, s, job, claimSerials{client: claimSerialHigh - 1, server: claimSerialNext}, false)
	wantStaleClient(t, w.commitAfter(t, s, claimID, older, written.ID), claimSerialHigh)
	w.assertPendingAndCurrent(t, s, older.ID, written.ID)

	upload := w.declareFor(t, s, job, claimSerials{client: ahead, server: claimSerialNext}, false)
	w.mustCommitAfter(t, s, claimID, upload, written.ID)
	assertLastSerial(t, s, w.ws.ID, claimID, ahead)

	direct(claimSerialNext+1, false, ahead)
	direct(0, true, 0)
}

// testClaimSerialParallel finalizes two versions with one client serial under
// one claim at the same time. One commits, and the other is refused and stays
// pending. The refused one stays refused on a second try after the commit.
func testClaimSerialParallel(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	serials := claimSerials{client: claimSerialHigh, server: 2}
	versions := [2]workspace.StateVersion{
		w.declareFor(t, s, "job-a", serials, false), w.declareFor(t, s, "job-a", serials, false),
	}

	var (
		wg   sync.WaitGroup
		errs [2]error
	)

	for i := range versions {
		wg.Go(func() { errs[i] = w.commitAfter(t, s, w.claimID, versions[i], w.base.ID) })
	}

	wg.Wait()

	won, lost := 0, 1
	if errs[won] != nil {
		won, lost = lost, won
	}

	if errs[won] != nil || errs[lost] == nil {
		t.Fatalf("parallel finalizes = %v and %v, want one commit", errs[0], errs[1])
	}

	retry := versions[lost]
	retry.Serial++
	wantStaleClient(t, w.commitAfter(t, s, w.claimID, retry, versions[won].ID), claimSerialHigh)
	w.assertPendingAndCurrent(t, s, retry.ID, versions[won].ID)
}
