package audittest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func testConditionalAppendNoEntry(t *testing.T, ts TestStore) {
	t.Helper()

	ca, ok := ts.Store.(audit.ConditionalAppender)
	if !ok {
		t.Fatal("store does not implement audit.ConditionalAppender")
	}

	ns := newNamespace(t, ts.Store)
	e := newEntry(ns.Name, "admin", "req-1", now())
	e.Action = "ip-allowlist.lock-applied"

	stored, appended, err := ca.AppendIfNewestDiffers(context.Background(), ns.Fence(), e, differAlways)
	if err != nil {
		t.Fatalf("AppendIfNewestDiffers: %v", err)
	}
	if !appended {
		t.Fatal("appended = false, want true")
	}
	if stored.Sequence != 1 {
		t.Fatalf("sequence = %d, want 1", stored.Sequence)
	}

	listing, err := ts.Store.List(context.Background(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listing.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(listing.Entries))
	}
}

func testConditionalAppendSameEntry(t *testing.T, ts TestStore) {
	t.Helper()

	ca, ok := ts.Store.(audit.ConditionalAppender)
	if !ok {
		t.Fatal("store does not implement audit.ConditionalAppender")
	}

	ns := newNamespace(t, ts.Store)
	e := newEntry(ns.Name, "admin", "req-1", now())
	e.Action = "ip-allowlist.lock-applied"
	appendEntry(t, ts.Store, ns.Fence(), e)

	e2 := e
	e2.RequestID = "req-2"
	e2.At = now().Add(time.Millisecond)
	stored, appended, err := ca.AppendIfNewestDiffers(context.Background(), ns.Fence(), e2, differNever)
	if err != nil {
		t.Fatalf("AppendIfNewestDiffers: %v", err)
	}
	if appended {
		t.Fatal("appended = true, want false")
	}
	if stored.Sequence != 0 {
		t.Fatalf("stored = %+v, want zero entry", stored)
	}

	listing, err := ts.Store.List(context.Background(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listing.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(listing.Entries))
	}
}

func testConditionalAppendConcurrent(t *testing.T, ts TestStore) {
	t.Helper()

	ca, ok := ts.Store.(audit.ConditionalAppender)
	if !ok {
		t.Fatal("store does not implement audit.ConditionalAppender")
	}

	ns := newNamespace(t, ts.Store)
	e := newEntry(ns.Name, "admin", "req-concurrent", now())
	e.Action = "ip-allowlist.lock-applied"

	type result struct {
		err      error
		appended bool
	}
	results := make(chan result, 2)

	var ready sync.WaitGroup
	var start sync.WaitGroup
	ready.Add(2)
	start.Add(1)

	for range 2 {
		go func() {
			ready.Done()
			start.Wait()
			_, appended, err := ca.AppendIfNewestDiffers(context.Background(), ns.Fence(), e, differIfNotFound)
			results <- result{err: err, appended: appended}
		}()
	}
	ready.Wait()
	start.Done()

	var appendedCount int
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Fatalf("AppendIfNewestDiffers: %v", r.err)
		}
		if r.appended {
			appendedCount++
		}
	}
	if appendedCount != 1 {
		t.Fatalf("appended = %d, want 1", appendedCount)
	}

	listing, err := ts.Store.List(context.Background(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listing.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(listing.Entries))
	}
}

func testConditionalAppendOtherActionNewer(t *testing.T, ts TestStore) {
	t.Helper()

	ca, ok := ts.Store.(audit.ConditionalAppender)
	if !ok {
		t.Fatal("store does not implement audit.ConditionalAppender")
	}

	ns := newNamespace(t, ts.Store)
	other := newEntry(ns.Name, "admin", "req-other", now())
	other.Action = "unit:decrypt"
	appendEntry(t, ts.Store, ns.Fence(), other)

	e := newEntry(ns.Name, "admin", "req-1", now().Add(time.Millisecond))
	e.Action = "ip-allowlist.lock-applied"

	stored, appended, err := ca.AppendIfNewestDiffers(
		context.Background(),
		ns.Fence(),
		e,
		func(newest audit.Entry, found bool) bool {
			if found {
				t.Fatalf("differs received found=true with action %q, want action-filtered miss", newest.Action)
			}
			return true
		},
	)
	if err != nil {
		t.Fatalf("AppendIfNewestDiffers: %v", err)
	}
	if !appended || stored.Sequence != 2 {
		t.Fatalf("appended=%v seq=%d, want true,2", appended, stored.Sequence)
	}
}

func testConditionalAppendStaleFence(t *testing.T, ts TestStore) {
	t.Helper()

	ca, ok := ts.Store.(audit.ConditionalAppender)
	if !ok {
		t.Fatal("store does not implement audit.ConditionalAppender")
	}

	ns := newNamespace(t, ts.Store)
	e := newEntry(ns.Name, "admin", "req-1", now())
	e.Action = "ip-allowlist.lock-applied"
	stale := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion - 1}

	_, appended, err := ca.AppendIfNewestDiffers(context.Background(), stale, e, differAlways)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("err = %v, want namespace.ErrFenced", err)
	}
	if appended {
		t.Fatal("appended = true, want false")
	}

	listing, err := ts.Store.List(context.Background(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listing.Entries) != 0 {
		t.Fatalf("entries = %d, want 0", len(listing.Entries))
	}
}

func differAlways(_ audit.Entry, _ bool) bool { return true }

func differNever(_ audit.Entry, _ bool) bool { return false }

func differIfNotFound(_ audit.Entry, found bool) bool { return !found }

// testConditionalAppendNilDiffers is the hostile case of the service layer: a
// nil differs is refused with audit.ErrInvalidEntry and nothing is appended.
func testConditionalAppendNilDiffers(t *testing.T, ts TestStore) {
	t.Helper()

	ca, ok := ts.Store.(audit.ConditionalAppender)
	if !ok {
		t.Fatal("store does not implement audit.ConditionalAppender")
	}

	ns := newNamespace(t, ts.Store)
	e := newEntry(ns.Name, "admin", "req-1", now())
	e.Action = "ip-allowlist.lock-applied"

	_, appended, err := ca.AppendIfNewestDiffers(context.Background(), ns.Fence(), e, nil)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("AppendIfNewestDiffers with a nil differs = %v, want audit.ErrInvalidEntry", err)
	}

	if appended {
		t.Fatal("appended = true, want false")
	}

	listing, err := ts.Store.List(context.Background(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	if len(listing.Entries) != 0 {
		t.Fatalf("entries = %d, want 0", len(listing.Entries))
	}
}

// testConditionalAppendEntryOfAnotherNamespace is the hostile case of the
// namespace check: the fence names namespace A and the entry names the
// existing namespace B. The append is refused with audit.ErrInvalidEntry and
// neither scope holds an entry.
func testConditionalAppendEntryOfAnotherNamespace(t *testing.T, ts TestStore) {
	t.Helper()

	ca, ok := ts.Store.(audit.ConditionalAppender)
	if !ok {
		t.Fatal("store does not implement audit.ConditionalAppender")
	}

	nsA := newNamespace(t, ts.Store)

	nsB := nsA
	nsB.ID = namespace.NewID()
	nsB.Name = "beta"

	if err := ts.Store.CreateNamespace(context.Background(), nsB); err != nil {
		t.Fatalf("create namespace %q: %v", nsB.Name, err)
	}

	e := newEntry(nsB.Name, "admin", "req-1", now())
	e.Action = "ip-allowlist.lock-applied"

	_, appended, err := ca.AppendIfNewestDiffers(context.Background(), nsA.Fence(), e, differAlways)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("AppendIfNewestDiffers with an entry of another namespace = %v, want audit.ErrInvalidEntry", err)
	}

	if appended {
		t.Fatal("appended = true, want false")
	}

	for _, ns := range []namespace.Namespace{nsA, nsB} {
		listing, listErr := ts.Store.List(
			context.Background(),
			ns.Name,
			audit.Page{Size: audit.DefaultPageSize, Before: 0},
		)
		if listErr != nil {
			t.Fatalf("List %s: %v", ns.Name, listErr)
		}

		if len(listing.Entries) != 0 {
			t.Fatalf("entries of %s = %d, want 0", ns.Name, len(listing.Entries))
		}
	}
}
