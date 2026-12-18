package unmanagedtest

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// sweepStoreCases returns the cases of the sweep store.
func sweepStoreCases() []suiteCase {
	return []suiteCase{
		{"sweep store: fence", testSweepStoreFence},
		{"sweep store: pool", testSweepStorePool},
		{"sweep store: busy", testSweepStoreBusy},
		{"sweep store: transitions", testSweepStoreTransitions},
		{"sweep store: bounds", testSweepStoreBounds},
		{"sweep store: concurrent fence", testSweepStoreConcurrentFence},
		{"sweep store: rollback", testSweepStoreRollback},
		{"sweep store: rename", testSweepStoreRename},
		{"sweep store: delete refuses a malformed name", testSweepStoreDeleteNames},
		{"sweep store: start refuses a malformed sweep", testSweepStoreStartNames},
		{"sweep store: advance refuses a malformed advance", testSweepStoreAdvanceNames},
		{"sweep store: a sweep of one namespace is not read from another", testSweepStoreCrossRead},
		{"sweep store: CompleteScan ends the claim and the sweep", testCompleteScanUploaded},
		{"sweep store: CompleteScan with the event fail ends the claim with no key", testCompleteScanFail},
		{"sweep store: CompleteScan refuses a lost or foreign claim", testCompleteScanLostClaim},
		{"sweep store: CompleteScan refuses a sweep in another state", testCompleteScanWrongState},
		{"sweep store: CompleteScan refuses an invalid completion", testCompleteScanInvalid},
		{"sweep store: CompleteScan refuses a fence of another namespace", testCompleteScanFenced},
		{"sweep store: CompleteScan rolls back when a step fails", testCompleteScanAtomic},
		{"sweep store: ScanReportKey reads the stored key", testScanReportKeyRead},
		{"sweep store: CompleteScan appends the entry of an uploaded report", testCompleteScanUploadedRecorded},
		{"sweep store: AdvanceScan appends audit entries for dispatch, claim and release", testAdvanceScanAppendsAudit},
	}
}

// scanCases returns the cases of the sweeps.
func scanCases() []suiteCase {
	return []suiteCase{
		{"sweeps: targets have unique names and a sweep pool of their namespace", testTargets},
		{"sweeps: a disabled target reads back disabled", testTargetDisabled},
		{"sweeps: a target above the limit is refused", testTargetLimit},
		{"sweeps: concurrent creates near the limit keep the target count", testCreateTargetRace},
		{"sweeps: one sweep of a target at a time", testScanBusy},
		{"sweeps: concurrent starts of a target leave one sweep", testStartScanRace},
		{"sweeps: a delete cancels the sweep that did not end", testDeleteTargetCancelsScan},
		{"sweeps: a target made again with the same name takes over no sweep", testRecreatedTargetTakesNoScan},
		{"sweeps: the delete of a target cancels only the sweeps of its ID", testDeleteTargetCancelsOnlyItsScans},
		{"sweeps: a target made again is not busy with a sweep of the old one", testRecreatedTargetIsNotBusy},
		{"sweeps: the state table holds", testScanTable},
		{"sweeps: a page size outside the bound is refused", testScansPageSize},
		{
			"sweeps: a fence of another namespace, a stale fence or an entry of another namespace refuses each write",
			testScansFenced,
		},
		{"sweeps: an audit entry of another namespace alone refuses each write", testScanEntryNamespace},
	}
}

// scanOf returns a sweep of the namespace ns: a cloud sweep of the target name
// target, or a state check.
func scanOf(ns namespace.Name, k unmanaged.ScanKind, target string) unmanaged.Scan {
	return unmanaged.Scan{
		Namespace: ns,
		Kind:      k,
		Target:    target,
		CreatedAt: at(),
		EndedAt:   time.Time{},
		ID:        "",
		Status:    "",
		StartedBy: "",
		Reason:    "",
		Scopes:    nil,
		Counts: unmanaged.ScanCounts{
			Records: 0, Managed: 0, Elsewhere: 0, NotInAnyUnit: 0, LeftBehind: 0, ManagedTwice: 0, Resolved: 0,
			Rejected: 0, OutOfScope: 0,
		},
		TargetID: "",
	}
}

func testTargets(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	h.Namespace(t, "other")
	e := auditOf("acme", "namespace:manage-sweeps")

	must(t, "create", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))
	wantErr(
		t,
		"create again",
		h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e),
		unmanaged.ErrAlreadyExists,
	)

	foreign := targetOf("acme", "foreign")
	foreign.Pool = "pool-of-other"
	wantErr(
		t,
		"create with an unknown pool",
		h.Scans.CreateTarget(t.Context(), foreign, f, e),
		unmanaged.ErrInvalidTarget,
	)

	jobs := targetOf("acme", "on-jobs")
	jobs.Pool = JobPool
	wantErr(t, "create on a job pool", h.Scans.CreateTarget(t.Context(), jobs, f, e), unmanaged.ErrInvalidTarget)

	moved := targetOf("acme", "aws")
	moved.Pool = JobPool
	wantErr(t, "move to a job pool", h.Scans.UpdateTarget(t.Context(), moved, f, e), unmanaged.ErrInvalidTarget)

	changed := targetOf("acme", "aws")
	changed.Every = 0
	must(t, "update", h.Scans.UpdateTarget(t.Context(), changed, f, e))
	wantErr(
		t,
		"update a missing target",
		h.Scans.UpdateTarget(t.Context(), targetOf("acme", "none"), f, e),
		unmanaged.ErrNotFound,
	)

	got, err := h.Scans.Targets(t.Context(), "acme")
	must(t, "targets", err)

	if len(got) != 1 || got[0].Every != 0 {
		t.Errorf("targets %+v, want the one updated target", got)
	}

	must(t, "delete", h.Scans.DeleteTarget(t.Context(), "acme", "aws", f, e))
	wantErr(t, "delete again", h.Scans.DeleteTarget(t.Context(), "acme", "aws", f, e), unmanaged.ErrNotFound)
}

// testTargetDisabled proves that the enabled flag of a target survives a
// write: a target that a person disabled reads back disabled, and an enabled
// one reads back enabled.
func testTargetDisabled(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:manage-sweeps")

	off := targetOf("acme", "aws")
	off.Enabled = false
	must(t, "create disabled", h.Scans.CreateTarget(t.Context(), off, f, e))

	got, err := h.Scans.Targets(t.Context(), "acme")
	must(t, "targets", err)

	if len(got) != 1 || got[0].Enabled {
		t.Errorf("targets %+v, want the one target disabled", got)
	}

	on := targetOf("acme", "aws")
	must(t, "update enabled", h.Scans.UpdateTarget(t.Context(), on, f, e))

	got, err = h.Scans.Targets(t.Context(), "acme")
	must(t, "targets", err)

	if len(got) != 1 || !got[0].Enabled {
		t.Errorf("targets %+v, want the one target enabled", got)
	}
}

// testTargetLimit proves the bound of the targets of a namespace: the target
// above MaxTargets is refused.
func testTargetLimit(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:manage-sweeps")

	for i := range unmanaged.MaxTargets {
		must(t, "create",
			h.Scans.CreateTarget(t.Context(), targetOf("acme", fmt.Sprintf("target-%03d", i)), f, e))
	}

	wantErr(t, "create above the limit",
		h.Scans.CreateTarget(t.Context(), targetOf("acme", "one-too-many"), f, e), unmanaged.ErrLimit)
}

// testCreateTargetRace proves the target limit under concurrency: with a
// namespace below MaxTargets, concurrent creates fill it to the limit
// exactly, and every other create returns ErrLimit.
func testCreateTargetRace(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:manage-sweeps")

	const (
		room  = 3
		calls = 8
	)

	for i := range unmanaged.MaxTargets - room {
		must(t, "create",
			h.Scans.CreateTarget(t.Context(), targetOf("acme", fmt.Sprintf("target-%03d", i)), f, e))
	}

	start := make(chan struct{})
	errs := make([]error, calls)

	var wg sync.WaitGroup

	for i := range calls {
		wg.Go(func() {
			<-start

			errs[i] = h.Scans.CreateTarget(
				t.Context(), targetOf("acme", fmt.Sprintf("race-%03d", i)), f, e,
			)
		})
	}

	close(start)
	wg.Wait()

	created := 0

	for i := range calls {
		if errs[i] == nil {
			created++

			continue
		}

		if !errors.Is(errs[i], unmanaged.ErrLimit) {
			t.Errorf("create %d: %v, want nil or ErrLimit", i, errs[i])
		}
	}

	if created != room {
		t.Errorf("%d targets created, want %d", created, room)
	}

	got, err := h.Scans.Targets(t.Context(), "acme")
	must(t, "targets", err)

	if len(got) != unmanaged.MaxTargets {
		t.Errorf("%d targets, want %d", len(got), unmanaged.MaxTargets)
	}
}

// testDeleteTargetCancelsScan proves that a delete of a target cancels its
// sweep that did not end.
func testDeleteTargetCancelsScan(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:manage-sweeps")

	must(t, "create target", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))

	s, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, e)
	must(t, "start", err)

	must(t, "delete target", h.Scans.DeleteTarget(t.Context(), "acme", "aws", f, e))

	got, err := h.Scans.Scan(t.Context(), "acme", s.ID)
	must(t, "sweep", err)

	if got.Status != unmanaged.ScanCanceled {
		t.Errorf("sweep status = %q, want canceled", got.Status)
	}
}

// testRecreatedTargetTakesNoScan proves that a sweep matches its target by the
// stable ID: a target that a person deletes and creates again with the same name
// is a new target. The sweep of the old target neither blocks a start nor shows
// in the sweeps of the new target, and the old sweeps stay as history.
func testRecreatedTargetTakesNoScan(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:start-sweep")

	must(t, "create target", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))

	targets, err := h.Scans.Targets(t.Context(), "acme")
	must(t, "targets", err)

	if len(targets) != 1 || targets[0].ID == "" {
		t.Fatalf("targets = %+v, want one target with a stable ID", targets)
	}

	oldID := targets[0].ID

	old, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, e)
	must(t, "start the old sweep", err)

	if old.TargetID != oldID {
		t.Errorf("sweep target ID = %q, want %q", old.TargetID, oldID)
	}

	// A caller cannot choose the target ID of a sweep.
	forged := scanOf(f.Namespace, unmanaged.ScanCloud, "aws")
	forged.TargetID = "utg-forged"

	_, err = h.Scans.StartScan(t.Context(), forged, f, e)
	wantErr(t, "start with a forged target ID", err, unmanaged.ErrScanBusy)

	must(t, "delete target", h.Scans.DeleteTarget(t.Context(), "acme", "aws", f, e))

	// The sweeps of the deleted target stay as history under its name.
	history, err := h.Scans.Scans(t.Context(), "acme", "aws", "", unmanaged.MaxPage)
	must(t, "sweeps of the deleted target", err)

	if len(history) != 1 || history[0].ID != old.ID {
		t.Fatalf("sweeps of the deleted target = %+v, want the old sweep", history)
	}

	must(t, "create the target again", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))

	targets, err = h.Scans.Targets(t.Context(), "acme")
	must(t, "targets again", err)

	if len(targets) != 1 || targets[0].ID == "" || targets[0].ID == oldID {
		t.Fatalf("targets = %+v, want one target with a new stable ID", targets)
	}

	fresh, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, e)
	must(t, "start on the target made again", err)

	if fresh.TargetID != targets[0].ID {
		t.Errorf("sweep target ID = %q, want %q", fresh.TargetID, targets[0].ID)
	}

	got, err := h.Scans.Scans(t.Context(), "acme", "aws", "", unmanaged.MaxPage)
	must(t, "sweeps of the target made again", err)

	if len(got) != 1 || got[0].ID != fresh.ID {
		t.Errorf("sweeps of the target made again = %+v, want only the new sweep", got)
	}

	checkUpdateKeepsID(t, h, f, e, fresh)
	checkOldScanStaysCanceled(t, h, old, fresh)
}

// testDeleteTargetCancelsOnlyItsScans proves that the delete of a target
// cancels the open sweeps of that target only: the open sweep of another
// target of the namespace stays open.
func testDeleteTargetCancelsOnlyItsScans(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:start-sweep")

	must(t, "create target aws", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))
	must(t, "create target gcp", h.Scans.CreateTarget(t.Context(), targetOf("acme", "gcp"), f, e))

	aws, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, e)
	must(t, "start the sweep of aws", err)

	gcp, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "gcp"), f, e)
	must(t, "start the sweep of gcp", err)

	must(t, "delete target aws", h.Scans.DeleteTarget(t.Context(), "acme", "aws", f, e))

	wantScanStatus(t, h, "sweep of the deleted target", aws.ID, unmanaged.ScanCanceled)

	gcpNow, err := h.Scans.Scan(t.Context(), "acme", gcp.ID)
	must(t, "sweep of gcp", err)

	if gcpNow.Status.Terminal() {
		t.Errorf("sweep of gcp status = %q, want a sweep that did not end", gcpNow.Status)
	}
}

// testRecreatedTargetIsNotBusy proves that the open sweep of a deleted target
// does not block a sweep of a target that a person made again with the same
// name. A sweep in the match keeps its status after the delete of its target,
// so it is the sweep that stays open.
func testRecreatedTargetIsNotBusy(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:start-sweep")
	old := runningScan(t, h, f, "aws")

	_, err := h.Scans.CompleteScan(t.Context(), completionOf(t, h, f.Namespace, old.ID, nil), f,
		auditOf("acme", "namespace:complete-sweep"))
	must(t, "complete the old sweep", err)

	wantScanStatus(t, h, "old sweep in the match", old.ID, unmanaged.ScanMatching)

	must(t, "delete target", h.Scans.DeleteTarget(t.Context(), "acme", "aws", f, e))

	wantScanStatus(t, h, "old sweep after the delete", old.ID, unmanaged.ScanMatching)

	must(t, "create the target again", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))

	fresh, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, e)
	must(t, "start on the target made again", err)

	if fresh.TargetID == old.TargetID {
		t.Errorf("sweep target ID = %q, want the ID of the target made again", fresh.TargetID)
	}
}

// checkUpdateKeepsID proves that an update keeps the stable ID of the target.
func checkUpdateKeepsID(t *testing.T, h Harness, f namespace.Fence, e audit.Entry, fresh unmanaged.Scan) {
	t.Helper()

	must(t, "update", h.Scans.UpdateTarget(t.Context(), targetOf("acme", "aws"), f, e))

	targets, err := h.Scans.Targets(t.Context(), "acme")
	must(t, "targets after the update", err)

	if len(targets) != 1 || targets[0].ID != fresh.TargetID {
		t.Errorf("targets after the update = %+v, want the ID %q", targets, fresh.TargetID)
	}
}

// checkOldScanStaysCanceled proves that the first delete canceled the old sweep
// and that the sweep of the new target did not end.
func checkOldScanStaysCanceled(t *testing.T, h Harness, old, fresh unmanaged.Scan) {
	t.Helper()

	oldNow, err := h.Scans.Scan(t.Context(), "acme", old.ID)
	must(t, "old sweep", err)

	if oldNow.Status != unmanaged.ScanCanceled {
		t.Errorf("old sweep status = %q, want canceled by the first delete", oldNow.Status)
	}

	freshNow, err := h.Scans.Scan(t.Context(), "acme", fresh.ID)
	must(t, "new sweep", err)

	if freshNow.Status.Terminal() {
		t.Errorf("new sweep status = %q, want a sweep that did not end", freshNow.Status)
	}
}

func testScanBusy(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:start-sweep")

	must(t, "create target", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))

	first, err := h.Scans.StartScan(
		t.Context(),
		unmanaged.Scan{
			Namespace: "acme",
			Kind:      unmanaged.ScanCloud,
			Target:    "aws",
			CreatedAt: at(),
			EndedAt:   time.Time{},
			ID:        "",
			Status:    "",
			StartedBy: "",
			Reason:    "",
			Scopes:    nil,
			Counts: unmanaged.ScanCounts{
				Records:      0,
				Managed:      0,
				Elsewhere:    0,
				NotInAnyUnit: 0,
				LeftBehind:   0,
				ManagedTwice: 0,
				Resolved:     0,
				Rejected:     0,
				OutOfScope:   0,
			},
			TargetID: "",
		},
		f,
		e,
	)
	must(t, "start", err)

	if first.ID == "" || first.Status != unmanaged.ScanQueued {
		t.Errorf("sweep %+v, want an ID and the status queued", first)
	}

	_, err = h.Scans.StartScan(
		t.Context(),
		unmanaged.Scan{
			Namespace: "acme",
			Kind:      unmanaged.ScanCloud,
			Target:    "aws",
			CreatedAt: at(),
			EndedAt:   time.Time{},
			ID:        "",
			Status:    "",
			StartedBy: "",
			Reason:    "",
			Scopes:    nil,
			Counts: unmanaged.ScanCounts{
				Records:      0,
				Managed:      0,
				Elsewhere:    0,
				NotInAnyUnit: 0,
				LeftBehind:   0,
				ManagedTwice: 0,
				Resolved:     0,
				Rejected:     0,
				OutOfScope:   0,
			},
			TargetID: "",
		},
		f,
		e,
	)
	wantErr(t, "start a second sweep", err, unmanaged.ErrScanBusy)

	_, err = h.Scans.StartScan(
		t.Context(),
		unmanaged.Scan{
			Namespace: "acme",
			Kind:      unmanaged.ScanCloud,
			Target:    "none",
			CreatedAt: at(),
			EndedAt:   time.Time{},
			ID:        "",
			Status:    "",
			StartedBy: "",
			Reason:    "",
			Scopes:    nil,
			Counts: unmanaged.ScanCounts{
				Records:      0,
				Managed:      0,
				Elsewhere:    0,
				NotInAnyUnit: 0,
				LeftBehind:   0,
				ManagedTwice: 0,
				Resolved:     0,
				Rejected:     0,
				OutOfScope:   0,
			},
			TargetID: "",
		},
		f,
		e,
	)
	wantErr(t, "start a sweep of a missing target", err, unmanaged.ErrNotFound)

	_, err = h.Scans.AdvanceScan(
		t.Context(),
		unmanaged.ScanAdvance{
			Namespace: "acme",
			ID:        first.ID,
			Event:     unmanaged.ScanEventCancel,
			Update:    unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
		},
		f,
		e,
	)
	must(t, "cancel", err)

	_, err = h.Scans.StartScan(
		t.Context(),
		unmanaged.Scan{
			Namespace: "acme",
			Kind:      unmanaged.ScanCloud,
			Target:    "aws",
			CreatedAt: at(),
			EndedAt:   time.Time{},
			ID:        "",
			Status:    "",
			StartedBy: "",
			Reason:    "",
			Scopes:    nil,
			Counts: unmanaged.ScanCounts{
				Records:      0,
				Managed:      0,
				Elsewhere:    0,
				NotInAnyUnit: 0,
				LeftBehind:   0,
				ManagedTwice: 0,
				Resolved:     0,
				Rejected:     0,
				OutOfScope:   0,
			},
			TargetID: "",
		},
		f,
		e,
	)
	must(t, "start after the end of the first", err)
}

// testStartScanRace proves the busy rule under concurrency: of concurrent
// starts of one target, one starts a sweep and every other start returns
// ErrScanBusy.
func testStartScanRace(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:start-sweep")

	must(t, "create target", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))

	const calls = 8

	start := make(chan struct{})
	scans := make([]unmanaged.Scan, calls)
	errs := make([]error, calls)

	var wg sync.WaitGroup

	for i := range calls {
		wg.Go(func() {
			<-start

			scans[i], errs[i] = h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, e)
		})
	}

	close(start)
	wg.Wait()

	started := 0

	for i := range calls {
		if errs[i] == nil {
			started++

			if scans[i].ID == "" || scans[i].Status != unmanaged.ScanQueued {
				t.Errorf("start %d: sweep %+v, want an ID and the status queued", i, scans[i])
			}

			continue
		}

		if !errors.Is(errs[i], unmanaged.ErrScanBusy) {
			t.Errorf("start %d: %v, want nil or ErrScanBusy", i, errs[i])
		}
	}

	if started != 1 {
		t.Errorf("%d sweeps started, want 1", started)
	}
}

func testScanTable(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:start-sweep")

	s, err := h.Scans.StartScan(
		t.Context(),
		unmanaged.Scan{
			Namespace: "acme",
			Kind:      unmanaged.ScanState,
			CreatedAt: at(),
			EndedAt:   time.Time{},
			ID:        "",
			Target:    "",
			Status:    "",
			StartedBy: "",
			Reason:    "",
			Scopes:    nil,
			Counts: unmanaged.ScanCounts{
				Records:      0,
				Managed:      0,
				Elsewhere:    0,
				NotInAnyUnit: 0,
				LeftBehind:   0,
				ManagedTwice: 0,
				Resolved:     0,
				Rejected:     0,
				OutOfScope:   0,
			},
			TargetID: "",
		},
		f,
		e,
	)
	must(t, "start", err)

	_, err = h.Scans.AdvanceScan(
		t.Context(),
		unmanaged.ScanAdvance{
			Namespace: "acme",
			ID:        s.ID,
			Event:     unmanaged.ScanEventDispatch,
			Update:    unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
		},
		f,
		e,
	)
	wantErr(t, "dispatch a state check", err, unmanaged.ErrTransition)

	_, err = h.Scans.AdvanceScan(
		t.Context(),
		unmanaged.ScanAdvance{
			Namespace: "acme",
			ID:        "scn-none",
			Event:     unmanaged.ScanEventCancel,
			Update:    unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
		},
		f,
		e,
	)
	wantErr(t, "advance a missing sweep", err, unmanaged.ErrNotFound)

	counts := unmanaged.ScanCounts{
		Records:      3,
		LeftBehind:   1,
		Managed:      0,
		Elsewhere:    0,
		NotInAnyUnit: 0,
		ManagedTwice: 0,
		Resolved:     0,
		Rejected:     0,
		OutOfScope:   0,
	}

	for _, ev := range []unmanaged.ScanEvent{unmanaged.ScanEventUploaded, unmanaged.ScanEventMatched} {
		s, err = h.Scans.AdvanceScan(
			t.Context(),
			unmanaged.ScanAdvance{
				Namespace: "acme",
				ID:        s.ID,
				Event:     ev,
				Update:    unmanaged.ScanUpdate{Counts: &counts, Scopes: nil, Reason: ""},
			},
			f,
			e,
		)
		must(t, string(ev), err)
	}

	got, err := h.Scans.Scan(t.Context(), "acme", s.ID)
	must(t, "sweep", err)

	if got.Status != unmanaged.ScanSucceeded || got.Counts != counts {
		t.Errorf("sweep %+v, want succeeded with its counts", got)
	}

	list, err := h.Scans.Scans(t.Context(), "acme", "", "", 10)
	must(t, "sweeps", err)

	if len(list) != 1 || list[0].ID != s.ID {
		t.Errorf("sweeps %+v, want the one sweep", list)
	}
}

// testScansPageSize proves the page bound of the sweep list: a limit below 1
// or above MaxPage is refused with ErrLimit, and the bounds themselves are
// accepted.
func testScansPageSize(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:start-sweep")

	_, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanState, ""), f, e)
	must(t, "start", err)

	for _, tc := range []struct {
		name  string
		limit int
		want  error
	}{
		{"zero", 0, unmanaged.ErrLimit},
		{"negative", -1, unmanaged.ErrLimit},
		{"above the bound", unmanaged.MaxPage + 1, unmanaged.ErrLimit},
		{"above 32 bits", 1 << 32, unmanaged.ErrLimit},
		{"one", 1, nil},
		{"the bound", unmanaged.MaxPage, nil},
	} {
		got, err := h.Scans.Scans(t.Context(), "acme", "", "", tc.limit)

		if tc.want != nil {
			wantErr(t, tc.name, err, tc.want)

			continue
		}

		must(t, tc.name, err)

		if len(got) != 1 {
			t.Errorf("%s: %d sweeps, want the one sweep", tc.name, len(got))
		}
	}
}

// testScansFenced proves that every write of the sweep store refuses a fence
// that names another namespace, a fence that a failover made stale, and an
// entry that names another namespace, and that the refused write changes
// nothing.
func testScansFenced(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	other := h.Namespace(t, "other")
	e := auditOf("acme", "namespace:manage-sweeps")
	foreign := auditOf("other", "namespace:manage-sweeps")

	must(t, "create target", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))

	scan, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanState, ""), f, e)
	must(t, "start", err)

	bad := []struct {
		name  string
		fence namespace.Fence
	}{
		{"a fence of another namespace", other},
		{"a stale fence", stale(f)},
	}

	writes := []struct {
		name  string
		call  func(fence namespace.Fence, e audit.Entry) error
		check func(t *testing.T, what string)
	}{
		{
			name: "create a target",
			call: func(fence namespace.Fence, e audit.Entry) error {
				return h.Scans.CreateTarget(t.Context(), targetOf("acme", "second"), fence, e)
			},
			check: func(t *testing.T, what string) {
				t.Helper()

				wantOnlyTarget(t, h, what)
			},
		},
		{
			name: "update a target",
			call: func(fence namespace.Fence, e audit.Entry) error {
				changed := targetOf("acme", "aws")
				changed.Every = 0

				return h.Scans.UpdateTarget(t.Context(), changed, fence, e)
			},
			check: func(t *testing.T, what string) {
				t.Helper()

				wantOnlyTarget(t, h, what)
			},
		},
		{
			name: "delete a target",
			call: func(fence namespace.Fence, e audit.Entry) error {
				return h.Scans.DeleteTarget(t.Context(), "acme", "aws", fence, e)
			},
			check: func(t *testing.T, what string) {
				t.Helper()

				wantOnlyTarget(t, h, what)
			},
		},
		{
			name: "start a sweep",
			call: func(fence namespace.Fence, e audit.Entry) error {
				_, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), fence, e)

				return err
			},
			check: func(t *testing.T, what string) {
				t.Helper()

				wantNoSweepOfTarget(t, h, what, "aws")
			},
		},
		{
			name: "advance a sweep",
			call: func(fence namespace.Fence, e audit.Entry) error {
				_, err := h.Scans.AdvanceScan(t.Context(), unmanaged.ScanAdvance{
					Namespace: "acme",
					ID:        scan.ID,
					Event:     unmanaged.ScanEventCancel,
					Update:    unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
				}, fence, e)

				return err
			},
			check: func(t *testing.T, what string) {
				t.Helper()

				wantScanStatus(t, h, what, scan.ID, unmanaged.ScanQueued)
			},
		},
	}

	for _, tc := range writes {
		for _, b := range bad {
			what := tc.name + " under " + b.name

			wantErr(t, what, tc.call(b.fence, e), namespace.ErrFenced)
			tc.check(t, what)
		}
	}

	for _, tc := range writes {
		what := tc.name + " with an entry of another namespace"

		wantErr(t, what, tc.call(f, foreign), audit.ErrInvalidEntry)
		tc.check(t, what)
	}
}

// testScanEntryNamespace proves that each write of the sweep store refuses an
// audit entry that names another namespace while the fence, the target and the
// sweep all name one namespace, and that the refused write changes nothing. The
// entry names a namespace that exists, so only the check of the store against
// the fence refuses it: the removal of that check fails a row of this test.
func testScanEntryNamespace(t *testing.T, h Harness) {
	t.Helper()

	f := h.Namespace(t, "acme")
	h.Namespace(t, "other")
	e := auditOf("acme", "namespace:manage-sweeps")
	foreign := auditOf("other", "namespace:manage-sweeps")

	must(t, "create target", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))

	scan, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanState, ""), f, e)
	must(t, "start", err)

	// The order keeps each row a proof of its own call: the delete row runs
	// after the start row, so a start that the check no longer refuses writes a
	// cloud sweep of the target before the delete can remove the target.
	for _, tc := range []struct {
		name  string
		call  func(t *testing.T, fence namespace.Fence) error
		check func(t *testing.T, what string)
	}{
		{
			name: "create a target",
			call: func(t *testing.T, fence namespace.Fence) error {
				t.Helper()

				return h.Scans.CreateTarget(t.Context(), targetOf("acme", "second"), fence, foreign)
			},
			check: func(t *testing.T, what string) {
				t.Helper()

				wantOnlyTarget(t, h, what)
			},
		},
		{
			name: "update a target",
			call: func(t *testing.T, fence namespace.Fence) error {
				t.Helper()

				changed := targetOf("acme", "aws")
				changed.Every = 0

				return h.Scans.UpdateTarget(t.Context(), changed, fence, foreign)
			},
			check: func(t *testing.T, what string) {
				t.Helper()

				wantOnlyTarget(t, h, what)
			},
		},
		{
			name: "start a sweep",
			call: func(t *testing.T, fence namespace.Fence) error {
				t.Helper()

				_, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), fence, foreign)

				return err
			},
			check: func(t *testing.T, what string) {
				t.Helper()

				wantNoSweepOfTarget(t, h, what, "aws")
			},
		},
		{
			name: "delete a target",
			call: func(t *testing.T, fence namespace.Fence) error {
				t.Helper()

				return h.Scans.DeleteTarget(t.Context(), "acme", "aws", fence, foreign)
			},
			check: func(t *testing.T, what string) {
				t.Helper()

				wantOnlyTarget(t, h, what)
			},
		},
		{
			name: "advance a sweep",
			call: func(t *testing.T, fence namespace.Fence) error {
				t.Helper()

				_, err := h.Scans.AdvanceScan(t.Context(), unmanaged.ScanAdvance{
					Namespace: "acme", ID: scan.ID, Event: unmanaged.ScanEventCancel,
					Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
				}, fence, foreign)

				return err
			},
			check: func(t *testing.T, what string) {
				t.Helper()

				wantScanStatus(t, h, what, scan.ID, unmanaged.ScanQueued)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			what := tc.name + " with an entry of another namespace"

			wantErr(t, what, tc.call(t, f), audit.ErrInvalidEntry)
			tc.check(t, what)
		})
	}
}

// wantOnlyTarget checks that acme holds only the target aws, with the
// schedule of the fixture.
func wantOnlyTarget(t *testing.T, h Harness, what string) {
	t.Helper()

	got, err := h.Scans.Targets(t.Context(), "acme")
	must(t, what+": targets", err)

	if len(got) != 1 || got[0].Name != "aws" || got[0].Every != 24*time.Hour {
		t.Errorf("%s: targets %+v, want the target aws with its schedule", what, got)
	}
}

// wantNoSweepOfTarget checks that acme holds no sweep of the target name.
func wantNoSweepOfTarget(t *testing.T, h Harness, what, target string) {
	t.Helper()

	got, err := h.Scans.Scans(t.Context(), "acme", target, "", unmanaged.MaxPage)
	must(t, what+": sweeps", err)

	if len(got) != 0 {
		t.Errorf("%s: sweeps %+v, want none of the target %s", what, got, target)
	}
}

// wantScanStatus checks the status of the sweep id of acme.
func wantScanStatus(t *testing.T, h Harness, what, id string, status unmanaged.ScanStatus) {
	t.Helper()

	got, err := h.Scans.Scan(t.Context(), "acme", id)
	must(t, what+": sweep", err)

	if got.Status != status {
		t.Errorf("%s: sweep status = %q, want %q", what, got.Status, status)
	}
}

func testSweepStoreFence(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:manage-sweeps")
	must(t, "create", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))
	wantErr(t, "stale create",
		h.Scans.CreateTarget(t.Context(), targetOf("acme", "b"), stale(f), e), namespace.ErrFenced)
	wantErr(t, "stale delete", h.Scans.DeleteTarget(t.Context(), "acme", "aws", stale(f), e), namespace.ErrFenced)
	got, err := h.Scans.Targets(t.Context(), "acme")
	must(t, "targets", err)
	if len(got) != 1 || got[0].Name != "aws" {
		t.Errorf("targets after stale fence writes: %+v", got)
	}

	// A namespace that has no row.
	ghost := namespace.Fence{Namespace: "ghost", FailoverVersion: 1}
	wantErr(t, "missing namespace",
		h.Scans.CreateTarget(t.Context(), targetOf("ghost", "aws"), ghost, auditOf("ghost", "namespace:manage-sweeps")),
		namespace.ErrFenced)
	_, err = h.Scans.StartScan(t.Context(), scanOf("ghost", unmanaged.ScanState, ""), ghost,
		auditOf("ghost", "namespace:start-sweep"))
	wantErr(t, "start in a missing namespace", err, namespace.ErrFenced)

	// A namespace that a purge deleted.
	if h.PurgeNamespace != nil {
		gf := h.Namespace(t, "gone")
		h.PurgeNamespace(t, "gone")
		wantErr(t, "deleted namespace",
			h.Scans.CreateTarget(t.Context(), targetOf("gone", "aws"), gf, auditOf("gone", "namespace:manage-sweeps")),
			namespace.ErrFenced)
	}

	// A write in one namespace leaves the rows of another. The namespace other
	// holds a target of the same name as the target of acme that the writes
	// below change and delete.
	of := h.Namespace(t, "other")
	oe := auditOf("other", "namespace:manage-sweeps")
	must(t, "create in other", h.Scans.CreateTarget(t.Context(), targetOf("other", "aws"), of, oe))
	must(t, "create gcp in other", h.Scans.CreateTarget(t.Context(), targetOf("other", "gcp"), of, oe))
	before, err := h.Scans.Targets(t.Context(), "other")
	must(t, "targets of other before", err)
	if len(before) != 2 {
		t.Fatalf("targets of other before the writes to acme: %+v, want 2", before)
	}

	// The sweep of other/aws is open while acme deletes its own target aws:
	// the cancel of the delete must stay in acme.
	open, err := h.Scans.StartScan(t.Context(), scanOf("other", unmanaged.ScanCloud, "aws"), of,
		auditOf("other", "namespace:start-sweep"))
	must(t, "start in other", err)

	changed := targetOf("acme", "aws")
	changed.Enabled = false
	must(t, "update in acme", h.Scans.UpdateTarget(t.Context(), changed, f, e))
	must(t, "delete in acme", h.Scans.DeleteTarget(t.Context(), "acme", "aws", f, e))

	after, err := h.Scans.Targets(t.Context(), "other")
	must(t, "targets of other after", err)
	if !reflect.DeepEqual(after, before) {
		t.Errorf("targets of other after writes to acme: %+v, want %+v", after, before)
	}

	kept, err := h.Scans.Scan(t.Context(), "other", open.ID)
	must(t, "sweep of other after the delete in acme", err)
	if kept.Status != unmanaged.ScanQueued {
		t.Errorf("sweep of other/aws after the delete of acme/aws = %q, want %q", kept.Status, unmanaged.ScanQueued)
	}
}

func testSweepStorePool(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	f := h.Namespace(t, "acme")
	h.Namespace(t, "other")
	e := auditOf("acme", "namespace:manage-sweeps")
	jobs := targetOf("acme", "jobs")
	jobs.Pool = JobPool
	wantErr(t, "jobs pool", h.Scans.CreateTarget(t.Context(), jobs, f, e), unmanaged.ErrInvalidTarget)

	missing := targetOf("acme", "missing")
	missing.Pool = "missing-pool"
	wantErr(t, "unknown pool", h.Scans.CreateTarget(t.Context(), missing, f, e), unmanaged.ErrInvalidTarget)

	// A sweep pool that exists in another namespace only.
	if h.Pool != nil {
		h.Pool(t, "other", "other-sweepers", PurposeSweeps)
		foreign := targetOf("acme", "foreign")
		foreign.Pool = "other-sweepers"
		wantErr(t, "sweep pool of another namespace",
			h.Scans.CreateTarget(t.Context(), foreign, f, e), unmanaged.ErrInvalidTarget)
	}

	for _, pool := range []string{"", "Bad Pool!", "../pool", strings.Repeat("p", 300)} {
		bad := targetOf("acme", "bad-pool")
		bad.Pool = pool
		wantErr(t, fmt.Sprintf("malformed pool %.10q", pool),
			h.Scans.CreateTarget(t.Context(), bad, f, e), unmanaged.ErrInvalidTarget)
	}

	bad := targetOf("Bad Namespace!", "aws")
	wantErr(t, "malformed namespace",
		h.Scans.CreateTarget(t.Context(), bad, namespace.Fence{Namespace: bad.Namespace, FailoverVersion: 1},
			auditOf("acme", "namespace:manage-sweeps")), unmanaged.ErrInvalidTarget)

	ok := targetOf("acme", "aws")
	must(t, "sweep pool of team", h.Scans.CreateTarget(t.Context(), ok, f, e))

	moved := targetOf("acme", "aws")
	moved.Pool = JobPool
	wantErr(t, "update to jobs pool", h.Scans.UpdateTarget(t.Context(), moved, f, e), unmanaged.ErrInvalidTarget)

	// A pool that is deleted or changed after the save. Only an adapter without
	// a foreign key from targets to pools can hold this state.
	if h.SetPool != nil {
		se := auditOf("acme", "namespace:start-sweep")

		h.SetPool(t, "acme", Pool, PurposeJobs)
		_, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, se)
		wantErr(t, "start on a pool of another purpose", err, unmanaged.ErrInvalidTarget)
		wantNoSweepOfTarget(t, h, "start on a pool of another purpose", "aws")

		// The SQL adapters read the target joined to its pool, so a target
		// whose pool is gone reads as not found; the refusal and the absent
		// sweep are what the spec asks.
		h.SetPool(t, "acme", Pool, "")
		_, err = h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, se)
		if !errors.Is(err, unmanaged.ErrInvalidTarget) && !errors.Is(err, unmanaged.ErrNotFound) {
			t.Errorf("start on a deleted pool: %v, want ErrInvalidTarget or ErrNotFound", err)
		}
		wantNoSweepOfTarget(t, h, "start on a deleted pool", "aws")
	}
}

func testSweepStoreBusy(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:start-sweep")
	must(t, "create target", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))
	open, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, e)
	must(t, "start", err)
	_, err = h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, e)
	wantErr(t, "busy", err, unmanaged.ErrScanBusy)

	endEachWay(t, h, f, e, open)

	// Two simultaneous starts on one target: the second sweep is open now, so
	// end it and race on the free target.
	got, err := h.Scans.Scans(t.Context(), "acme", "aws", "", unmanaged.MaxPage)
	must(t, "sweeps", err)
	for i := range got {
		if got[i].Status.Terminal() {
			continue
		}
		_, err = h.Scans.AdvanceScan(t.Context(), unmanaged.ScanAdvance{
			Namespace: "acme", ID: got[i].ID, Event: unmanaged.ScanEventCancel,
			Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
		}, f, e)
		must(t, "end the open sweep", err)
	}

	wantOneConcurrentStart(t, h, f, e, len(got))
}

// endEachWay ends the open sweep of the target aws of acme in each end
// status, and checks that each ended sweep accepts a new start. The expired
// path is a dispatched sweep that receives the expire event. The last start
// stays open.
func endEachWay(t *testing.T, h Harness, f namespace.Fence, e audit.Entry, open unmanaged.Scan) {
	t.Helper()

	var err error

	for _, end := range []struct {
		status unmanaged.ScanStatus
		events []unmanaged.ScanEvent
	}{
		{unmanaged.ScanSucceeded, []unmanaged.ScanEvent{
			unmanaged.ScanEventDispatch, unmanaged.ScanEventClaim, unmanaged.ScanEventUploaded, unmanaged.ScanEventMatched,
		}},
		{unmanaged.ScanFailed, []unmanaged.ScanEvent{
			unmanaged.ScanEventDispatch, unmanaged.ScanEventClaim, unmanaged.ScanEventFail,
		}},
		{unmanaged.ScanCanceled, []unmanaged.ScanEvent{unmanaged.ScanEventCancel}},
		{unmanaged.ScanExpired, []unmanaged.ScanEvent{unmanaged.ScanEventDispatch, unmanaged.ScanEventExpire}},
	} {
		what := "end " + string(end.status)
		for _, ev := range end.events {
			reason := ""
			if ev == unmanaged.ScanEventFail {
				reason = "the command failed"
			}
			_, err = h.Scans.AdvanceScan(t.Context(), unmanaged.ScanAdvance{
				Namespace: "acme", ID: open.ID, Event: ev,
				Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: reason},
			}, f, e)
			must(t, what+": "+string(ev), err)
		}
		wantScanStatus(t, h, what, open.ID, end.status)

		open, err = h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, e)
		must(t, "start after the sweep is "+string(end.status), err)
	}
}

// wantOneConcurrentStart races eight starts on the free target aws of acme,
// which has before sweeps, and checks that exactly one start succeeds.
func wantOneConcurrentStart(t *testing.T, h Harness, f namespace.Fence, e audit.Entry, before int) {
	t.Helper()

	const calls = 8
	errs := make([]error, calls)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range calls {
		wg.Go(func() {
			<-start
			_, errs[i] = h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, e)
		})
	}
	close(start)
	wg.Wait()

	started := 0
	for i, err := range errs {
		switch {
		case err == nil:
			started++
		case !errors.Is(err, unmanaged.ErrScanBusy):
			t.Errorf("start %d: %v, want nil or ErrScanBusy", i, err)
		default:
			// A busy refusal: the other start won.
		}
	}
	if started != 1 {
		t.Errorf("%d concurrent starts succeeded, want exactly 1", started)
	}

	got, err := h.Scans.Scans(t.Context(), "acme", "aws", "", unmanaged.MaxPage)
	must(t, "sweeps", err)
	if len(got) != before+1 {
		t.Errorf("%d sweeps, want %d", len(got), before+1)
	}
}

func testSweepStoreTransitions(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	testScanTable(t, h)
	f := h.Namespace(t, "acme2")
	e := auditOf("acme2", "namespace:start-sweep")
	s, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanState, ""), f, e)
	must(t, "start", err)
	_, err = h.Scans.AdvanceScan(t.Context(), unmanaged.ScanAdvance{
		Namespace: "acme2", ID: s.ID, Event: unmanaged.ScanEventDispatch,
		Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
	}, f, e)
	wantErr(t, "dispatch a state check", err, unmanaged.ErrTransition)
	queued, err := h.Scans.Scan(t.Context(), "acme2", s.ID)
	must(t, "sweep after the refused dispatch", err)
	if queued.Status != unmanaged.ScanQueued {
		t.Errorf("status after the refused dispatch = %q, want %q", queued.Status, unmanaged.ScanQueued)
	}
	_, err = h.Scans.AdvanceScan(t.Context(), unmanaged.ScanAdvance{
		Namespace: "acme2", ID: s.ID, Event: unmanaged.ScanEventUploaded,
		Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
	}, f, e)
	must(t, "uploaded", err)
	_, err = h.Scans.AdvanceScan(t.Context(), unmanaged.ScanAdvance{
		Namespace: "acme2", ID: s.ID, Event: unmanaged.ScanEventMatched,
		Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
	}, f, e)
	must(t, "matched", err)
	_, err = h.Scans.AdvanceScan(t.Context(), unmanaged.ScanAdvance{
		Namespace: "acme2", ID: s.ID, Event: unmanaged.ScanEventUploaded,
		Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
	}, f, e)
	wantErr(t, "event after end", err, unmanaged.ErrTransition)

	// The refused event keeps the status of the ended sweep.
	kept, err := h.Scans.Scan(t.Context(), "acme2", s.ID)
	must(t, "sweep after the refused event", err)
	if kept.Status != unmanaged.ScanSucceeded {
		t.Errorf("status after the refused event = %q, want %q", kept.Status, unmanaged.ScanSucceeded)
	}
}

func testSweepStoreBounds(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	testScansPageSize(t, h)

	// Only an adapter that holds the finding store runs the batch bound.
	if h.Findings == nil {
		return
	}

	// A second namespace: the page case above leaves a sweep open in acme.
	f := h.Namespace(t, "acme2")
	s := matchingScan(t, h, f, unmanaged.ScanState, nil)

	obs := make([]unmanaged.Observation, 0, unmanaged.MaxObservations+1)
	for i := range unmanaged.MaxObservations + 1 {
		obs = append(obs, observation(AWSKey(fmt.Sprintf("bucket-%04d", i)), unmanaged.ClassNotInAnyUnit))
	}

	_, err := h.Findings.Record(t.Context(), s, obs, at(), f)
	wantErr(t, "1001 observations", err, unmanaged.ErrLimit)

	none, err := h.Findings.List(
		t.Context(), "acme2",
		unmanaged.Filter{Unit: nil, Provider: "", Scope: "", Type: "", Kinds: nil, Statuses: nil},
		"", unmanaged.MaxPage,
	)
	must(t, "list", err)
	if len(none) != 0 {
		t.Errorf("%d findings after a refused batch, want none", len(none))
	}

	_, err = h.Findings.Record(t.Context(), s, obs[:unmanaged.MaxObservations], at(), f)
	must(t, "1000 observations", err)
}

func testSweepStoreConcurrentFence(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	f := h.Namespace(t, "acme")
	if h.Failover == nil {
		t.Skip("adapter cannot change the failover version")
	}
	e := auditOf("acme", "namespace:manage-sweeps")
	const calls = 8
	start := make(chan struct{})
	errs := make([]error, calls+1)
	var wg sync.WaitGroup
	for i := range calls {
		wg.Go(func() {
			<-start
			errs[i] = h.Scans.CreateTarget(t.Context(), targetOf("acme", fmt.Sprintf("t-%d", i)), f, e)
		})
	}
	// The failover version changes while the writes run. Failover returns its
	// error: a test may stop only on its own goroutine.
	var (
		live        namespace.Fence
		failoverErr error
	)
	wg.Go(func() {
		<-start
		live, failoverErr = h.Failover(t.Context(), "acme")
	})
	close(start)
	wg.Wait()
	must(t, "failover", failoverErr)

	created := 0
	for i := range calls {
		switch {
		case errs[i] == nil:
			created++
		case !errors.Is(errs[i], namespace.ErrFenced):
			t.Errorf("create %d: %v, want nil or ErrFenced", i, errs[i])
		default:
			// A fenced refusal: the failover version changed first.
		}
	}

	// After the change, the old fence is stale for every write.
	wantErr(t, "write with the old fence", h.Scans.CreateTarget(t.Context(), targetOf("acme", "late"), f, e),
		namespace.ErrFenced)
	must(t, "write with the new fence", h.Scans.CreateTarget(t.Context(), targetOf("acme", "late"), live, e))

	got, err := h.Scans.Targets(t.Context(), "acme")
	must(t, "targets", err)
	if len(got) != created+1 {
		t.Errorf("%d targets, want %d: each refused write leaves no row", len(got), created+1)
	}
}

func testSweepStoreRollback(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:manage-sweeps")
	must(t, "create", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))
	wantErr(t, "bad fence", h.Scans.DeleteTarget(t.Context(), "acme", "aws", stale(f), e), namespace.ErrFenced)

	// Writes that fail after the fence check: the fence is live, and the
	// pool, the target or the sweep is refused inside the write.
	jobs := targetOf("acme", "on-jobs")
	jobs.Pool = JobPool
	wantErr(t, "jobs pool", h.Scans.CreateTarget(t.Context(), jobs, f, e), unmanaged.ErrInvalidTarget)
	_, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "none"), f,
		auditOf("acme", "namespace:start-sweep"))
	wantErr(t, "start on a missing target", err, unmanaged.ErrNotFound)
	wantErr(t, "update a missing target", h.Scans.UpdateTarget(t.Context(), targetOf("acme", "none"), f, e),
		unmanaged.ErrNotFound)

	got, err := h.Scans.Targets(t.Context(), "acme")
	must(t, "targets", err)
	if len(got) != 1 || got[0].Name != "aws" {
		t.Errorf("rollback/fence changed rows: %+v", got)
	}
	wantNoSweepOfTarget(t, h, "refused writes", "none")
	wantNoSweepOfTarget(t, h, "refused writes", "aws")

	// A write that fails after the fence check and after it changed rows: the
	// delete removes the target and cancels its sweep, then the append of the
	// audit entry fails. The transaction rolls back both changes.
	if h.FailAudit == nil {
		return
	}

	s, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f,
		auditOf("acme", "namespace:start-sweep"))
	must(t, "start", err)

	h.FailAudit(t)

	if h.Scans.DeleteTarget(t.Context(), "acme", "aws", f, e) == nil {
		t.Fatal("delete with a forced error after the write: nil error, want an error")
	}
	if h.Scans.CreateTarget(t.Context(), targetOf("acme", "gcp"), f, e) == nil {
		t.Fatal("create with a forced error after the write: nil error, want an error")
	}

	got, err = h.Scans.Targets(t.Context(), "acme")
	must(t, "targets after the forced error", err)
	if len(got) != 1 || got[0].Name != "aws" {
		t.Errorf("targets after the forced error: %+v, want aws only", got)
	}
	wantScanStatus(t, h, "forced error", s.ID, unmanaged.ScanQueued)
}

// testSweepStoreRename renames a namespace and reads its rows by the new
// name: the rows key on the namespace ID, not on the name.
func testSweepStoreRename(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	if h.RenameNamespace == nil {
		t.Skip("adapter cannot rename a namespace")
	}
	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:start-sweep")
	must(t, "create", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))
	s, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, e)
	must(t, "start", err)

	h.RenameNamespace(t, "acme", "acme-renamed")
	nf := h.Namespace(t, "acme-renamed")

	got, err := h.Scans.Targets(t.Context(), "acme-renamed")
	must(t, "targets after the rename", err)
	if len(got) != 1 || got[0].Name != "aws" || got[0].Pool != Pool {
		t.Errorf("targets after the rename: %+v, want aws on %s", got, Pool)
	}

	sweep, err := h.Scans.Scan(t.Context(), "acme-renamed", s.ID)
	must(t, "sweep after the rename", err)
	if sweep.Target != "aws" || sweep.Status != unmanaged.ScanQueued {
		t.Errorf("sweep after the rename: target %q, status %q, want aws, %q",
			sweep.Target, sweep.Status, unmanaged.ScanQueued)
	}

	old, err := h.Scans.Targets(t.Context(), "acme")
	must(t, "targets of the old name", err)
	if len(old) != 0 {
		t.Errorf("targets of the old name: %+v, want none", old)
	}

	// The open sweep still holds the target under the new name.
	ne := auditOf("acme-renamed", "namespace:start-sweep")
	_, err = h.Scans.StartScan(t.Context(), scanOf(nf.Namespace, unmanaged.ScanCloud, "aws"), nf, ne)
	wantErr(t, "start after the rename", err, unmanaged.ErrScanBusy)
}

// malformedNames returns names that fail the name checks of a target: a
// name with a space, a path, an empty name, a name above the length bound
// and the SQL text of HostileSQLText.
func malformedNames() []string {
	return append([]string{"Bad Name!", "../aws", "", strings.Repeat("t", 300)}, HostileSQLText()...)
}

// testSweepStoreDeleteNames sends a malformed namespace name and malformed
// target names to DeleteTarget. Each one fails with ErrInvalidTarget before
// the store reads a row, and the target aws stays.
func testSweepStoreDeleteNames(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:manage-sweeps")
	must(t, "create", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))

	for _, name := range malformedNames() {
		wantErr(t, fmt.Sprintf("delete %.20q", name),
			h.Scans.DeleteTarget(t.Context(), "acme", name, f, e), unmanaged.ErrInvalidTarget)
	}

	for _, ns := range []namespace.Name{"Bad Namespace!", "acme'; --"} {
		bad := namespace.Fence{Namespace: ns, FailoverVersion: 1}
		wantErr(t, fmt.Sprintf("delete in %q", ns),
			h.Scans.DeleteTarget(t.Context(), ns, "aws", bad, auditOf(ns.String(), "namespace:manage-sweeps")),
			unmanaged.ErrInvalidTarget)
	}

	got, err := h.Scans.Targets(t.Context(), "acme")
	must(t, "targets", err)
	if len(got) != 1 || got[0].Name != "aws" {
		t.Errorf("targets after the refused deletes: %+v, want aws", got)
	}
}

// testSweepStoreStartNames sends malformed sweeps to StartScan: an unknown
// kind, a malformed target name, a state check with a target, a malformed
// starter and a malformed namespace name. Each one fails before the store
// reads a row and leaves no sweep.
func testSweepStoreStartNames(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:start-sweep")
	must(t, "create", h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, e))

	for _, kind := range []unmanaged.ScanKind{"", "bogus", "Cloud", "state'; --"} {
		_, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, kind, "aws"), f, e)
		wantErr(t, fmt.Sprintf("start of kind %q", kind), err, unmanaged.ErrInvalidScan)
	}

	for _, name := range malformedNames() {
		_, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, name), f, e)
		wantErr(t, fmt.Sprintf("start on target %.20q", name), err, unmanaged.ErrInvalidTarget)
	}

	_, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanState, "aws"), f, e)
	wantErr(t, "state check with a target", err, unmanaged.ErrInvalidScan)

	// A zero-width space, a byte that is not UTF-8, and a subject above the
	// length bound.
	hidden := "user:" + string(rune(0x200b)) + "ada"
	for _, by := range []string{hidden, "user:\xff", strings.Repeat("u", 300)} {
		s := scanOf(f.Namespace, unmanaged.ScanCloud, "aws")
		s.StartedBy = by
		_, err = h.Scans.StartScan(t.Context(), s, f, e)
		wantErr(t, fmt.Sprintf("start by %.20q", by), err, unmanaged.ErrInvalidScan)
	}

	bad := namespace.Fence{Namespace: "Bad Namespace!", FailoverVersion: 1}
	_, err = h.Scans.StartScan(t.Context(), scanOf(bad.Namespace, unmanaged.ScanState, ""), bad,
		auditOf(bad.Namespace.String(), "namespace:start-sweep"))
	wantErr(t, "start in a malformed namespace", err, unmanaged.ErrInvalidScan)

	got, err := h.Scans.Scans(t.Context(), "acme", "", "", unmanaged.MaxPage)
	must(t, "sweeps", err)
	if len(got) != 0 {
		t.Errorf("%d sweeps after the refused starts, want 0", len(got))
	}
}

// testSweepStoreAdvanceNames sends malformed advances to AdvanceScan: a
// malformed sweep ID, an unknown event and a malformed namespace name. Each
// one fails with ErrInvalidScan before the store reads a row, and the sweep
// keeps its status.
func testSweepStoreAdvanceNames(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	f := h.Namespace(t, "acme")
	e := auditOf("acme", "namespace:start-sweep")
	s, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanState, ""), f, e)
	must(t, "start", err)

	advance := func(ns namespace.Name, id string, ev unmanaged.ScanEvent) unmanaged.ScanAdvance {
		return unmanaged.ScanAdvance{
			Namespace: ns, ID: id, Event: ev, Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
		}
	}

	for _, id := range append([]string{"", "scn x", strings.Repeat("s", 300)}, HostileSQLText()...) {
		_, err = h.Scans.AdvanceScan(t.Context(), advance("acme", id, unmanaged.ScanEventCancel), f, e)
		wantErr(t, fmt.Sprintf("advance of sweep %.20q", id), err, unmanaged.ErrInvalidScan)
	}

	for _, ev := range []unmanaged.ScanEvent{"", "bogus", "Cancel"} {
		_, err = h.Scans.AdvanceScan(t.Context(), advance("acme", s.ID, ev), f, e)
		wantErr(t, fmt.Sprintf("advance with event %q", ev), err, unmanaged.ErrInvalidScan)
	}

	bad := namespace.Fence{Namespace: "Bad Namespace!", FailoverVersion: 1}
	_, err = h.Scans.AdvanceScan(t.Context(), advance(bad.Namespace, s.ID, unmanaged.ScanEventCancel), bad,
		auditOf(bad.Namespace.String(), "namespace:start-sweep"))
	wantErr(t, "advance in a malformed namespace", err, unmanaged.ErrInvalidScan)

	wantScanStatus(t, h, "refused advances", s.ID, unmanaged.ScanQueued)
}

// testSweepStoreCrossRead reads a sweep of acme by its ID under the name of
// another namespace. The read returns ErrNotFound.
func testSweepStoreCrossRead(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	f := h.Namespace(t, "acme")
	h.Namespace(t, "other")
	s, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanState, ""), f,
		auditOf("acme", "namespace:start-sweep"))
	must(t, "start", err)

	_, err = h.Scans.Scan(t.Context(), "other", s.ID)
	wantErr(t, "read of the sweep of acme in other", err, unmanaged.ErrNotFound)

	wantScanStatus(t, h, "read of the sweep in acme", s.ID, unmanaged.ScanQueued)
}

// completionOf returns a valid uploaded completion of the sweep id of ns, with
// the claim that h.ClaimScan makes and a report key under the sweep prefix.
// change edits the completion before the call.
func completionOf(
	t *testing.T, h Harness, ns namespace.Name, id string, change func(c *unmanaged.ScanCompletion),
) unmanaged.ScanCompletion {
	t.Helper()

	if h.ClaimScan == nil {
		t.Skip("adapter cannot make a durable claim for a sweep")
	}

	c := unmanaged.ScanCompletion{
		Namespace: ns,
		ID:        id,
		Claim:     h.ClaimScan(t, ns, id),
		Event:     unmanaged.ScanEventUploaded,
		ReportKey: unmanaged.SweepReportPrefix(ns.String(), id) + "attempt-1",
		Update: unmanaged.ScanUpdate{
			Scopes: nil, Counts: nil, Reason: "",
		},
	}

	if change != nil {
		change(&c)
	}

	return c
}

// runningScan starts a cloud sweep of the target name and moves it to running
// through dispatch and claim, as the claimer does. A target has one open sweep,
// so a case that needs several sweeps passes a new name each time.
func runningScan(t *testing.T, h Harness, f namespace.Fence, target string) unmanaged.Scan {
	t.Helper()

	ns := f.Namespace.String()
	e := auditOf(ns, "namespace:start-sweep")

	if err := h.Scans.CreateTarget(t.Context(), targetOf(ns, target), f, e); err != nil &&
		!errors.Is(err, unmanaged.ErrAlreadyExists) {
		t.Fatalf("create target: %v", err)
	}

	s, err := h.Scans.StartScan(t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, target), f, e)
	must(t, "start", err)

	for _, ev := range []unmanaged.ScanEvent{unmanaged.ScanEventDispatch, unmanaged.ScanEventClaim} {
		_, err = h.Scans.AdvanceScan(t.Context(), unmanaged.ScanAdvance{
			Namespace: f.Namespace, ID: s.ID, Event: ev,
			Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
		}, f, e)
		must(t, "advance to running", err)
	}

	return s
}

// testCompleteScanUploaded proves that an uploaded completion ends the claim
// and the sweep in one transaction: the status is matching, the report key is
// stored and the audit entry of the end is appended.
func testCompleteScanUploaded(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}

	f := h.Namespace(t, "acme")
	s := runningScan(t, h, f, "aws")
	e := auditOf("acme", "namespace:complete-sweep")

	c := completionOf(t, h, f.Namespace, s.ID, nil)

	var before int
	if h.Audited != nil {
		before = len(h.Audited(t, f.Namespace))
	}

	got, err := h.Scans.CompleteScan(t.Context(), c, f, e)
	must(t, "complete", err)

	if got.Status != unmanaged.ScanMatching {
		t.Errorf("status after the upload = %q, want %q", got.Status, unmanaged.ScanMatching)
	}

	key, err := h.Scans.ScanReportKey(t.Context(), f.Namespace, s.ID)
	must(t, "report key", err)

	if key != c.ReportKey {
		t.Errorf("report key = %q, want %q", key, c.ReportKey)
	}

	wantClaimEnded(t, h, c.Claim, durable.StateSucceeded)

	// An adapter with no audit reader proves the append with FailAudit in
	// testCompleteScanUploadedRecorded.
	if h.Audited != nil {
		wantAppended(t, h.Audited(t, f.Namespace), before, e)
	}
}

// wantClaimEnded reads the durable claim c after CompleteScan: the operation
// has the state want and the lease of the claim cannot be extended. An adapter
// that cannot read the claim passes the check.
func wantClaimEnded(t *testing.T, h Harness, c durable.Claim, want durable.State) {
	t.Helper()

	if h.OperationState == nil || h.ExtendClaim == nil {
		t.Fatal("the harness has no OperationState and no ExtendClaim: the claim checks would not run")
	}

	if got := h.OperationState(t, c.Operation); got != want {
		t.Errorf("state of the durable operation after the completion = %q, want %q", got, want)
	}

	if err := h.ExtendClaim(t, c); !errors.Is(err, durable.ErrClaimLost) {
		t.Errorf("extend the ended claim = %v, want ErrClaimLost", err)
	}
}

// wantClaimLive reads the durable claim c after a completion that rolled back:
// the operation is running and the lease of the claim can be extended. An
// adapter that cannot read the claim passes the check.
func wantClaimLive(t *testing.T, h Harness, c durable.Claim) {
	t.Helper()

	if h.OperationState == nil || h.ExtendClaim == nil {
		t.Fatal("the harness has no OperationState and no ExtendClaim: the claim checks would not run")
	}

	if got := h.OperationState(t, c.Operation); got != durable.StateRunning {
		t.Errorf("state of the durable operation after a rolled back completion = %q, want %q",
			got, durable.StateRunning)
	}

	if err := h.ExtendClaim(t, c); err != nil {
		t.Errorf("extend the claim after a rolled back completion = %v, want nil", err)
	}
}

// wantAppended checks that entries holds one entry after the first before
// entries, and that it is e.
func wantAppended(t *testing.T, entries []audit.Entry, before int, e audit.Entry) {
	t.Helper()

	if len(entries) != before+1 {
		t.Fatalf("audit entries after the upload = %d, want %d", len(entries), before+1)
	}

	if got := entries[before]; got.Action != e.Action || got.Namespace != e.Namespace {
		t.Errorf("audit entry of the upload = %+v, want %+v", got, e)
	}
}

// testCompleteScanFail proves that a fail completion ends the claim and the
// sweep with no report key.
func testCompleteScanFail(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}

	f := h.Namespace(t, "acme")
	s := runningScan(t, h, f, "aws")
	e := auditOf("acme", "namespace:complete-sweep")

	c := completionOf(t, h, f.Namespace, s.ID, func(c *unmanaged.ScanCompletion) {
		c.Event = unmanaged.ScanEventFail
		c.ReportKey = ""
		c.Update.Reason = "the report did not parse"
	})

	got, err := h.Scans.CompleteScan(t.Context(), c, f, e)
	must(t, "fail", err)

	if got.Status != unmanaged.ScanFailed {
		t.Errorf("status after the fail = %q, want %q", got.Status, unmanaged.ScanFailed)
	}

	key, err := h.Scans.ScanReportKey(t.Context(), f.Namespace, s.ID)
	must(t, "report key", err)

	if key != "" {
		t.Errorf("report key after the fail = %q, want empty", key)
	}

	wantClaimEnded(t, h, c.Claim, durable.StateFailed)
}

// testCompleteScanLostClaim proves that a stale or foreign claim token is
// refused with durable.ErrClaimLost and changes nothing. Each case gets a fresh
// sweep, because a sweep has one claim.
func testCompleteScanLostClaim(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}

	f := h.Namespace(t, "acme")

	cases := []struct {
		name   string
		change func(c *unmanaged.ScanCompletion)
	}{
		{"stale token", func(c *unmanaged.ScanCompletion) { c.Claim.Token++ }},
		{"foreign claim", func(c *unmanaged.ScanCompletion) { c.Claim.Operation = "op-other" }},
		// The stored claim is live: only the expiry that the caller presents is
		// not after the clock of the store.
		{"expired claim", func(c *unmanaged.ScanCompletion) { c.Claim.ExpiresAt = time.Now().Add(-time.Minute) }},
		{"claim with no expiry", func(c *unmanaged.ScanCompletion) { c.Claim.ExpiresAt = time.Time{} }},
	}

	for i, tc := range cases {
		s := runningScan(t, h, f, fmt.Sprintf("lost-%d", i))
		wantErr(t, tc.name, completeWith(t, h, f, s.ID, tc.change), durable.ErrClaimLost)
		wantScanStatus(t, h, tc.name, s.ID, unmanaged.ScanRunning)
	}

	// A fresh sweep proves the key stays empty after a lost claim.
	s := runningScan(t, h, f, "fresh")
	wantErr(t, "stale token", completeWith(t, h, f, s.ID, func(c *unmanaged.ScanCompletion) {
		c.Claim.Token++
	}), durable.ErrClaimLost)

	key, err := h.Scans.ScanReportKey(t.Context(), f.Namespace, s.ID)
	must(t, "report key", err)

	if key != "" {
		t.Errorf("report key after a lost claim = %q, want empty", key)
	}

	// This case goes last: its claim ends in the store, and the next claim
	// of the suite would take that operation over.
	testCompleteScanStoredLeaseEnded(t, h, f)
}

// testCompleteScanStoredLeaseEnded proves that the stored lease holds the
// claim: a claim whose stored lease ended is lost, also when the caller
// presents a copy with a fresh expiry. The sweep stays running.
func testCompleteScanStoredLeaseEnded(t *testing.T, h Harness, f namespace.Fence) {
	t.Helper()

	if h.ClaimScanFor == nil {
		t.Fatal("the harness has no ClaimScanFor: the check of the stored lease would not run")
	}

	const lease = 100 * time.Millisecond

	s := runningScan(t, h, f, "stale-stored-lease")
	claim := h.ClaimScanFor(t, f.Namespace, s.ID, lease)

	select {
	case <-time.After(3 * lease):
	case <-t.Context().Done():
		t.Fatal("the test ended while it waited for the lease to end")
	}

	// The claim of this sweep is the one that ClaimScanFor made, so the
	// completion is built here and not through completionOf, which claims again.
	claim.ExpiresAt = time.Now().Add(time.Hour)

	c := unmanaged.ScanCompletion{
		Namespace: f.Namespace, ID: s.ID, Claim: claim, Event: unmanaged.ScanEventUploaded,
		ReportKey: unmanaged.SweepReportPrefix(f.Namespace.String(), s.ID) + "attempt-1",
		Update:    unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
	}

	_, err := h.Scans.CompleteScan(t.Context(), c, f, auditOf("acme", "namespace:complete-sweep"))
	wantErr(t, "fresh copy of an ended stored lease", err, durable.ErrClaimLost)
	wantScanStatus(t, h, "fresh copy of an ended stored lease", s.ID, unmanaged.ScanRunning)
}

// completeWith runs one completion of the sweep id with change and returns its
// error. The entry is the complete-sweep entry of the namespace acme.
func completeWith(
	t *testing.T, h Harness, f namespace.Fence, id string, change func(c *unmanaged.ScanCompletion),
) error {
	t.Helper()

	c := completionOf(t, h, f.Namespace, id, change)

	_, err := h.Scans.CompleteScan(t.Context(), c, f, auditOf("acme", "namespace:complete-sweep"))

	return err
}

// testCompleteScanWrongState proves that a sweep that is not running takes no
// completion, with ErrTransition, and keeps its status. A cloud sweep that a
// cancel ended is terminal, so the state check fires before the claim check.
func testCompleteScanWrongState(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}

	f := h.Namespace(t, "acme")
	s := runningScan(t, h, f, "aws")

	// Cancel the running sweep: an ended sweep takes no completion.
	_, err := h.Scans.AdvanceScan(t.Context(), unmanaged.ScanAdvance{
		Namespace: f.Namespace, ID: s.ID, Event: unmanaged.ScanEventCancel,
		Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
	}, f, auditOf("acme", "namespace:start-sweep"))
	must(t, "cancel the running sweep", err)

	c := completionOf(t, h, f.Namespace, s.ID, nil)

	_, err = h.Scans.CompleteScan(t.Context(), c, f, auditOf("acme", "namespace:complete-sweep"))
	if !errors.Is(err, unmanaged.ErrTransition) {
		t.Errorf("complete a canceled sweep = %v, want ErrTransition", err)
	}

	wantScanStatus(t, h, "wrong state", s.ID, unmanaged.ScanCanceled)
}

// testCompleteScanInvalid is the hostile table of CheckCompletion at the port:
// a bad namespace, a bad ID, an event that is not uploaded or fail, an empty
// key for uploaded, a key for fail, and a key that is not a valid blob key.
// Each case gets a fresh sweep, because a sweep has one claim.
func testCompleteScanInvalid(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}

	f := h.Namespace(t, "acme")

	cases := []struct {
		name   string
		change func(c *unmanaged.ScanCompletion)
	}{
		{"bad namespace", func(c *unmanaged.ScanCompletion) { c.Namespace = "Bad Namespace!" }},
		{"empty id", func(c *unmanaged.ScanCompletion) { c.ID = "" }},
		{"id with CR and LF", func(c *unmanaged.ScanCompletion) { c.ID = "scn\r\nx" }},
		{"no claim token", func(c *unmanaged.ScanCompletion) { c.Claim.Token = 0 }},
		{"claim with no operation", func(c *unmanaged.ScanCompletion) { c.Claim.Operation = "" }},
		{"event matched", func(c *unmanaged.ScanCompletion) { c.Event = unmanaged.ScanEventMatched }},
		{"event empty", func(c *unmanaged.ScanCompletion) { c.Event = "" }},
		{"empty key uploaded", func(c *unmanaged.ScanCompletion) { c.ReportKey = "" }},
		{"key for fail", func(c *unmanaged.ScanCompletion) {
			c.Event = unmanaged.ScanEventFail
			c.ReportKey = "k"
		}},
		{"key not a blob key", func(c *unmanaged.ScanCompletion) { c.ReportKey = "../escape" }},
		{"key with no attempt segment", func(c *unmanaged.ScanCompletion) {
			p := unmanaged.SweepReportPrefix(c.Namespace.String(), c.ID)
			c.ReportKey = p[:len(p)-1]
		}},
		{"reason above its bound", func(c *unmanaged.ScanCompletion) {
			c.Event = unmanaged.ScanEventFail
			c.ReportKey = ""
			c.Update.Reason = strings.Repeat("r", 256)
		}},
		{"key of another sweep", func(c *unmanaged.ScanCompletion) {
			c.ReportKey = unmanaged.SweepReportPrefix(c.Namespace.String(), "other") + "attempt-1"
		}},
	}

	for i, tc := range cases {
		s := runningScan(t, h, f, fmt.Sprintf("invalid-%d", i))
		wantErr(t, tc.name, completeWith(t, h, f, s.ID, tc.change), unmanaged.ErrInvalidScan)
		wantScanStatus(t, h, tc.name, s.ID, unmanaged.ScanRunning)
	}
}

// testCompleteScanFenced proves that a fence of another namespace is refused
// with namespace.ErrFenced, that an audit entry of another namespace than the
// fence is refused with audit.ErrInvalidEntry, and that each writes nothing.
func testCompleteScanFenced(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}

	f := h.Namespace(t, "acme")
	h.Namespace(t, "other")
	s := runningScan(t, h, f, "aws")

	c := completionOf(t, h, f.Namespace, s.ID, nil)
	foreign := namespace.Fence{Namespace: "other", FailoverVersion: 1}

	_, err := h.Scans.CompleteScan(t.Context(), c, foreign, auditOf("other", "namespace:complete-sweep"))
	wantErr(t, "fence of another namespace", err, namespace.ErrFenced)

	wantScanStatus(t, h, "fenced completion", s.ID, unmanaged.ScanRunning)

	key, keyErr := h.Scans.ScanReportKey(t.Context(), f.Namespace, s.ID)
	must(t, "report key", keyErr)

	if key != "" {
		t.Errorf("report key after a fenced completion = %q, want empty", key)
	}

	// The sweep and the fence name acme, so only the check of the entry
	// namespace can refuse an entry of another namespace.
	_, err = h.Scans.CompleteScan(t.Context(), c, f, auditOf("other", "namespace:complete-sweep"))
	wantErr(t, "entry of another namespace", err, audit.ErrInvalidEntry)

	wantScanStatus(t, h, "entry of another namespace", s.ID, unmanaged.ScanRunning)

	key, keyErr = h.Scans.ScanReportKey(t.Context(), f.Namespace, s.ID)
	must(t, "report key", keyErr)

	if key != "" {
		t.Errorf("report key after an entry of another namespace = %q, want empty", key)
	}
}

// testCompleteScanAtomic proves that a failed step rolls back the key, the
// claim end and the state: the audit append fails after the rows changed.
func testCompleteScanAtomic(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}

	if h.FailAudit == nil {
		t.Skip("adapter cannot force an audit failure")
	}

	f := h.Namespace(t, "acme")
	s := runningScan(t, h, f, "aws")

	h.FailAudit(t)

	// The fail event ends the sweep, so it appends the audit entry that the
	// forced error aborts, after the key, the claim and the state changed.
	c := completionOf(t, h, f.Namespace, s.ID, func(c *unmanaged.ScanCompletion) {
		c.Event = unmanaged.ScanEventFail
		c.ReportKey = ""
	})
	e := auditOf("acme", "namespace:complete-sweep")

	if _, err := h.Scans.CompleteScan(t.Context(), c, f, e); err == nil {
		t.Fatal("complete with a forced error after the write: nil error, want an error")
	}

	wantScanStatus(t, h, "forced error", s.ID, unmanaged.ScanRunning)

	key, err := h.Scans.ScanReportKey(t.Context(), f.Namespace, s.ID)
	must(t, "report key", err)

	if key != "" {
		t.Errorf("report key after a rolled back completion = %q, want empty", key)
	}

	wantClaimLive(t, h, c.Claim)
}

// testCompleteScanUploadedRecorded proves that an uploaded completion appends
// its audit entry although the sweep moves to the match and not to an end
// status: a forced failure of the append rolls back the move, the key and the
// claim.
func testCompleteScanUploadedRecorded(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}

	if h.FailAudit == nil {
		t.Skip("adapter cannot force an audit failure")
	}

	f := h.Namespace(t, "acme")
	s := runningScan(t, h, f, "aws")
	c := completionOf(t, h, f.Namespace, s.ID, nil)

	h.FailAudit(t)

	_, err := h.Scans.CompleteScan(t.Context(), c, f, auditOf("acme", "namespace:complete-sweep"))
	if err == nil {
		t.Fatal("uploaded completion with a forced audit error: nil error, want an error")
	}

	wantScanStatus(t, h, "forced error", s.ID, unmanaged.ScanRunning)

	key, keyErr := h.Scans.ScanReportKey(t.Context(), f.Namespace, s.ID)
	must(t, "report key", keyErr)

	if key != "" {
		t.Errorf("report key after a rolled back upload = %q, want empty", key)
	}
}

// testAdvanceScanAppendsAudit proves that each AdvanceScan move appends its
// audit entry: dispatch, claim and release. The entry names the action and the
// namespace of the sweep.
func testAdvanceScanAppendsAudit(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}
	if h.Audited == nil {
		t.Skip("adapter cannot read audit entries")
	}

	f := h.Namespace(t, "acme")
	must(t, "create target",
		h.Scans.CreateTarget(t.Context(), targetOf("acme", "aws"), f, auditOf("acme", "namespace:manage-targets")))

	s, err := h.Scans.StartScan(
		t.Context(), scanOf(f.Namespace, unmanaged.ScanCloud, "aws"), f, auditOf("acme", "namespace:start-sweep"),
	)
	must(t, "start", err)

	for _, ev := range []unmanaged.ScanEvent{
		unmanaged.ScanEventDispatch,
		unmanaged.ScanEventClaim,
		unmanaged.ScanEventRelease,
	} {
		before := len(h.Audited(t, f.Namespace))
		e := auditOf("acme", "namespace:advance-sweep")
		_, err := h.Scans.AdvanceScan(t.Context(), unmanaged.ScanAdvance{
			Namespace: f.Namespace, ID: s.ID, Event: ev,
			Update: unmanaged.ScanUpdate{Scopes: nil, Counts: nil, Reason: ""},
		}, f, e)
		must(t, "advance "+string(ev), err)
		wantAppended(t, h.Audited(t, f.Namespace), before, e)
	}
}

// testScanReportKeyRead proves that ScanReportKey returns the stored key of a
// sweep, the empty string for a sweep with no report, and the empty string for
// a sweep that is not there.
func testScanReportKeyRead(t *testing.T, h Harness) {
	t.Helper()
	if h.Scans == nil {
		t.Skip("sweep store not wired")
	}

	f := h.Namespace(t, "acme")
	s := runningScan(t, h, f, "aws")

	key, err := h.Scans.ScanReportKey(t.Context(), f.Namespace, s.ID)
	must(t, "report key before the upload", err)

	if key != "" {
		t.Errorf("report key before the upload = %q, want empty", key)
	}

	c := completionOf(t, h, f.Namespace, s.ID, nil)
	_, err = h.Scans.CompleteScan(t.Context(), c, f, auditOf("acme", "namespace:complete-sweep"))
	must(t, "complete", err)

	key, err = h.Scans.ScanReportKey(t.Context(), f.Namespace, s.ID)
	must(t, "report key after the upload", err)

	if key != c.ReportKey {
		t.Errorf("report key after the upload = %q, want %q", key, c.ReportKey)
	}

	missing, err := h.Scans.ScanReportKey(t.Context(), f.Namespace, "scn-missing")
	must(t, "report key of a missing sweep", err)

	if missing != "" {
		t.Errorf("report key of a missing sweep = %q, want empty", missing)
	}
}
