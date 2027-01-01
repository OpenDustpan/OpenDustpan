package dustpan_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/registry/sweep"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/registry"
)

// putUnusedContent stores a content blob of the namespace acme that no release
// names, and returns its key.
func putUnusedContent(t *testing.T, w blobWaitWorld) blob.Key {
	t.Helper()

	ns, err := w.store.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	key, err := registry.BlobKey(ns.ID, strings.Repeat("a", registry.SHA256Length))
	if err != nil {
		t.Fatalf("content key: %v", err)
	}

	if err := w.blobs.Put(t.Context(), key, strings.NewReader("unused")); err != nil {
		t.Fatalf("put blob: %v", err)
	}

	return key
}

func (w blobWaitWorld) hasBlob(t *testing.T, key blob.Key) bool {
	t.Helper()

	r, err := w.blobs.Get(t.Context(), key)
	if errors.Is(err, blob.ErrNotFound) {
		return false
	}

	if err != nil {
		t.Fatalf("get blob: %v", err)
	}

	if err := r.Close(); err != nil {
		t.Fatalf("close blob: %v", err)
	}

	return true
}

// sweepClaim starts one operation of the registry sweep and claims it.
func sweepClaim(t *testing.T, w blobWaitWorld) durable.Claim {
	t.Helper()

	ops := w.store.DurableOperations()

	_, _, err := ops.Start(t.Context(), durable.StartRequest{Key: t.Name(), Kind: sweep.Kind, Input: nil, Version: 1})
	if err != nil {
		t.Fatalf("start the operation: %v", err)
	}

	op, err := ops.Claim(t.Context(), durable.ClaimRequest{
		MaxVersions: nil, Owner: "one", Kinds: []durable.Kind{sweep.Kind}, Lease: time.Minute, TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("claim the operation: %v", err)
	}

	return op.Claim
}

// driveRegistrySweep runs the registry sweep over one old blob that no release
// names.
func driveRegistrySweep(t *testing.T, w blobWaitWorld) {
	t.Helper()

	key := putUnusedContent(t, w)

	if _, err := w.srv.RunRegistrySweep(t.Context(), sweepClaim(t, w)); err != nil {
		t.Fatalf("registry sweep: %v", err)
	}

	if !w.hasBlob(t, key) {
		t.Fatal("the registry sweep deleted a blob while a backup runs")
	}

	if !strings.Contains(scrapeMetrics(t, w.fixture), "dustpan_registry_sweep_last_run_time_seconds 0\n") {
		t.Error("a held registry sweep advanced the time of the last completed run")
	}
}

// TestRegistrySweepOfServer runs the scheduled sweep of a server over SQLite,
// with the grants that the install wrote. Without a live claim it deletes
// nothing. With one it deletes the blob, writes the entry in the log of the
// namespace and counts the run.
func TestRegistrySweepOfServer(t *testing.T) {
	t.Parallel()

	w := newBlobWaitWorld(t)
	w.createNamespace(t, "acme", installationName)
	key := putUnusedContent(t, w)

	var noClaim durable.Claim
	if _, err := w.srv.RunRegistrySweep(t.Context(), noClaim); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("sweep with no claim = %v, want ErrClaimLost", err)
	}

	if !w.hasBlob(t, key) {
		t.Fatal("a sweep with no claim deleted a blob")
	}

	out, err := w.srv.RunRegistrySweep(t.Context(), sweepClaim(t, w))
	if err != nil {
		t.Fatalf("registry sweep: %v", err)
	}

	var res sweep.Result
	if err := json.Unmarshal(out, &res); err != nil || res.Content != 1 || res.Skipped != "" {
		t.Fatalf("step output = %s, %v, want one deleted content blob", out, err)
	}

	if w.hasBlob(t, key) {
		t.Fatal("the registry sweep kept a blob that no release names")
	}

	requireSweepEntry(t, w, key)

	got := scrapeMetrics(t, w.fixture)
	for _, want := range []string{
		`dustpan_registry_sweep_deleted_total{kind="content"} 1`,
		`dustpan_registry_sweep_deleted_total{kind="staged"} 0`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("metrics do not hold %q", want)
		}
	}

	if strings.Contains(got, "dustpan_registry_sweep_last_run_time_seconds 0\n") ||
		!strings.Contains(got, "dustpan_registry_sweep_last_run_time_seconds ") {
		t.Error("the metrics hold no time of the last run")
	}
}

func requireSweepEntry(t *testing.T, w blobWaitWorld, key blob.Key) {
	t.Helper()

	list, err := w.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	entries := slices.DeleteFunc(list.Entries, func(e audit.Entry) bool { return e.Action != sweep.DeleteAuditAction })
	if len(entries) != 1 || entries[0].Object != key.String() || entries[0].Subject != "housekeeping:registry-sweep" ||
		entries[0].Outcome != audit.OutcomeSuccess {
		t.Fatalf("delete entries = %+v, want one entry of %s", entries, key)
	}
}
