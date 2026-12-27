package secrettest

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// PreparedKey returns a prepared item key of ref for the suites of a store. Its
// attempt starts now. No blob exists: a case that seals content uses a sealer.
func PreparedKey(tb testing.TB, ref secret.ItemRef) secret.PreparedItemKey {
	tb.Helper()

	return PreparedKeyFor(tb, ref, secret.ItemKeyAttemptDeadline)
}

// PreparedKeyFor returns the key of PreparedKey with the time left from now to
// its attempt deadline. A left of zero or less gives a key whose deadline
// passed.
func PreparedKeyFor(tb testing.TB, ref secret.ItemRef, left time.Duration) secret.PreparedItemKey {
	tb.Helper()

	return preparedKeyOf(tb, ref, "builtin-1", left)
}

// PreparedKeyWrapped returns the key of PreparedKey with the wrapper ID wrapperID, for a
// case that reads the wrapper IDs of a store.
func PreparedKeyWrapped(tb testing.TB, ref secret.ItemRef, wrapperID string) secret.PreparedItemKey {
	tb.Helper()

	return preparedKeyOf(tb, ref, wrapperID, secret.ItemKeyAttemptDeadline)
}

// PreparedKeyStarted returns the key of PreparedKeyFor with an attempt that started
// at started on the clock of the database. It is for a case where that clock and the
// clock of the process differ, and for a start that a store must refuse.
func PreparedKeyStarted(
	tb testing.TB, ref secret.ItemRef, started time.Time, left time.Duration,
) secret.PreparedItemKey {
	tb.Helper()

	now := time.Now().UTC().Truncate(time.Millisecond)

	p, err := secret.NewPreparedItemKey(newItemKeyAt(ref, "builtin-1", now), started, now.Add(left))
	if err != nil {
		tb.Fatalf("prepare item key of %s: %v", ref, err)
	}

	return p
}

// fixtureAge is the age of the attempt of a fixture key. The store refuses a start
// after its clock, so the age lets the clock of a test database be a little behind.
const fixtureAge = time.Minute

// preparedKeyOf is PreparedKeyFor with the wrapper ID wrapperID.
func preparedKeyOf(
	tb testing.TB, ref secret.ItemRef, wrapperID string, left time.Duration,
) secret.PreparedItemKey {
	tb.Helper()

	now := time.Now().UTC().Truncate(time.Millisecond)

	p, err := secret.NewPreparedItemKey(newItemKeyAt(ref, wrapperID, now), now.Add(-fixtureAge), now.Add(left))
	if err != nil {
		tb.Fatalf("prepare item key of %s: %v", ref, err)
	}

	return p
}

// StoreNewKey prepares the item key of ref with sealer, seeds its record in store,
// and returns the stored record.
func StoreNewKey(
	tb testing.TB, store ItemKeyStore, sealer secret.ItemSealer, ref secret.ItemRef, ns namespace.Namespace,
) secret.ItemKey {
	tb.Helper()

	p, err := sealer.PrepareItemKey(tb.Context(), ref, ns)
	if err != nil {
		tb.Fatalf("prepare item key of %s: %v", ref, err)
	}

	stored, err := store.SeedItemKey(tb.Context(), p, ns.Fence())
	if err != nil {
		tb.Fatalf("store item key of %s: %v", ref, err)
	}

	return stored
}

// blockingBlobs is a blob store whose writes wait, as a slow blob store does.
type blockingBlobs struct {
	blob.Store

	entered chan struct{}
	release chan struct{}
}

// Put waits for release or the end of ctx, and then writes the blob.
func (b *blockingBlobs) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	select {
	case b.entered <- struct{}{}:
	default:
	}

	select {
	case <-b.release:
	case <-ctx.Done():
		return fmt.Errorf("blocked write: %w", ctx.Err())
	}

	return b.Store.Put(ctx, key, r)
}

// otherWriteTimeout bounds the other write of DuringSlowBlobWrite, so a store
// that holds the namespace fails the case and does not hang it.
const otherWriteTimeout = 20 * time.Second

// DuringSlowBlobWrite shows that no transaction waits for the blob store. It
// runs call with a view of blobs whose writes wait, and waits until call is in a
// blob write. Then it runs other, which must succeed while the blob write
// waits, and lets the blob write end. call must then succeed.
func DuringSlowBlobWrite(
	tb testing.TB, blobs blob.Store, call func(ctx context.Context, slow blob.Store) error,
	other func(ctx context.Context) error,
) {
	tb.Helper()

	b := &blockingBlobs{Store: blobs, entered: make(chan struct{}, 1), release: make(chan struct{})}
	done := make(chan error, 1)

	go func() { done <- call(tb.Context(), b) }()

	select {
	case <-b.entered:
	case err := <-done:
		tb.Fatalf("the call ended before a blob write: %v", err)
	}

	ctx, cancel := context.WithTimeout(tb.Context(), otherWriteTimeout)
	defer cancel()

	if err := other(ctx); err != nil {
		tb.Errorf("another write of the namespace during a slow blob write: %v", err)
	}

	select {
	case err := <-done:
		tb.Fatalf("the call ended during its blob write: %v", err)
	default:
	}

	close(b.release)

	if err := <-done; err != nil {
		tb.Errorf("the call after the blob write: %v", err)
	}
}
