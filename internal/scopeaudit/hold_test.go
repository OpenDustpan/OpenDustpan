package scopeaudit_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/scopeaudit"
)

// TestHoldKeepsTheEntriesUntilWrite proves that a refusal in the context of
// Hold reaches the store only at Write, one time, and that a refusal in
// another context reaches it at once.
func TestHoldKeepsTheEntriesUntilWrite(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	store := &fakeServerStore{err: nil, entries: nil}

	rec, err := scopeaudit.New(store, itemFamily(), func() time.Time { return at })
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	ctx, held := scopeaudit.Hold(t.Context())
	if !scopeaudit.Holding(ctx) || scopeaudit.Holding(t.Context()) {
		t.Error("Holding does not name the context of Hold only")
	}

	if err = rec.RecordOutOfScope(ctx, nsA, "put", scopeaudit.OutsideNamespace); err != nil {
		t.Fatalf("record: %v", err)
	}

	if n := len(store.entries); n != 0 {
		t.Fatalf("%d entries before Write, want 0", n)
	}

	for range 2 {
		if err = held.Write(t.Context()); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	if n := len(store.entries); n != 1 {
		t.Fatalf("%d entries after two calls of Write, want 1", n)
	}

	checkSecurityEntry(t, &store.entries[0], at)

	if err = rec.RecordOutOfScope(t.Context(), nsA, "put", scopeaudit.OutsideNamespace); err != nil {
		t.Fatalf("record: %v", err)
	}

	if n := len(store.entries); n != 2 {
		t.Errorf("%d entries after a refusal with no Hold, want 2", n)
	}
}

// TestWriteReportsAFailedAppend proves that a lost entry is not silent.
func TestWriteReportsAFailedAppend(t *testing.T) {
	t.Parallel()

	rec, err := scopeaudit.New(&fakeServerStore{err: errAppendFailed, entries: nil}, itemFamily(), nil)
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	ctx, held := scopeaudit.Hold(t.Context())
	if err = rec.RecordOutOfScope(ctx, nsA, "put", scopeaudit.OutsideNamespace); err != nil {
		t.Fatalf("record: %v", err)
	}

	if err = held.Write(t.Context()); !errors.Is(err, errAppendFailed) {
		t.Errorf("Write = %v, want %v", err, errAppendFailed)
	}
}
