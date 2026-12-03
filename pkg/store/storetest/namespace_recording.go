package storetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func recordingNamespace() namespace.Namespace {
	return namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           now(),
		Name:                "acme",
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
}

func lockConditional(ns namespace.Name, differs func(audit.Entry, bool) bool) audit.Conditional {
	return audit.Conditional{
		Entry: audit.Entry{
			At:            now().Add(time.Millisecond),
			Namespace:     ns,
			Subject:       "admin",
			IDPSubject:    "",
			TokenID:       "",
			Action:        "ip-allowlist.lock-applied",
			Object:        "namespace:" + ns.String(),
			Version:       "",
			ValuePath:     "",
			ValueCount:    nil,
			Changes:       nil,
			SourceIP:      "",
			UserAgent:     "",
			Channel:       audit.ChannelAPI,
			Kind:          audit.KindChange,
			Outcome:       audit.OutcomeSuccess,
			RequestID:     "",
			ObjectID:      "",
			PrevHash:      "",
			Hash:          "",
			Sequence:      0,
			FenceVersion:  0,
			PrincipalKind: "",
			JobID:         "",
			Reason:        "",
			Origin:        nil,
		},
		Differs: differs,
	}
}

func countLockEntries(entries []audit.Entry) int {
	var count int
	for i := range entries {
		if entries[i].Action == "ip-allowlist.lock-applied" {
			count++
		}
	}
	return count
}

func differAlways(_ audit.Entry, _ bool) bool { return true }

func testCreateNamespaceRecordingCommits(t *testing.T, s Store) {
	t.Helper()

	recorder, ok := s.(audit.NamespaceRecorder)
	if !ok {
		t.Skip("store does not implement audit.NamespaceRecorder")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	ns := recordingNamespace()
	rec := lockConditional(ns.Name, differAlways)

	if err := recorder.CreateNamespaceRecording(context.Background(), ns, rec); err != nil {
		t.Fatalf("CreateNamespaceRecording: %v", err)
	}
	if _, err := s.GetNamespace(context.Background(), ns.Name); err != nil {
		t.Fatalf("GetNamespace: %v", err)
	}
	listing, err := aud.List(context.Background(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if countLockEntries(listing.Entries) != 1 {
		t.Fatalf("conditional entries = %d, want 1", countLockEntries(listing.Entries))
	}
}

func testCreateNamespaceRecordingRollbackOnAppendFailure(t *testing.T, s Store) {
	t.Helper()

	recorder, ok := s.(audit.NamespaceRecorder)
	if !ok {
		t.Skip("store does not implement audit.NamespaceRecorder")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	ns := recordingNamespace()
	rec := lockConditional(ns.Name, nil) // Defense in depth: nil differs is refused; creation must roll back.

	err := recorder.CreateNamespaceRecording(context.Background(), ns, rec)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("err = %v, want audit.ErrInvalidEntry", err)
	}
	if _, getErr := s.GetNamespace(context.Background(), ns.Name); !errors.Is(getErr, namespace.ErrNotFound) {
		t.Fatalf("GetNamespace err = %v, want namespace.ErrNotFound", getErr)
	}
	listing, listErr := aud.List(context.Background(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if listErr != nil {
		t.Fatalf("List: %v", listErr)
	}
	if len(listing.Entries) != 0 {
		t.Fatalf("entries = %d, want 0", len(listing.Entries))
	}
}

func testCreateNamespaceRecordingDiffersFalse(t *testing.T, s Store) {
	t.Helper()

	recorder, ok := s.(audit.NamespaceRecorder)
	if !ok {
		t.Skip("store does not implement audit.NamespaceRecorder")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	ns := recordingNamespace()
	rec := lockConditional(ns.Name, func(_ audit.Entry, _ bool) bool { return false })

	if err := recorder.CreateNamespaceRecording(context.Background(), ns, rec); err != nil {
		t.Fatalf("CreateNamespaceRecording: %v", err)
	}
	if _, err := s.GetNamespace(context.Background(), ns.Name); err != nil {
		t.Fatalf("GetNamespace: %v", err)
	}
	listing, err := aud.List(context.Background(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if countLockEntries(listing.Entries) != 0 {
		t.Fatalf("conditional entries = %d, want 0", countLockEntries(listing.Entries))
	}
}

func testCreateNamespaceRecordingNameTaken(t *testing.T, s Store) {
	t.Helper()

	recorder, ok := s.(audit.NamespaceRecorder)
	if !ok {
		t.Skip("store does not implement audit.NamespaceRecorder")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	ns := recordingNamespace()
	if err := s.CreateNamespace(context.Background(), ns); err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	ns2 := recordingNamespace()
	ns2.ID = namespace.NewID()
	rec := lockConditional(ns2.Name, differAlways)

	err := recorder.CreateNamespaceRecording(context.Background(), ns2, rec)
	if !errors.Is(err, namespace.ErrAlreadyExists) {
		t.Fatalf("err = %v, want namespace.ErrAlreadyExists", err)
	}
	listing, listErr := aud.List(context.Background(), ns2.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if listErr != nil {
		t.Fatalf("List: %v", listErr)
	}
	if countLockEntries(listing.Entries) != 0 {
		t.Fatalf("conditional entries = %d, want 0", countLockEntries(listing.Entries))
	}
}

func testCreateNamespaceRecordingConcurrentSameName(t *testing.T, s Store) {
	t.Helper()

	recorder, ok := s.(audit.NamespaceRecorder)
	if !ok {
		t.Skip("store does not implement audit.NamespaceRecorder")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	type result struct{ err error }
	results := make(chan result, 2)
	var ready, start sync.WaitGroup
	ready.Add(2)
	start.Add(1)
	for range 2 {
		go func() {
			ready.Done()
			start.Wait()
			ns := recordingNamespace()
			rec := lockConditional(ns.Name, differAlways)
			results <- result{err: recorder.CreateNamespaceRecording(context.Background(), ns, rec)}
		}()
	}
	ready.Wait()
	start.Done()

	var okCount, existsCount int
	for range 2 {
		r := <-results
		if r.err == nil {
			okCount++
			continue
		}
		if errors.Is(r.err, namespace.ErrAlreadyExists) {
			existsCount++
			continue
		}
		t.Fatalf("unexpected err: %v", r.err)
	}
	if okCount != 1 || existsCount != 1 {
		t.Fatalf("ok=%d exists=%d, want 1,1", okCount, existsCount)
	}

	listing, err := aud.List(
		context.Background(),
		namespace.Name("acme"),
		audit.Page{Size: audit.DefaultPageSize, Before: 0},
	)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if countLockEntries(listing.Entries) != 1 {
		t.Fatalf("conditional entries = %d, want 1", countLockEntries(listing.Entries))
	}
}

// testCreateNamespaceRecordingEntryOfAnotherNamespace is the hostile case of
// the namespace check: the conditional entry names the existing namespace
// beta, not the namespace that the call creates. The call is refused with
// audit.ErrInvalidEntry, and no namespace or entry is stored.
func testCreateNamespaceRecordingEntryOfAnotherNamespace(t *testing.T, s Store) {
	t.Helper()

	recorder, ok := s.(audit.NamespaceRecorder)
	if !ok {
		t.Skip("store does not implement audit.NamespaceRecorder")
	}
	aud, ok := s.(audit.Store)
	if !ok {
		t.Skip("store does not implement audit.Store")
	}

	beta := recordingNamespace()
	beta.ID = namespace.NewID()
	beta.Name = "beta"

	if err := s.CreateNamespace(context.Background(), beta); err != nil {
		t.Fatalf("CreateNamespace beta: %v", err)
	}

	ns := recordingNamespace()
	rec := lockConditional(beta.Name, func(_ audit.Entry, _ bool) bool { return true })

	err := recorder.CreateNamespaceRecording(context.Background(), ns, rec)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("err = %v, want audit.ErrInvalidEntry", err)
	}
	if _, getErr := s.GetNamespace(context.Background(), ns.Name); !errors.Is(getErr, namespace.ErrNotFound) {
		t.Fatalf("GetNamespace err = %v, want namespace.ErrNotFound", getErr)
	}
	for _, name := range []namespace.Name{ns.Name, beta.Name} {
		listing, listErr := aud.List(context.Background(), name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
		if listErr != nil {
			t.Fatalf("List %s: %v", name, listErr)
		}
		if countLockEntries(listing.Entries) != 0 {
			t.Fatalf("conditional entry stored in %s: %+v", name, listing.Entries)
		}
	}
}
