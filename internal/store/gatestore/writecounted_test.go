package gatestore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/gatestore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errFnFailed is the error that a transaction function of the tests returns.
var errFnFailed = errors.New("fn failed")

// countedRunner is a Runner that records whether a transaction committed.
type countedRunner struct {
	committed bool
	entry     audit.Entry
}

// Write implements gatestore.Runner.
func (r *countedRunner) Write(
	_ context.Context, _ gate.Scope, _ namespace.Fence, e audit.Entry, fn func(gatestore.Tx) error,
) error {
	if err := fn(countedTx{Tx: nil}); err != nil {
		return err
	}

	r.committed = true
	r.entry = e

	return nil
}

// WriteCounted implements gatestore.Runner.
func (r *countedRunner) WriteCounted(
	ctx context.Context, scope gate.Scope, fence namespace.Fence, e audit.Entry,
	fn func(gatestore.Tx) (int64, error),
) error {
	e, run, err := gatestore.CountedWrite(e, fn)
	if err != nil {
		return err
	}

	return r.Write(ctx, scope, fence, e, run)
}

// WriteRecord implements gatestore.Runner.
func (r *countedRunner) WriteRecord(
	context.Context, namespace.Name, namespace.Fence, func(gatestore.Tx) error,
) error {
	return nil
}

// Read implements gatestore.Runner.
func (r *countedRunner) Read(context.Context, func(gatestore.Tx) error) error { return nil }

// countedTx is the transaction of a countedRunner. The cases use no method
// of the transaction.
type countedTx struct{ gatestore.Tx }

// countedEntry returns a valid audit entry with no change.
func countedEntry() audit.Entry {
	return audit.Entry{
		At: time.UnixMilli(1_760_000_000_000), Namespace: "acme", Subject: "alice", IDPSubject: "",
		TokenID: "",
		Action:  "namespace:manage-gates", Object: "acme", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "",
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "",
		Reason: "", Origin: nil,
	}
}

func TestWriteCountedRefusesNegativeCount(t *testing.T) {
	t.Parallel()

	scope := gate.NamespaceScope("acme")
	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	run := &countedRunner{committed: false, entry: countedEntry()}

	err := run.WriteCounted(t.Context(), scope, fence, countedEntry(),
		func(gatestore.Tx) (int64, error) { return -1, nil })
	if !errors.Is(err, gate.ErrInvalid) {
		t.Fatalf("WriteCounted(negative) = %v, want gate.ErrInvalid", err)
	}

	if run.committed {
		t.Fatal("WriteCounted(negative) committed the transaction, want a rollback")
	}

	if len(run.entry.Changes) != 0 {
		t.Fatalf("WriteCounted(negative) appended %v, want no change", run.entry.Changes)
	}
}

func TestWriteCountedRollsBackWhenFnFails(t *testing.T) {
	t.Parallel()

	scope := gate.NamespaceScope("acme")
	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	run := &countedRunner{committed: false, entry: countedEntry()}

	err := run.WriteCounted(t.Context(), scope, fence, countedEntry(),
		func(gatestore.Tx) (int64, error) { return 0, errFnFailed })
	if !errors.Is(err, errFnFailed) {
		t.Fatalf("WriteCounted(fn error) = %v, want the error of fn", err)
	}

	if run.committed {
		t.Fatal("WriteCounted(fn error) committed the transaction, want a rollback")
	}

	if len(run.entry.Changes) != 0 {
		t.Fatalf("WriteCounted(fn error) appended %v, want no change", run.entry.Changes)
	}
}

func TestWriteCountedAppendsTheCount(t *testing.T) {
	t.Parallel()

	scope := gate.NamespaceScope("acme")
	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	run := &countedRunner{committed: false, entry: countedEntry()}

	err := run.WriteCounted(t.Context(), scope, fence, countedEntry(),
		func(gatestore.Tx) (int64, error) { return 7, nil })
	if err != nil {
		t.Fatalf("WriteCounted() = %v", err)
	}

	if !run.committed {
		t.Fatal("WriteCounted() rolled back the transaction")
	}

	want := audit.Change{Key: "pruned", Old: nil, New: "7", Layer: "", TakesEffect: ""}

	if len(run.entry.Changes) != 1 || run.entry.Changes[0] != want {
		t.Fatalf("WriteCounted() changes = %v, want [%v]", run.entry.Changes, want)
	}
}
