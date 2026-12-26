package sqlite_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
)

// startClose starts Close of s and returns when Close waits for the lock of
// the store, or when it closed the store. A read of the store blocks while
// Close waits.
func startClose(ctx context.Context, s *sqlite.Store) <-chan error {
	closed := make(chan error, 1)

	go func() { closed <- s.Close() }()

	for {
		read := make(chan error, 1)

		go func() { read <- s.Ping(ctx) }()

		select {
		case err := <-read:
			if err != nil {
				return closed
			}
		case <-time.After(100 * time.Millisecond):
			return closed
		}
	}
}

// refusedKey is the key of an update whose blob is refused: it records the
// refusal as the item key blobs do. It calls before first.
func refusedKey(t *testing.T, s *sqlite.Store, nsID namespace.ID, before func()) stack.UpdateKey {
	t.Helper()

	rec, err := scopeaudit.New(s, secret.ItemKeyFamily(), nil)
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}

	return stack.UpdateKey{NewKey: func(
		ctx context.Context, _ secret.ItemKeyTx, _ secret.ItemRef, _ namespace.Fence,
	) (secret.ItemKey, error) {
		before()

		recErr := rec.RecordOutOfScope(ctx, nsID, "put", scopeaudit.OutsideNamespace)

		return secret.ItemKey{}, errors.Join(blob.ErrOutOfScope, recErr)
	}}
}

// TestRefusedItemKeyBlobWritesItsEntry proves that the refusal of the blob of
// a new item key leaves its audit entry, although the write that asked for the
// key holds the write transaction, and also when the request ends during it.
func TestRefusedItemKeyBlobWritesItsEntry(t *testing.T) {
	t.Parallel()

	f := openMarkFixture(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	err := f.store.CreateUpdate(ctx, f.update("upd-1"), refusedKey(t, f.store, f.nsID, cancel), f.fence)
	if !errors.Is(err, blob.ErrOutOfScope) {
		t.Fatalf("create update = %v, want %v", err, blob.ErrOutOfScope)
	}

	got, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Before: 0, Size: 100})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	refusals := 0

	for i := range got.Entries {
		if got.Entries[i].Action == scopeaudit.ActionOutOfScope {
			refusals++
		}
	}

	if refusals != 1 {
		t.Errorf("%d entries of a refusal, want 1", refusals)
	}
}

// TestRefusedItemKeyBlobWhileCloseWaits proves that the refusal does not wait
// for the lock that its own write holds: with Close waiting for the lock, both
// would wait with no end.
func TestRefusedItemKeyBlobWhileCloseWaits(t *testing.T) {
	t.Parallel()

	f := openMarkFixture(t)

	var closed <-chan error

	key := refusedKey(t, f.store, f.nsID, func() { closed = startClose(t.Context(), f.store) })
	done := make(chan error, 1)

	go func() { done <- f.store.CreateUpdate(t.Context(), f.update("upd-1"), key, f.fence) }()

	select {
	case err := <-done:
		if !errors.Is(err, blob.ErrOutOfScope) {
			t.Errorf("create update = %v, want %v", err, blob.ErrOutOfScope)
		}
	case <-time.After(time.Minute):
		t.Fatal("the update and Close wait for each other")
	}

	if err := <-closed; err != nil {
		t.Errorf("close: %v", err)
	}
}
