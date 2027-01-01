package stack_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/pulumijournal"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// endableJob is a job port that allows each write until the job ends or its store fails.
type endableJob struct{ ended, down atomic.Bool }

func (j *endableJob) CheckEncrypt(ctx context.Context, id string, on stack.ID) error {
	return j.CheckLease(ctx, id, on)
}

func (j *endableJob) CheckStateWrite(ctx context.Context, id string, on stack.ID) error {
	return j.CheckLease(ctx, id, on)
}

func (j *endableJob) CheckLease(context.Context, string, stack.ID) error {
	if j.down.Load() {
		return errJobStoreDown
	}

	if j.ended.Load() {
		return identity.ErrDenied
	}

	return nil
}

// endingBlobs is a blob store in which the job ends during a write, when armed is set. The
// job store fails instead when fault is set.
type endingBlobs struct {
	blob.Store

	job          *endableJob
	armed, fault atomic.Bool
}

func (b *endingBlobs) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	err := b.Store.Put(ctx, key, r)
	if b.armed.Load() {
		b.job.ended.Store(true)
	}

	if b.fault.Load() {
		b.job.down.Store(true)
	}

	return err
}

// lateSave is an update of a job, on a service with the blob store blobs.
type lateSave struct {
	f     *buildFixture
	svc   *stack.Updates
	blobs *endingBlobs
	s     stack.Started
}

// newLateSave starts an update of a job with the journal version version. An update with
// no journal has one checkpoint.
func newLateSave(t *testing.T, version int64) lateSave {
	t.Helper()
	return lateSaveWithRead(t, version, nil)
}

func lateSaveWithRead(t *testing.T, version int64, edit func(*stack.Update)) lateSave {
	t.Helper()

	clk := newClock()
	f := newBuildFixture(t, clk, pulumijournal.NewReplayer(clk.Now, ""))
	job := &endableJob{ended: atomic.Bool{}, down: atomic.Bool{}}
	blobs := &endingBlobs{Store: f.blobs, job: job, armed: atomic.Bool{}, fault: atomic.Bool{}}

	journal, err := stack.NewJournalEntries(blobs, f.store, allowAll{}, 1<<20, f.refusals)
	if err != nil {
		t.Fatalf("journal writer: %v", err)
	}

	config := f.config
	config.Blobs, config.JobWrites, config.Journal = blobs, job, journal
	if edit != nil {
		config.Updates = changedImport{UpdateStore: config.Updates, job: job, edit: edit}
	}

	svc, err := stack.NewUpdates(config)
	if err != nil {
		t.Fatalf("new updates: %v", err)
	}

	u, err := svc.Create(stack.WithJob(t.Context(), jobWriter), f.ref, planOf(stack.KindUpdate, false))
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	by := stack.StartedBy{TokenID: "", JobID: jobWriter, CLIVersion: "", GateRevision: ""}

	s, err := svc.StartBy(t.Context(), f.ref, u.ID, by, version)
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	if version == 0 {
		err = svc.SaveCheckpoint(t.Context(), f.ref, u.ID, s.Token, checkpoint(1, deltaBaseText))
		if err != nil {
			t.Fatalf("save the first checkpoint: %v", err)
		}
	}

	return lateSave{f: f, svc: svc, blobs: blobs, s: s}
}

// savedParts is what a stack has: the blob key of the checkpoint of the update, the count of
// its journal batches, the count of the refused batches and the count of the blobs.
type savedParts struct {
	key      string
	batches  int
	refusals int
	blobs    int
}

// stored returns what the store has of the update.
func (l *lateSave) stored(t *testing.T) savedParts {
	t.Helper()

	cp, err := l.f.store.CheckpointByUpdate(t.Context(), l.f.ref, l.s.Update.ID)
	if err != nil && !errors.Is(err, stack.ErrNoState) {
		t.Fatalf("read the checkpoint: %v", err)
	}

	batches := len(l.f.journalKeys(t, l.s.Update.ID))

	refusals, err := l.f.store.JournalRefusals(t.Context(), "", l.s.Update.ID)
	if err != nil {
		t.Fatalf("read the refused batches: %v", err)
	}

	l.f.blobs.mu.Lock()
	defer l.f.blobs.mu.Unlock()

	return savedParts{
		key:      cp.BlobKey.String(),
		batches:  batches,
		refusals: len(refusals),
		blobs:    len(l.f.blobs.objects),
	}
}

// exported returns the deployment of the stack.
func exported(t *testing.T, l *lateSave) string {
	t.Helper()

	cp, err := l.svc.Export(t.Context(), l.f.ref)
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	return string(cp.Deployment)
}

// TestASaveThatOutlivesItsJobIsRefused ends the job while the server writes the blob of a
// save. The lease passed the first check. The commit asks again, so the save changes
// nothing and leaves no blob. The same save passes while the job lives.
func TestASaveThatOutlivesItsJobIsRefused(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		version int64
		do      func(ctx context.Context, l *lateSave) error
	}{
		{"checkpoint", 0, func(ctx context.Context, l *lateSave) error {
			return l.svc.SaveCheckpoint(ctx, l.f.ref, l.s.Update.ID, l.s.Token, checkpoint(2, deltaDoc("late")))
		}},
		{"checkpoint delta", 0, func(ctx context.Context, l *lateSave) error {
			in := deltaOf(2, deltaDoc("abXYef"), "["+innerEdit(2, 4, "XY")+"]")

			return l.svc.SaveCheckpointDelta(ctx, l.f.ref, l.s.Update.ID, l.s.Token, in)
		}},
		{"journal entries", 1, func(ctx context.Context, l *lateSave) error {
			return l.svc.AppendJournal(ctx, l.f.ref, l.s.Update.ID, l.s.Token, journalBatch(beginEntry(1, 1)))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			l := newLateSave(t, tc.version)
			before := l.stored(t)

			l.blobs.armed.Store(true)

			if err := tc.do(t.Context(), &l); !errors.Is(err, stack.ErrJobWrite) {
				t.Fatalf("save during the end of its job = %v, want ErrJobWrite", err)
			}

			if after := l.stored(t); after != before {
				t.Fatalf("stored = %+v, want %+v", after, before)
			}

			l.blobs.armed.Store(false)
			l.blobs.job.ended.Store(false)

			if err := tc.do(t.Context(), &l); err != nil {
				t.Fatalf("the same save with a live job = %v", err)
			}
		})
	}
}

// TestAnImportThatOutlivesItsJobIsRefused ends the job while the server writes the blob of
// an import. The service must still end its own import and release the stack.
func TestAnImportThatOutlivesItsJobIsRefused(t *testing.T) {
	t.Parallel()

	l := newLateSave(t, 0)

	_, err := l.svc.Complete(t.Context(), l.f.ref, l.s.Update.ID, l.s.Token, stack.StatusSucceeded)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}

	before := exported(t, &l)

	l.blobs.armed.Store(true)

	in := checkpoint(0, deltaDoc("late"))
	in.Sequence = 0

	done, err := l.svc.Import(stack.WithJob(t.Context(), jobWriter), l.f.ref, "tester", in)
	if !errors.Is(err, stack.ErrJobWrite) {
		t.Fatalf("import during the end of its job = %v, want ErrJobWrite", err)
	}

	if done.Kind != stack.KindImport || done.Status != stack.StatusFailed || done.JobID != jobWriter {
		t.Fatalf("import = %s %s %q, want the failed import of the job", done.Kind, done.Status, done.JobID)
	}

	if active, activeErr := l.svc.Active(t.Context(), l.f.ref); !errors.Is(activeErr, stack.ErrUpdateNotFound) {
		t.Errorf("active update after a refused import = %s, %v, want none", active.Status, activeErr)
	}

	if after := exported(t, &l); after != before {
		t.Fatalf("deployment after the refusal = %s, want %s", after, before)
	}
}

// TestABatchLostToAJobFaultStopsTheCompletion makes the job store fail while the server
// writes the blob of a journal batch. The update cannot complete without this batch, and it
// can complete after the client sends the batch again.
func TestABatchLostToAJobFaultStopsTheCompletion(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	l := newLateSave(t, 1)
	id, tok := l.s.Update.ID, l.s.Token

	if err := l.svc.AppendJournal(ctx, l.f.ref, id, tok, journalBatch(beginEntry(1, 1))); err != nil {
		t.Fatalf("first batch: %v", err)
	}

	second := journalBatch(successEntry(2, 1, newResource))

	l.blobs.fault.Store(true)

	if err := l.svc.AppendJournal(ctx, l.f.ref, id, tok, second); !errors.Is(err, errJobStoreDown) {
		t.Fatalf("batch during the fault = %v, want the fault", err)
	}

	l.blobs.fault.Store(false)
	l.blobs.job.down.Store(false)

	if _, err := l.svc.Complete(ctx, l.f.ref, id, tok, stack.StatusSucceeded); err == nil {
		t.Fatal("the update completed without a batch")
	}

	if err := l.svc.AppendJournal(ctx, l.f.ref, id, tok, second); err != nil {
		t.Fatalf("the same batch again: %v", err)
	}

	if _, err := l.svc.Complete(ctx, l.f.ref, id, tok, stack.StatusSucceeded); err != nil {
		t.Fatalf("complete after the batch = %v", err)
	}
}

// changedImport changes the row only after the save lost its job. A bad
// answer on that read must not let cleanup end a different update.
type changedImport struct {
	stack.UpdateStore

	job  *endableJob
	edit func(*stack.Update)
}

func (s changedImport) GetUpdate(ctx context.Context, ref stack.Ref, id stack.UpdateID) (stack.Update, error) {
	u, err := s.UpdateStore.GetUpdate(ctx, ref, id)
	if s.job.ended.Load() && err == nil {
		s.edit(&u)
	}

	return u, err
}

func TestImportCleanupChecksTheStoredUpdate(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		edit func(*stack.Update)
		want error
	}{
		{"kind", func(u *stack.Update) { u.Kind = stack.KindUpdate }, stack.ErrWrongUpdateState},
		{"job", func(u *stack.Update) { u.JobID = "other" }, stack.ErrWrongUpdateState},
		{"ID", func(u *stack.Update) { u.ID = "other" }, stack.ErrWrongUpdateState},
		{"stack", func(u *stack.Update) { u.Ref.Stack = "other" }, stack.ErrWrongUpdateState},
		{"journal", func(u *stack.Update) { u.JournalVersion = 1 }, stack.ErrWrongUpdateState},
		{"lease", func(u *stack.Update) { u.Lease.Digest[0] ^= 1 }, stack.ErrLeaseInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			l := lateSaveWithRead(t, 0, tc.edit)
			_, err := l.svc.Complete(t.Context(), l.f.ref, l.s.Update.ID, l.s.Token, stack.StatusSucceeded)
			if err != nil {
				t.Fatal(err)
			}

			l.blobs.armed.Store(true)
			in := checkpoint(0, deltaDoc("late"))
			in.Sequence = 0
			_, err = l.svc.Import(stack.WithJob(t.Context(), jobWriter), l.f.ref, "tester", in)
			if !errors.Is(err, stack.ErrJobWrite) || !errors.Is(err, tc.want) {
				t.Fatalf("import = %v, want the job refusal and %v", err, tc.want)
			}
		})
	}
}

// endingCheckpoints ends the job after the store has accepted the state.
type endingCheckpoints struct {
	stack.CheckpointStore

	end func()
}

func (s endingCheckpoints) PutCheckpoint(
	ctx context.Context,
	cp stack.Checkpoint,
	fence namespace.Fence,
) (bool, error) {
	known, err := s.CheckpointStore.PutCheckpoint(ctx, cp, fence)
	if err == nil {
		s.end()
	}

	return known, err
}

func TestImportLosesJobAfterSave(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]error{"job": stack.ErrJobWrite, "claim": stack.ErrJobClaimEnded} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkImportAfterSave(t, want)
		})
	}
}

func checkImportAfterSave(t *testing.T, want error) {
	t.Helper()

	clk := newClock()
	f := newBuildFixture(t, clk, pulumijournal.NewReplayer(clk.Now, ""))
	job := &endableJob{ended: atomic.Bool{}, down: atomic.Bool{}}
	config := f.config
	config.JobWrites = job
	config.Checkpoints = endingCheckpoints{CheckpointStore: config.Checkpoints, end: func() {
		if errors.Is(want, stack.ErrJobClaimEnded) {
			f.store.jobEnded = true
		} else {
			job.ended.Store(true)
		}
	}}

	svc, err := stack.NewUpdates(config)
	if err != nil {
		t.Fatal(err)
	}

	in := checkpoint(0, deltaDoc("saved"))
	in.Sequence = 0

	done, err := svc.Import(stack.WithJob(t.Context(), jobWriter), f.ref, "tester", in)
	if !errors.Is(err, want) || done.Status != stack.StatusFailed || done.JobID != jobWriter {
		t.Fatalf("import = %s %q, %v, want the failed import and %v", done.Status, done.JobID, err, want)
	}

	if _, activeErr := svc.Active(t.Context(), f.ref); !errors.Is(activeErr, stack.ErrUpdateNotFound) {
		t.Fatalf("active update after import: %v, want none", activeErr)
	}

	cp, err := svc.Export(t.Context(), f.ref)
	if err != nil || !bytes.Equal(cp.Deployment, in.Deployment) {
		t.Fatalf("export after import: %v, want the saved deployment", err)
	}
}
