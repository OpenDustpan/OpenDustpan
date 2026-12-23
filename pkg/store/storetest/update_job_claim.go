package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/stack"
)

// UpdateJobClaimWorld is one fresh SQL store, seen through the ports that the
// update job claim suite uses.
type UpdateJobClaimWorld struct {
	Updates UpdatesStore
	Jobs    job.Store
	Durable durable.Store
	// Exec runs one SQL statement with no arguments, with no check of a port.
	// The statements are the same on every dialect.
	Exec func(t *testing.T, statement string)
	// Race runs one SQL statement in a transaction that stays open, starts
	// write, waits until write waits for a row of that transaction, commits
	// the transaction, and returns the error of write. It is nil for a store
	// that runs one write at a time.
	Race func(t *testing.T, statement string, write func() error) error
}

// UpdateJobClaimFactory returns a fresh UpdateJobClaimWorld for one subtest.
type UpdateJobClaimFactory func(t *testing.T) UpdateJobClaimWorld

// RunUpdateJobClaim executes the cases of the update-cycle ports for an update
// that a job started. They need the jobs and the durable operations of the
// same database: each write of a lease holder needs the claim that the job had
// at the start of the update.
func RunUpdateJobClaim(t *testing.T, newWorld UpdateJobClaimFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, w jobUpdateWorld)
		name string
	}{
		{name: "a live claim passes every write of the lease holder", test: testJobClaimLive},
		{name: "the start stores the live claim and not the one of the caller", test: testJobClaimBound},
		{name: "an ended update keeps its job and its end", test: testJobClaimCompletion},
		{name: "an update that no job started needs no claim", test: testJobClaimNoJob},
		{name: "a preview needs the claim too", test: testJobClaimPreview},
		{name: "a canceling job keeps its lease", test: testJobClaimCanceling},
		{name: "a check of a job that the store does not know is refused", test: testJobClaimCheckUnknown},
		{name: "the end of a restore needs the claim of its job", test: testJobClaimRestoreEnd},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.test(t, newJobUpdateWorld(t, newWorld(t)))
		})
	}

	t.Run("a write waits for an open change of the claim and is then refused", func(t *testing.T) {
		t.Parallel()

		testJobClaimRace(t, newWorld)
	})

	for _, loss := range jobClaimLosses() {
		t.Run("no write after the claim is lost: "+loss.name, func(t *testing.T) {
			t.Parallel()

			testJobClaimLost(t, newJobUpdateWorld(t, newWorld(t)), loss)
		})

		if loss.keepsStart {
			continue
		}

		t.Run("no start without a live claim: "+loss.name, func(t *testing.T) {
			t.Parallel()

			testJobClaimNoStart(t, newJobUpdateWorld(t, newWorld(t)), loss)
		})
	}
}

// jobUpdateWorld is a world with one stack and one job of that stack whose
// first phase holds a live claim.
type jobUpdateWorld struct {
	w     UpdateJobClaimWorld
	jobID string
	f     fixture
	claim durable.Claim
}

func newJobUpdateWorld(t *testing.T, w UpdateJobClaimWorld) jobUpdateWorld {
	t.Helper()

	f := newFixture(t, w.Updates)

	unit, err := identity.UnitObject("pulumi", f.ref.Namespace, f.ref.Project.String()+"/"+f.ref.Stack.String())
	if err != nil {
		t.Fatalf("unit of the stack: %v", err)
	}

	unit = unit.WithUnitID(mustStackID(t, w.Updates, f.ref).String())
	id, claim := claimedJob(t, w.Jobs, w.Durable, f.fence, unit)

	return jobUpdateWorld{w: w, f: f, jobID: string(id), claim: claim}
}

// runByJob creates and starts an update of plan with the job of the world. A
// mutating update is journaled, so that one update takes every write.
func (j jobUpdateWorld) runByJob(t *testing.T, id string, plan stack.Plan) stack.Update {
	t.Helper()

	u := j.f.create(t, j.f.ref, id, plan)
	u.JobID = j.jobID

	if u.Mutates() {
		u.JournalVersion = 1
	}

	return j.f.start(t, u)
}

// jobClaimLoss is one way in which a job loses the claim that it had at the
// start of an update.
type jobClaimLoss struct {
	lose func(t *testing.T, j jobUpdateWorld)
	name string
	// keepsStart tells that the job can still start a new update, because it
	// has another live claim or because only the row of the update changed.
	keepsStart bool
}

func jobClaimLosses() []jobClaimLoss {
	return []jobClaimLoss{
		{name: "the job was canceled", keepsStart: false, lose: setJob("state = 'canceled'")},
		{name: "the job succeeded", keepsStart: false, lose: setJob("state = 'succeeded'")},
		{name: "the job is of another stack", keepsStart: false, lose: setJob("unit_id = 'stk-other'")},
		{name: "the job runs no operation", keepsStart: false, lose: setJob("current_operation = ''")},
		{name: "the job runs another phase", keepsStart: true, lose: func(t *testing.T, j jobUpdateWorld) {
			t.Helper()
			setJob("current_operation = '"+string(otherPhase(t, j))+"'")(t, j)
		}},
		{name: "another runner took the claim over", keepsStart: true, lose: setClaim("claim_token = claim_token + 1")},
		{name: "the claim expired", keepsStart: false, lose: setClaim("claim_expires_at_ms = 1")},
		{name: "no runner holds the claim", keepsStart: false, lose: setClaim("claim_owner = NULL")},
		{name: "the operation ended", keepsStart: false, lose: setClaim("state = 'succeeded'")},
		{name: "the job is missing", keepsStart: true, lose: setUpdates("job_id = 'job-missing'")},
		{name: "the update is from before a restore", keepsStart: true, lose: setUpdates("job_fence = job_fence - 1")},
		{name: "the update stores no fence", keepsStart: true, lose: setUpdates("job_fence = 0")},
		{name: "the update names no claim", keepsStart: true, lose: setUpdates("job_operation = '', job_claim = 0")},
	}
}

func setJob(set string) func(t *testing.T, j jobUpdateWorld) {
	return func(t *testing.T, j jobUpdateWorld) {
		t.Helper()
		j.w.Exec(t, "UPDATE jobs SET "+set+" WHERE id = '"+j.jobID+"'")
	}
}

func setClaim(set string) func(t *testing.T, j jobUpdateWorld) {
	return func(t *testing.T, j jobUpdateWorld) {
		t.Helper()
		j.w.Exec(t, "UPDATE durable_operations SET "+set+" WHERE id = '"+string(j.claim.Operation)+"'")
	}
}

func setUpdates(set string) func(t *testing.T, j jobUpdateWorld) {
	return func(t *testing.T, j jobUpdateWorld) {
		t.Helper()
		j.w.Exec(t, "UPDATE updates SET "+set)
	}
}

// otherPhase starts and claims a second operation with the same claim token,
// so that only the ID of the operation tells the two claims apart.
func otherPhase(t *testing.T, j jobUpdateWorld) durable.ID {
	t.Helper()

	kind := job.RunnerKind(jobClaimEndPool)
	start := durable.StartRequest{Key: job.PhaseKey(job.ID(j.jobID), 1), Kind: kind, Version: 1, Input: nil}

	if _, _, err := j.w.Durable.Start(t.Context(), start); err != nil {
		t.Fatalf("start the operation of the next phase: %v", err)
	}

	op, err := j.w.Durable.Claim(t.Context(), durable.ClaimRequest{
		Owner: "runner-a", Kinds: []durable.Kind{kind}, MaxVersions: nil, Lease: time.Hour, TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("claim the operation of the next phase: %v", err)
	}

	if op.ID == j.claim.Operation || op.Claim.Token != j.claim.Token {
		t.Fatalf("next phase = %s with token %d, want another operation with token %d",
			op.ID, op.Claim.Token, j.claim.Token)
	}

	return op.ID
}

// leaseWrite is one write that the holder of the lease of u makes.
type leaseWrite struct {
	write func(t *testing.T, f fixture, u stack.Update) error
	name  string
}

func leaseWrites() []leaseWrite {
	save := func(change func(u stack.Update) stack.Update) func(*testing.T, fixture, stack.Update) error {
		return func(t *testing.T, f fixture, u stack.Update) error {
			t.Helper()

			return f.s.SaveLeasedUpdate(t.Context(), change(u), f.fence)
		}
	}

	return []leaseWrite{
		{name: "AppendEvents", write: func(t *testing.T, f fixture, u stack.Update) error {
			t.Helper()

			return f.s.AppendEvents(t.Context(), newEvents(u, 1, 7), f.fence)
		}},
		{name: "PutJournalRow", write: func(t *testing.T, f fixture, u stack.Update) error {
			t.Helper()
			_, err := f.s.PutJournalRow(t.Context(), journalRow(t, f.s, u, 7, 7), f.fence)

			return err
		}},
		{name: "PutCheckpoint", write: func(t *testing.T, f fixture, u stack.Update) error {
			t.Helper()
			_, err := f.s.PutCheckpoint(t.Context(), f.checkpoint(t, u, 7, `{"late":true}`), f.fence)

			return err
		}},
		{name: "CheckJobClaim", write: func(t *testing.T, f fixture, u stack.Update) error {
			t.Helper()

			stored, err := f.s.GetUpdate(t.Context(), u.Ref, u.ID)
			if err != nil {
				t.Fatalf("get update: %v", err)
			}

			return f.s.CheckJobClaim(t.Context(), stored)
		}},
		{name: "SaveLeasedUpdate of a copy with no job", write: save(func(u stack.Update) stack.Update {
			u = renewedUpdate(u)
			u.JobID, u.JobClaim = "", stack.JobClaim{Operation: "", Token: 0, Fence: 0}

			return u
		})},
		{name: "SaveLeasedUpdate of a renewal", write: save(renewedUpdate)},
		{name: "SaveLeasedUpdate of an end", write: save(func(u stack.Update) stack.Update {
			return ended(u, stack.StatusSucceeded)
		})},
	}
}

func renewedUpdate(u stack.Update) stack.Update {
	u.Lease.ExpiresAt = u.Lease.ExpiresAt.Add(time.Hour)
	u.Revision++

	return u
}

// testJobClaimCompletion proves that an update keeps the job that started it,
// and its end, through a completion with each result.
func testJobClaimCompletion(t *testing.T, j jobUpdateWorld) {
	t.Helper()

	j.f.checkCompletion(t, j.runByJob(t, "u1", mutating()), stack.StatusSucceeded)
	j.f.checkCompletion(t, j.runByJob(t, "u2", mutating()), stack.StatusFailed)
}

func testJobClaimLive(t *testing.T, j jobUpdateWorld) {
	t.Helper()

	u := j.runByJob(t, "u1", mutating())

	for _, w := range leaseWrites() {
		if w.name == "SaveLeasedUpdate of a copy with no job" {
			continue
		}

		if err := w.write(t, j.f, u); err != nil {
			t.Fatalf("%s with a live claim = %v, want nil", w.name, err)
		}

		if w.name == "SaveLeasedUpdate of a renewal" {
			u = renewedUpdate(u)
		}
	}

	got, err := j.f.s.GetUpdate(t.Context(), j.f.ref, u.ID)
	if err != nil || got.Status != stack.StatusSucceeded || got.JobID != j.jobID || got.JobClaim != u.JobClaim {
		t.Fatalf("update after the end = %+v, %v; want succeeded with job %s and claim %+v",
			got, err, j.jobID, u.JobClaim)
	}
}

func testJobClaimBound(t *testing.T, j jobUpdateWorld) {
	t.Helper()

	want := stack.JobClaim{
		Operation: string(j.claim.Operation), Token: j.claim.Token, Fence: j.f.fence.FailoverVersion,
	}

	u := j.f.create(t, j.f.ref, "u1", mutating())
	u.JobID, u.JobClaim = j.jobID, stack.JobClaim{Operation: "op-forged", Token: 99, Fence: 99}
	u = j.f.start(t, u)

	if u.JobClaim != want {
		t.Fatalf("claim of the started update = %+v, want %+v", u.JobClaim, want)
	}

	got, err := j.f.s.ActiveUpdate(t.Context(), j.f.ref)
	if err != nil || got.JobClaim != want || got.JobID != j.jobID {
		t.Fatalf("active update = %+v, %v; want job %s with claim %+v", got, err, j.jobID, want)
	}
}

func testJobClaimNoJob(t *testing.T, j jobUpdateWorld) {
	t.Helper()

	u := j.f.create(t, j.f.ref, "u1", mutating())
	u.JobClaim, u.JournalVersion = stack.JobClaim{Operation: "op-forged", Token: 99, Fence: 99}, 1
	u = j.f.start(t, u)

	if u.JobClaim != (stack.JobClaim{Operation: "", Token: 0, Fence: 0}) {
		t.Fatalf("claim of an update that no job started = %+v, want none", u.JobClaim)
	}

	setJob("state = 'canceled'")(t, j)

	for _, w := range leaseWrites() {
		if err := w.write(t, j.f, u); err != nil {
			t.Fatalf("%s of an update that no job started = %v, want nil", w.name, err)
		}

		if w.name == "SaveLeasedUpdate of a copy with no job" {
			u = renewedUpdate(u)
		}

		if w.name == "SaveLeasedUpdate of a renewal" {
			u = renewedUpdate(u)
		}
	}
}

func testJobClaimPreview(t *testing.T, j jobUpdateWorld) {
	t.Helper()

	u := j.runByJob(t, "p1", preview())
	if err := j.f.s.AppendEvents(t.Context(), newEvents(u, 1, 0), j.f.fence); err != nil {
		t.Fatalf("events of a preview with a live claim = %v, want nil", err)
	}

	setJob("state = 'canceled'")(t, j)

	err := j.f.s.AppendEvents(t.Context(), newEvents(u, 1, 1), j.f.fence)
	if !errors.Is(err, stack.ErrJobClaimEnded) {
		t.Fatalf("events of a preview after the job = %v, want ErrJobClaimEnded", err)
	}

	err = j.f.s.SaveLeasedUpdate(t.Context(), ended(u, stack.StatusSucceeded), j.f.fence)
	if !errors.Is(err, stack.ErrJobClaimEnded) {
		t.Fatalf("end of a preview after the job = %v, want ErrJobClaimEnded", err)
	}

	assertUpdate(t, j.f, u)
}

// testJobClaimCanceling shows that a job that a person cancels keeps its lease
// until its phase ends, so that the CLI can save the state of its last steps.
func testJobClaimCanceling(t *testing.T, j jobUpdateWorld) {
	t.Helper()

	u := j.runByJob(t, "u1", mutating())
	setJob("state = 'canceling'")(t, j)

	if _, err := j.f.s.PutCheckpoint(t.Context(), j.f.checkpoint(t, u, 1, "{}"), j.f.fence); err != nil {
		t.Fatalf("checkpoint while the job cancels = %v, want nil", err)
	}
}

func testJobClaimCheckUnknown(t *testing.T, j jobUpdateWorld) {
	t.Helper()

	u := j.runByJob(t, "u1", mutating())

	for name, change := range map[string]struct {
		job   string
		claim stack.JobClaim
	}{
		"an unknown job":   {"job-missing", u.JobClaim},
		"a hostile job ID": {"' OR 1=1 --", u.JobClaim},
		"no claim":         {u.JobID, stack.JobClaim{Operation: "", Token: 0, Fence: 0}},
		"an older fence": {u.JobID, stack.JobClaim{
			Operation: u.JobClaim.Operation, Token: u.JobClaim.Token, Fence: u.JobClaim.Fence - 1,
		}},
		"an older token":    {u.JobID, stack.JobClaim{Operation: u.JobClaim.Operation, Token: 0, Fence: u.JobClaim.Fence}},
		"another operation": {u.JobID, stack.JobClaim{Operation: "op-other", Token: u.JobClaim.Token, Fence: u.JobClaim.Fence}},
	} {
		err := j.f.s.CheckJobClaim(t.Context(), withJob(u, change.job, change.claim))
		if !errors.Is(err, stack.ErrJobClaimEnded) {
			t.Errorf("CheckJobClaim with %s = %v, want ErrJobClaimEnded", name, err)
		}
	}

	other := u
	other.Ref = j.f.other(t)

	if err := j.f.s.CheckJobClaim(t.Context(), other); !errors.Is(err, stack.ErrJobClaimEnded) {
		t.Errorf("CheckJobClaim for another stack = %v, want ErrJobClaimEnded", err)
	}
}

func withJob(u stack.Update, id string, claim stack.JobClaim) stack.Update {
	u.JobID, u.JobClaim = id, claim

	return u
}

func testJobClaimRestoreEnd(t *testing.T, j jobUpdateWorld) {
	t.Helper()

	restore, stackID := stackRestoreFixture(t, j.f)
	setUpdates("job_id = 'job-missing'")(t, j)

	done := ended(restore, stack.StatusSucceeded)
	entry := stackRestoreEntryFor(j.f.ref.Namespace, stackID, done)

	err := j.f.s.SaveUpdateWithEntry(t.Context(), done, j.f.fence, entry)
	if !errors.Is(err, stack.ErrJobClaimEnded) {
		t.Fatalf("end of the restore of a missing job = %v, want ErrJobClaimEnded", err)
	}

	if got := stackRestoreEntries(t, j.f.s, j.f.ref.Namespace); len(got) != 0 {
		t.Fatalf("restore entries after a refused end = %+v, want none", got)
	}
}

// testJobClaimLost sends each write of the lease holder after the job lost its
// claim. Each one is refused and changes nothing. A cancel by a person, which
// needs no lease, still ends the update, with the checkpoint that the server
// builds from the journal.
func testJobClaimLost(t *testing.T, j jobUpdateWorld, loss jobClaimLoss) {
	t.Helper()

	u := j.runByJob(t, "u1", mutating())

	row := journalRow(t, j.f.s, u, 1, 1)
	if _, err := j.f.s.PutJournalRow(t.Context(), row, j.f.fence); err != nil {
		t.Fatalf("journal batch before the loss: %v", err)
	}

	loss.lose(t, j)

	for _, w := range leaseWrites() {
		err := w.write(t, j.f, u)
		if !errors.Is(err, stack.ErrJobClaimEnded) || !errors.Is(err, stack.ErrLeaseInvalid) {
			t.Errorf("%s = %v, want ErrJobClaimEnded, which wraps ErrLeaseInvalid", w.name, err)
		}
	}

	if _, err := j.f.s.PutJournalRow(t.Context(), row, j.f.fence); !errors.Is(err, stack.ErrJobClaimEnded) {
		t.Errorf("retry of a stored batch = %v, want ErrJobClaimEnded", err)
	}

	assertNoLateWrite(t, j.f, u)

	built := j.f.checkpoint(t, u, 0, "{}")
	if _, err := j.f.s.PutBuiltCheckpoint(t.Context(), built, j.f.fence); err != nil {
		t.Fatalf("built checkpoint for a cancel = %v, want nil", err)
	}

	stored, err := j.f.s.GetUpdate(t.Context(), j.f.ref, u.ID)
	if err != nil {
		t.Fatalf("get update: %v", err)
	}

	if err := j.f.s.SaveUpdate(t.Context(), ended(stored, stack.StatusCanceled), j.f.fence); err != nil {
		t.Fatalf("cancel after the job = %v, want nil", err)
	}

	if v := j.f.stackVersion(t, j.f.ref); v != u.Version {
		t.Fatalf("stack version after the cancel = %d, want %d", v, u.Version)
	}
}

// assertNoLateWrite fails t unless the update u still runs at its revision
// with one journal batch, no checkpoint and no event.
func assertNoLateWrite(t *testing.T, f fixture, u stack.Update) {
	t.Helper()

	got, err := f.s.GetUpdate(t.Context(), f.ref, u.ID)
	if err != nil || got.Status != stack.StatusRunning || got.Revision != u.Revision ||
		!got.Lease.ExpiresAt.Equal(u.Lease.ExpiresAt) {
		t.Fatalf("update after the refused writes = %+v, %v; want %+v", got, err, u)
	}

	if _, err = f.s.LatestCheckpoint(t.Context(), f.ref); !errors.Is(err, stack.ErrNoState) {
		t.Fatalf("latest checkpoint after the refused writes: %v, want ErrNoState", err)
	}

	events, err := f.s.ListEvents(t.Context(), f.ref, u.ID, -1, 10)
	if err != nil || len(events) != 0 {
		t.Fatalf("events after the refused writes = %v, %v; want none", events, err)
	}

	keys, err := f.s.JournalKeys(t.Context(), mustStackID(t, f.s, f.ref), u.ID)
	if err != nil || len(keys) != 1 {
		t.Fatalf("journal after the refused writes = %v, %v; want the first batch", keys, err)
	}
}

// testJobClaimRace opens a cancel of the job and a takeover of its claim, each
// in a transaction of its own, and sends a write of the lease holder. The
// write reads the claim only after the change committed, so it is refused.
func testJobClaimRace(t *testing.T, newWorld UpdateJobClaimFactory) {
	t.Helper()

	for _, table := range []string{"jobs", "durable_operations"} {
		w := newWorld(t)
		if w.Race == nil {
			t.Skip("the store runs one write at a time")
		}

		j := newJobUpdateWorld(t, w)
		u := j.runByJob(t, "u1", mutating())

		statement := "UPDATE jobs SET state = 'canceled' WHERE id = '" + j.jobID + "'"
		if table == "durable_operations" {
			statement = "UPDATE durable_operations SET claim_token = claim_token + 1 WHERE id = '" +
				string(j.claim.Operation) + "'"
		}

		cp := j.f.checkpoint(t, u, 1, "{}")

		err := w.Race(t, statement, func() error {
			_, err := j.f.s.PutCheckpoint(t.Context(), cp, j.f.fence)

			return err
		})
		if !errors.Is(err, stack.ErrJobClaimEnded) {
			t.Fatalf("checkpoint during a change of %s = %v, want ErrJobClaimEnded", table, err)
		}
	}
}

func testJobClaimNoStart(t *testing.T, j jobUpdateWorld, loss jobClaimLoss) {
	t.Helper()

	loss.lose(t, j)

	for _, plan := range []stack.Plan{mutating(), preview()} {
		u := j.f.create(t, j.f.ref, ident.NewID("u"), plan)

		start := started(t, u)
		start.JobID = j.jobID

		if _, err := j.f.s.StartUpdate(t.Context(), start, j.f.fence); !errors.Is(err, stack.ErrJobNotLive) ||
			!errors.Is(err, identity.ErrUnauthenticated) {
			t.Fatalf("start of %s = %v, want ErrJobNotLive, which wraps ErrUnauthenticated", plan.Kind, err)
		}

		assertUpdate(t, j.f, u)
	}
}
