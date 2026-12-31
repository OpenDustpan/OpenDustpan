package dustpan_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sourcesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ageBlob makes the file of the blob key look older than the retention.
func (w *fetchWorld) ageBlob(t *testing.T, key blob.Key) {
	t.Helper()

	root, err := os.OpenRoot(w.blobDir)
	if err != nil {
		t.Fatal(err)
	}

	old := time.Unix(1, 0)
	err = root.Chtimes(filepath.FromSlash(key.String()), old, old)

	if closeErr := root.Close(); err != nil || closeErr != nil {
		t.Fatalf("make the blob %s old: %v, %v", key, err, closeErr)
	}
}

// sweep runs the sweep with the worker of the server and returns its result.
func (w *fetchWorld) sweep(t *testing.T) sourcesvc.SweepResult {
	t.Helper()

	op, _, err := w.st.DurableOperations().Start(t.Context(), durable.StartRequest{
		Key: "test-source-sweep", Kind: sourcesvc.KindSweep, Version: sourcesvc.SweepVersion, Input: nil,
	})
	if err != nil {
		t.Fatalf("start the sweep: %v", err)
	}

	op = w.until(t, op.ID, func(op *durable.Operation) bool {
		return op.State == durable.StateSucceeded || op.State == durable.StateFailed
	})

	if op.State != durable.StateSucceeded || len(op.Steps) != 1 {
		t.Fatalf("the sweep = %+v, want success", op)
	}

	var res sourcesvc.SweepResult
	if err = json.Unmarshal(op.Steps[0].Result, &res); err != nil {
		t.Fatalf("the result %s: %v", op.Steps[0].Result, err)
	}

	return res
}

// skipFirstSourceSweep moves the next scheduled sweep an hour ahead. The
// first tick is due immediately and could delete the orphan before the
// sweep that the test starts. Cancel it before the worker can claim it.
func (w *fetchWorld) skipFirstSourceSweep(t *testing.T) {
	t.Helper()

	store := w.st.DurableOperations()
	spec := durable.ScheduleSpec{
		Name: sourcesvc.SweepName, Kind: sourcesvc.KindSweep, Version: sourcesvc.SweepVersion,
		Interval: sourcesvc.SweepInterval, Input: nil,
	}
	if _, err := store.EnsureSchedule(t.Context(), spec, "test"); err != nil {
		t.Fatalf("ensure the source sweep schedule: %v", err)
	}

	tick, err := store.ClaimTick(t.Context(), spec)
	if err != nil {
		t.Fatalf("claim the first source sweep: %v", err)
	}

	if err := store.Cancel(t.Context(), tick.Operation.ID); err != nil {
		t.Fatalf("cancel the first source sweep: %v", err)
	}
}

// TestSourceSweepOperation runs the sweep with the worker of a server, with the stored
// grant of the install. It deletes old blobs that no snapshot names, keeps the code of a
// job that is not at its end, and writes both audit entries.
func TestSourceSweepOperation(t *testing.T) {
	t.Parallel()

	const orphan = "src-aaaaaaaaaaaaaaaaaaaa"

	w := newFetchWorld(t)
	w.skipFirstSourceSweep(t)
	w.runWorker(t)

	kept := w.fetch(t, w.push(t, map[string]string{"network/main.tf": "locals {}\n"}))
	dir := "namespaces/" + kept.NamespaceID.String() + "/source/"
	pack := blob.Key(dir + kept.ID + "/" + kept.Pack.Blob)
	lost := blob.Key(dir + orphan + "/pack-1")

	if err := w.blobs.Put(t.Context(), lost, strings.NewReader("sealed")); err != nil {
		t.Fatal(err)
	}

	w.ageBlob(t, lost)
	w.ageBlob(t, pack)

	if res := w.sweep(t); res.Orphans != 1 || res.Blobs != 1 || res.Skipped != "" {
		t.Errorf("the result = %+v, want one deleted blob", res)
	}

	if _, err := w.blobs.Get(t.Context(), lost); err == nil {
		t.Error("the blob that no snapshot names still exists")
	}

	if r, getErr := w.blobs.Get(t.Context(), pack); getErr != nil {
		t.Errorf("the pack of a job that is not at its end: %v", getErr)
	} else if getErr = r.Close(); getErr != nil {
		t.Error(getErr)
	}

	for scope, object := range map[namespace.Name]string{"acme": orphan, audit.ServerScope: sourcesvc.SweepName} {
		w.wantSweepEntry(t, scope, object)
	}
}

// wantSweepEntry checks that scope has an entry of the sweep for object.
func (w *fetchWorld) wantSweepEntry(t *testing.T, scope namespace.Name, object string) {
	t.Helper()

	list, err := w.st.List(t.Context(), scope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list the entries of %s: %v", scope, err)
	}

	for i := range list.Entries {
		e := &list.Entries[i]
		if e.Action == sourcesvc.SweepAction && e.Object == object && e.Subject == "housekeeping:source-sweep" &&
			e.Outcome == audit.OutcomeSuccess {
			return
		}
	}

	t.Errorf("%s has no entry of the sweep for %s", scope, object)
}
