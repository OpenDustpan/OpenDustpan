package jobstore

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

var errRefusedBlob = errors.New("the blob is refused")

// lockRunner is a Runner that tells whether a write is active, and an audit
// store that counts the appends inside and outside a write.
type lockRunner struct {
	active          bool
	inside, outside int
}

func (r *lockRunner) Write(_ context.Context, _ namespace.Fence, fn func(Tx) error) error {
	r.active = true
	defer func() { r.active = false }()

	return fn(nil)
}

func (r *lockRunner) Read(context.Context, func(Tx) error) error { return errRefusedBlob }
func (r *lockRunner) Logger() *slog.Logger                       { return nil }

func (r *lockRunner) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	if r.active {
		r.inside++
	} else {
		r.outside++
	}

	return e, nil
}

// TestWriteItemKeyWritesTheEntryAfterTheTransaction proves that the refusal of
// a new item key blob leaves its audit entry, and that the append comes after
// the transaction: inside, it waits for the lock of its own write.
func TestWriteItemKeyWritesTheEntryAfterTheTransaction(t *testing.T) {
	t.Parallel()

	r := &lockRunner{active: false, inside: 0, outside: 0}
	s := New(r, idempotency.JobStartRetention())
	id := namespace.NewID()

	rec, err := scopeaudit.New(r, secret.ItemKeyFamily(), nil)
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	err = s.writeItemKey(t.Context(), fence, func(ctx context.Context, _ Tx) error {
		return errors.Join(errRefusedBlob, rec.RecordOutOfScope(ctx, id, "put", scopeaudit.OutsideNamespace))
	})

	if !errors.Is(err, errRefusedBlob) {
		t.Errorf("write = %v, want %v", err, errRefusedBlob)
	}

	if r.inside != 0 || r.outside != 1 {
		t.Errorf("%d appends in the transaction and %d after it, want 0 and 1", r.inside, r.outside)
	}
}

// TestNewItemKeyNeedsTheHold proves that an item key cannot start in a
// transaction that does not hold the entries back.
func TestNewItemKeyNeedsTheHold(t *testing.T) {
	t.Parallel()

	var n newItem

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	if _, err := newItemKey(t.Context(), txOfNothing{Tx: nil}, fence, &n); !errors.Is(err, errNoHold) {
		t.Errorf("new item key = %v, want %v", err, errNoHold)
	}
}

// txOfNothing is a transaction that a call must not use.
type txOfNothing struct{ Tx }
