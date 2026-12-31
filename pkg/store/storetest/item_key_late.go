package storetest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
	"opendustpan.org/opendustpan/pkg/stack"
)

// LateKeyStore is what the late item key cases need of a store: a namespace,
// a stack, the updates of the stack, and the read of an item key record.
type LateKeyStore interface {
	stack.UpdateStore
	StackReader

	CreateNamespace(ctx context.Context, ns namespace.Namespace) error
	CreateStack(ctx context.Context, st stack.Stack, fence namespace.Fence) error
	GetItemKey(ctx context.Context, ref secret.ItemRef) (secret.ItemKey, error)
	// DatabaseNow gives the clock of the database. A case can run on a fake
	// clock of the process, so its keys start by the clock of the database.
	DatabaseNow(ctx context.Context) (time.Time, error)
}

// LateKeyRig is one store of the late item key cases.
type LateKeyRig struct {
	// Store is the store under test.
	Store LateKeyStore
	// Jobs runs the transactions of the job stores of Store.
	Jobs jobstore.Runner
	// SetAttemptDeadline makes the attempt deadline of each transaction that
	// starts after the call d after its start.
	SetAttemptDeadline func(d time.Duration)
	// SetNow replaces the clock of the attempt deadline of the store.
	SetNow func(now func() time.Time)
	// UpdateClockReads is how often CreateUpdate reads that clock: the start of
	// the attempt, each check before the record write, and the check before
	// the commit.
	UpdateClockReads int
}

// LateKeyFactory returns a fresh rig for one case.
type LateKeyFactory func(t *testing.T) LateKeyRig

// LateKeyCase runs one case. A store that can run on a fake clock passes a
// function that runs test in a synctest bubble: the attempt then does not lose
// time while a slow machine starts the transaction.
type LateKeyCase func(t *testing.T, test func(t *testing.T))

// inTimeDeadline is the attempt deadline of the case that commits. No start of
// a transaction takes that long, also not on a slow machine. lateDeadline is
// the attempt deadline of the late cases, and lateWait is longer than it.
const (
	inTimeDeadline = time.Minute
	lateDeadline   = 2 * time.Second
	lateWait       = lateDeadline + 400*time.Millisecond
)

// RunLateItemKeyCommits checks that every write path that can write an item
// key record ends at the attempt deadline, and at the deadline of the prepared key,
// which is earlier in the server: the update path (CreateUpdate) and the job
// path (the job runner). A record write after the deadline, and a
// commit after the deadline of a record written in time, both fail with
// secret.ErrItemKeyAttemptExpired and leave no record, so the reaper never
// deletes the blob of a record that commits. The context of each call has no
// deadline: the store must give the transaction its own. run runs each case.
func RunLateItemKeyCommits(t *testing.T, run LateKeyCase, newRig LateKeyFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, r LateKeyRig)
		name string
	}{
		{name: "an update that writes its item key record in time commits", test: lateUpdateInTime},
		{name: "an update whose item key is late fails", test: lateUpdateKey},
		{name: "an update that passes the deadline at any check fails", test: lateUpdateAtEachCheck},
		{name: "a job write that writes an item key record after the deadline fails", test: lateJobWrite},
		{name: "a job write whose commit comes after the deadline fails", test: lateJobCommit},
		{name: "a job write whose commit comes after the deadline of its item key fails", test: lateJobKeyCommit},
		{name: "a record write after the deadline is refused before the commit", test: lateRecordWrite},
		{name: "an attempt that is old by the clock of the database writes no record", test: oldByTheDatabase},
		{name: "a job write ends at the deadline of the context of its caller", test: lateJobContext},
		{name: "a job write that fails after its item key record leaves no record", test: jobKeyRollback},
		{name: "a job read transaction writes no item key record", test: lateJobRead},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run(t, func(t *testing.T) {
				t.Helper()

				tc.test(t, newRig(t))
			})
		})
	}
}

// lateFixture is the namespace and the stack of one case.
type lateFixture struct {
	fence namespace.Fence
	ref   stack.Ref
}

func newLateFixture(t *testing.T, r LateKeyRig) lateFixture {
	t.Helper()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: now(), Name: "acme", PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := r.Store.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	st := newStack(ns.Name, "web", "prod")
	if err := r.Store.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	PlaceStack(t, r.Store, st.Ref)

	return lateFixture{fence: ns.Fence(), ref: st.Ref}
}

// lateRef returns the reference of an item key of a job plan in the namespace
// of fence.
func lateRef(t *testing.T, fence namespace.Fence, item string) secret.ItemRef {
	t.Helper()

	scope, err := secret.NewScope(fence.Namespace, "job-1")
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	ref, err := secret.NewItemRef(scope, secret.ItemKindPlan, item)
	if err != nil {
		t.Fatalf("item ref: %v", err)
	}

	return ref
}

// databaseNow returns the time on the clock of the database.
func databaseNow(t *testing.T, r LateKeyRig) time.Time {
	t.Helper()

	at, err := r.Store.DatabaseNow(t.Context())
	if err != nil {
		t.Fatalf("clock of the database: %v", err)
	}

	return at
}

// lateRigKey returns a prepared key of ref that starts now by the clock of the
// database, and has left to its deadline on the clock of the process.
func lateRigKey(t *testing.T, r LateKeyRig, ref secret.ItemRef, left time.Duration) secret.PreparedItemKey {
	t.Helper()

	return secrettest.PreparedKeyStarted(t, ref, databaseNow(t, r), left)
}

// sleepFor waits for d.
func sleepFor(d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()

	<-timer.C
}

// createLateUpdate runs CreateUpdate of one update with a prepared key that has
// left to its deadline, and returns the reference of the key and the error.
func createLateUpdate(
	t *testing.T,
	r LateKeyRig,
	f lateFixture,
	id string,
	left time.Duration,
) (secret.ItemRef, error) {
	t.Helper()

	u := newUpdate(f.ref, id, stack.Plan{
		Kind: stack.KindUpdate, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: "",
		GateBasis: "",
	}, "", 0)
	key := lateRigKey(t, r, UpdateKey(t, r.Store, u).Ref(), left)

	return key.Ref(), r.Store.CreateUpdate(t.Context(), u, key, f.fence)
}

// wantNoLateUpdate fails the case when the update id left its row.
func wantNoLateUpdate(t *testing.T, r LateKeyRig, f lateFixture, id stack.UpdateID) {
	t.Helper()

	if _, err := r.Store.GetUpdate(t.Context(), f.ref, id); !errors.Is(err, stack.ErrUpdateNotFound) {
		t.Errorf("row of a late update %s: err = %v, want ErrUpdateNotFound", id, err)
	}
}

// wantNoLateRecord fails the case when err is not ErrItemKeyAttemptExpired or
// when the record of ref exists.
func wantNoLateRecord(t *testing.T, r LateKeyRig, err error, ref secret.ItemRef) {
	t.Helper()

	if !errors.Is(err, secret.ErrItemKeyAttemptExpired) {
		t.Fatalf("late write err = %v, want ErrItemKeyAttemptExpired", err)
	}

	if _, getErr := r.Store.GetItemKey(t.Context(), ref); !errors.Is(getErr, secret.ErrKeyNotFound) {
		t.Errorf("a late write left a record: err = %v", getErr)
	}
}

func lateUpdateInTime(t *testing.T, r LateKeyRig) {
	t.Helper()

	f := newLateFixture(t, r)

	ref, err := createLateUpdate(t, r, f, "u-in-time", inTimeDeadline)
	if err != nil {
		t.Fatalf("create update in time: %v", err)
	}

	if _, getErr := r.Store.GetItemKey(t.Context(), ref); getErr != nil {
		t.Errorf("record of the update: %v", getErr)
	}

	if _, getErr := r.Store.GetUpdate(t.Context(), f.ref, "u-in-time"); getErr != nil {
		t.Errorf("update: %v", getErr)
	}
}

func lateUpdateKey(t *testing.T, r LateKeyRig) {
	t.Helper()

	f := newLateFixture(t, r)

	ref, err := createLateUpdate(t, r, f, "u-late", -time.Second)
	wantNoLateRecord(t, r, err, ref)
	wantNoLateUpdate(t, r, f, "u-late")
}

// lateUpdateAtEachCheck runs CreateUpdate with a clock that passes the deadline
// at its second read, then at its third read, and so on. The update fails each
// time, also when only the last read, which is the check before the commit, is
// late. With no late read it commits.
func lateUpdateAtEachCheck(t *testing.T, r LateKeyRig) {
	t.Helper()

	f := newLateFixture(t, r)
	start := time.Now()

	for inTime := 1; inTime <= r.UpdateClockReads; inTime++ {
		reads := 0

		r.SetNow(func() time.Time {
			reads++
			if reads > inTime {
				return start.Add(2 * secret.ItemKeyAttemptDeadline)
			}

			return start
		})

		id := fmt.Sprintf("u-late-%d", inTime)
		ref, err := createLateUpdate(t, r, f, id, secret.ItemKeyAttemptDeadline)

		if inTime < r.UpdateClockReads {
			wantNoLateRecord(t, r, err, ref)
			wantNoLateUpdate(t, r, f, stack.UpdateID(id))

			continue
		}

		if err != nil || reads != r.UpdateClockReads {
			t.Errorf("create update with no late read = %v after %d reads of the clock, want %d reads and no error",
				err, reads, r.UpdateClockReads)
		}
	}
}

// lateJob runs one job write that waits for before, writes the record of the
// prepared key of a job plan that has left to its deadline, and waits for after.
func lateJob(t *testing.T, r LateKeyRig, left, before, after time.Duration) (secret.ItemRef, error) {
	t.Helper()

	f := newLateFixture(t, r)
	ref := lateRef(t, f.fence, "pln-late")

	began := false
	started := databaseNow(t, r)

	err := r.Jobs.Write(t.Context(), f.fence, func(tx jobstore.Tx) error {
		began = true

		sleepFor(before)

		// The key gets its deadline here, so the write is in time also when a
		// slow machine starts the transaction late.
		key := secrettest.PreparedKeyStarted(t, ref, started, left)
		if _, err := tx.ItemKeys(f.fence).CreateItemKey(t.Context(), key); err != nil {
			return err
		}

		sleepFor(after)

		return nil
	})
	if !began {
		t.Fatalf("the job write did not start, so the case proved nothing: %v", err)
	}

	return ref, err
}

func lateJobWrite(t *testing.T, r LateKeyRig) {
	t.Helper()

	r.SetAttemptDeadline(lateDeadline)

	ref, err := lateJob(t, r, inTimeDeadline, lateWait, 0)
	wantNoLateRecord(t, r, err, ref)
}

func lateJobCommit(t *testing.T, r LateKeyRig) {
	t.Helper()

	r.SetAttemptDeadline(lateDeadline)

	ref, err := lateJob(t, r, inTimeDeadline, 0, lateWait)
	wantNoLateRecord(t, r, err, ref)
}

// lateJobKeyCommit gives the transaction a deadline that is far away, so only
// the deadline of the prepared key ends it.
func lateJobKeyCommit(t *testing.T, r LateKeyRig) {
	t.Helper()

	r.SetAttemptDeadline(inTimeDeadline)

	ref, err := lateJob(t, r, lateDeadline, 0, lateWait)
	wantNoLateRecord(t, r, err, ref)
}

// lateRecordWrite looks at the answer of the record write itself: the check before
// the commit gives the same error, so the error of the job write alone does not
// show that the late write was refused.
func lateRecordWrite(t *testing.T, r LateKeyRig) {
	t.Helper()

	f := newLateFixture(t, r)
	ref := lateRef(t, f.fence, "pln-record")
	late := lateRigKey(t, r, ref, -time.Second)

	var writeErr error

	err := r.Jobs.Write(t.Context(), f.fence, func(tx jobstore.Tx) error {
		_, writeErr = tx.ItemKeys(f.fence).CreateItemKey(t.Context(), late)

		return writeErr
	})
	if !errors.Is(writeErr, secret.ErrItemKeyAttemptExpired) {
		t.Errorf("record write after the deadline = %v, want ErrItemKeyAttemptExpired", writeErr)
	}

	wantNoLateRecord(t, r, err, ref)
}

// oldByTheDatabase gives the keys an attempt that is older than the attempt
// deadline by the clock of the database, and in time by the clock of the process,
// as after a suspend of the host. No check of the process sees the end. An attempt
// that is a minute younger than the deadline commits.
func oldByTheDatabase(t *testing.T, r LateKeyRig) {
	t.Helper()

	f := newLateFixture(t, r)

	wantOld := func(name string, err error, ref secret.ItemRef) {
		if !errors.Is(err, blob.ErrAttemptExpired) {
			t.Errorf("%s with an old attempt = %v, want blob.ErrAttemptExpired", name, err)
		}

		wantNoLateRecord(t, r, err, ref)
	}

	keyOf := func(ref secret.ItemRef, age time.Duration) secret.PreparedItemKey {
		key := secrettest.PreparedKeyStarted(t, ref, databaseNow(t, r).Add(-age), secret.ItemKeyAttemptDeadline)
		// The clock of the process stopped, so half of the attempt is left.
		r.SetNow(func() time.Time { return key.Deadline().Add(-secret.ItemKeyAttemptDeadline / 2) })

		return key
	}

	const margin = time.Minute

	update := func(id string, age time.Duration) (secret.ItemRef, error) {
		u := newUpdate(f.ref, id, mutating(), "", 0)
		key := keyOf(UpdateKey(t, r.Store, u).Ref(), age)

		return key.Ref(), r.Store.CreateUpdate(t.Context(), u, key, f.fence)
	}

	write := func(item string, age time.Duration) (secret.ItemRef, error) {
		key := keyOf(lateRef(t, f.fence, item), age)

		return key.Ref(), r.Jobs.Write(t.Context(), f.fence, func(tx jobstore.Tx) error {
			_, err := tx.ItemKeys(f.fence).CreateItemKey(t.Context(), key)

			return err
		})
	}

	ref, err := update("u-old", blob.AttemptDeadline+margin)
	wantOld("update", err, ref)
	wantNoLateUpdate(t, r, f, "u-old")

	ref, err = write("pln-old", blob.AttemptDeadline+margin)
	wantOld("job write", err, ref)

	if _, err = update("u-young", blob.AttemptDeadline-margin); err != nil {
		t.Errorf("update with an attempt in time: %v", err)
	}

	if _, err = write("pln-young", blob.AttemptDeadline-margin); err != nil {
		t.Errorf("job write with an attempt in time: %v", err)
	}
}

// lateJobContext gives the transaction no deadline but the one of the context of
// the call. The record write is in time and the commit is late.
func lateJobContext(t *testing.T, r LateKeyRig) {
	t.Helper()

	f := newLateFixture(t, r)
	ref := lateRef(t, f.fence, "pln-context")

	key := lateRigKey(t, r, ref, inTimeDeadline)

	ctx, cancel := context.WithTimeout(t.Context(), lateDeadline)
	defer cancel()

	var writeErr error

	err := r.Jobs.Write(ctx, f.fence, func(tx jobstore.Tx) error {
		_, writeErr = tx.ItemKeys(f.fence).CreateItemKey(ctx, key)
		if writeErr != nil {
			return writeErr
		}

		sleepFor(lateWait)

		return nil
	})
	if writeErr != nil {
		t.Fatalf("write in time: %v", writeErr)
	}

	wantNoLateRecord(t, r, err, ref)
}

// errJobRollback is the error of a job write that asks for a rollback.
var errJobRollback = errors.New("roll back the job write")

// jobKeyRollback writes a record in a job write that fails after it. The write
// reads its own record, and the record goes with the transaction. The same write
// with no failure keeps the record.
func jobKeyRollback(t *testing.T, r LateKeyRig) {
	t.Helper()

	f := newLateFixture(t, r)
	ref := lateRef(t, f.fence, "pln-rollback")

	write := func(result error) error {
		key := lateRigKey(t, r, ref, inTimeDeadline)

		return r.Jobs.Write(t.Context(), f.fence, func(tx jobstore.Tx) error {
			keys := tx.ItemKeys(f.fence)

			created, err := keys.CreateItemKey(t.Context(), key)
			if err != nil {
				return err
			}

			if got, getErr := keys.GetItemKey(t.Context(), ref); getErr != nil || got.ID != created.ID {
				t.Errorf("record inside the transaction = %s, %v, want %s", got.ID, getErr, created.ID)
			}

			return result
		})
	}

	if err := write(errJobRollback); !errors.Is(err, errJobRollback) {
		t.Fatalf("failed job write = %v, want its own error", err)
	}

	if _, err := r.Store.GetItemKey(t.Context(), ref); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Errorf("a failed job write left a record: err = %v", err)
	}

	if err := write(nil); err != nil {
		t.Fatalf("job write: %v", err)
	}

	if _, err := r.Store.GetItemKey(t.Context(), ref); err != nil {
		t.Errorf("a committed job write lost its record: %v", err)
	}
}

func lateJobRead(t *testing.T, r LateKeyRig) {
	t.Helper()

	f := newLateFixture(t, r)
	ref := lateRef(t, f.fence, "pln-read")
	key := lateRigKey(t, r, ref, inTimeDeadline)

	err := r.Jobs.Read(t.Context(), func(tx jobstore.Tx) error {
		_, err := tx.ItemKeys(f.fence).CreateItemKey(t.Context(), key)

		return err
	})
	wantNoLateRecord(t, r, err, ref)
}
