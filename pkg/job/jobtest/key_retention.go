package jobtest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// keyExpiredAction is the action of the audit entry of a clear of an expired
// job-start key.
const keyExpiredAction = "job:key-expired"

// keyRetentionCases returns the cases of the retention of a job-start key: a
// key names its job for MinRetention from the creation of the job. The cases
// that age a job need a harness with AgeJob.
func keyRetentionCases() []suiteCase {
	return []suiteCase{
		{"a key of a job inside the retention age replays", testKeyInsideRetentionReplays},
		{
			"a key of a job older than the retention starts a new job that holds the key",
			testKeyPastRetentionStartsNewJob,
		},
		{"a key clear writes a job:key-expired entry that names the old job", testKeyClearAudits},
		{
			"a start on another unit under an expired key clears the old key and names both units",
			testKeyExpiredOtherUnit,
		},
		{"a retry of a start with edits gives the first job", testKeyOfEditsReplays},
		{"a key of a start with edits conflicts with another request or unit", testKeyOfEditsConflicts},
		{"a key of edits with another starter ID conflicts", testKeyOfEditsOtherStarter},
		{"a key finds its job", testJobOfKey},
		{"a key past the retention finds no job", testJobOfExpiredKey},
		{"a key of another principal clears nothing", testKeyExpiredOtherPrincipal},
		{"a start on another unit under a key inside the retention conflicts", testKeyOtherUnitWithin24Hours},
		{"another request under an expired key starts a new job", testExpiredKeyWithAnotherRequestStarts},
		{"a retry after the new job replays the new job", testRetryAfterNewJobReplays},
		{"a failed start under an expired key keeps the old key and writes no entry", testFailedExpiredStartKeepsKey},
		{"a key of a job that moves and cancels replays the first job", testKeyThroughTransitionsReplays},
		{
			"a waiting job past the retention approves and dispatches after a start cleared its key",
			testWaitingJobAfterKeyClearApproves,
		},
	}
}

// requireAgeJob skips a case whose harness cannot move the creation time of a
// stored job.
func requireAgeJob(t *testing.T, h Harness) {
	t.Helper()

	if h.AgeJob == nil {
		t.Skip("the harness cannot move the creation time of a job")
	}
}

// testKeyInsideRetentionReplays proves that a job inside the retention age
// still answers the start with its key. The store reads the database clock, and
// the clock moves between the age and the start, so the case uses an age with
// a margin. The exact end of the retention is a case of Retention.Expired.
func testKeyInsideRetentionReplays(t *testing.T, h Harness) {
	t.Helper()

	requireAgeJob(t, h)
	f := setUp(t, h)
	first := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-retention"), nil)

	h.AgeJob(t, first.ID, idempotency.MinRetention-time.Hour)

	again, created, err := h.Jobs.Create(t.Context(), *newJob(f.unit, job.OperationPlan, "start-retention"), nil,
		f.fence, []audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("Create at the retention age = %s, created %v, error %v; want the first job %s", again.ID, created,
			err, first.ID)
	}
}

// testKeyPastRetentionStartsNewJob proves that a key of an older job starts a
// new job, which holds the key, and that the old job loses it.
func testKeyPastRetentionStartsNewJob(t *testing.T, h Harness) {
	t.Helper()

	requireAgeJob(t, h)
	f := setUp(t, h)
	old := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-expired"), nil)

	h.AgeJob(t, old.ID, idempotency.MinRetention+time.Millisecond)

	next, created, err := h.Jobs.Create(t.Context(), *newJob(f.unit, job.OperationPlan, "start-expired"), nil,
		f.fence, []audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if err != nil || !created || next.ID == old.ID {
		t.Fatalf("Create past the retention = %s, created %v, error %v; want a new job", next.ID, created, err)
	}

	if next.IdempotencyKey != "start-expired" {
		t.Fatalf("the new job holds key %q, want start-expired", next.IdempotencyKey)
	}

	got, err := h.Jobs.Get(t.Context(), old.ID)
	if err != nil {
		t.Fatalf("Get the old job: %v", err)
	}

	if got.IdempotencyKey != "" {
		t.Fatalf("the old job holds key %q, want no key", got.IdempotencyKey)
	}
}

// testKeyClearAudits proves that the clear of an expired key appends a
// job:key-expired entry that names the old job, in the transaction of the
// start.
func testKeyClearAudits(t *testing.T, h Harness) {
	t.Helper()

	requireAgeJob(t, h)
	f := setUp(t, h)
	old := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-entry"), nil)

	h.AgeJob(t, old.ID, idempotency.MinRetention+time.Millisecond)

	next := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-entry"), nil)
	if next.ID == old.ID {
		t.Fatal("the expired start answered the old job")
	}

	var cleared *audit.Entry

	entries := allEntries(t, h, f)
	for i := range entries {
		if entries[i].Action == keyExpiredAction {
			cleared = &entries[i]

			break
		}
	}

	if cleared == nil {
		t.Fatalf("the clear of the key of job %s wrote no job:key-expired entry", old.ID)
	}

	if cleared.JobID != string(old.ID) {
		t.Fatalf("the job:key-expired entry names job %q, want %q", cleared.JobID, old.ID)
	}
}

// testExpiredKeyWithAnotherRequestStarts proves that the store compares an
// expired key with no request, so another body starts a new job.
func testExpiredKeyWithAnotherRequestStarts(t *testing.T, h Harness) {
	t.Helper()

	requireAgeJob(t, h)
	f := setUp(t, h)
	old := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-other"), nil)

	h.AgeJob(t, old.ID, idempotency.MinRetention+time.Millisecond)

	next, created, err := h.Jobs.Create(t.Context(), *newJob(f.unit, job.OperationApply, "start-other"), nil,
		f.fence, []audit.Entry{entry(f.unit, job.ActionUnitRunApply)})
	if err != nil || !created || next.ID == old.ID {
		t.Fatalf("Create with another request = %s, created %v, error %v; want a new job", next.ID, created, err)
	}
}

// testRetryAfterNewJobReplays proves that a key that an expired start took
// names the new job for its own retention.
func testRetryAfterNewJobReplays(t *testing.T, h Harness) {
	t.Helper()

	requireAgeJob(t, h)
	f := setUp(t, h)
	old := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-again"), nil)

	h.AgeJob(t, old.ID, idempotency.MinRetention+time.Millisecond)

	next := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-again"), nil)
	if next.ID == old.ID {
		t.Fatal("the expired start answered the old job")
	}

	again, created, err := h.Jobs.Create(t.Context(), *newJob(f.unit, job.OperationPlan, "start-again"), nil,
		f.fence, []audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if err != nil || created || again.ID != next.ID {
		t.Fatalf("the retry after the new job = %s, created %v, error %v; want the new job %s", again.ID, created,
			err, next.ID)
	}
}

// testKeyThroughTransitionsReplays proves that the transitions of a job never
// write its idempotency key: a job that dispatches, runs and cancels keeps its
// key, so a start with that key inside the retention replays the first job.
func testKeyThroughTransitionsReplays(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := create(t, h, f, newJob(f.unit, job.OperationRefresh, "start-moves"), nil)

	dispatched := apply(t, h, f, dispatch(&first))
	claimOp(t, h, "runner-1", job.RunnerKind(dispatched.Spec.Pool), time.Minute)
	running := claimed(t, h, f, &dispatched, "runner-1")

	canceled := apply(t, h, f, change(&running, job.EventCancel))
	if canceled.State != job.StateCanceling {
		t.Fatalf("cancel of the running job = %s, want canceling", canceled.State)
	}

	again, created, err := h.Jobs.Create(t.Context(), *newJob(f.unit, job.OperationRefresh, "start-moves"), nil,
		f.fence, []audit.Entry{entry(f.unit, job.ActionUnitRunApply)})
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("Create after the cancel = %s, created %v, error %v; want the first job %s", again.ID, created,
			err, first.ID)
	}

	if again.IdempotencyKey != "start-moves" {
		t.Fatalf("the replayed job holds key %q, want start-moves", again.IdempotencyKey)
	}

	entries := allEntries(t, h, f)
	for i := range entries {
		if entries[i].Action == keyExpiredAction {
			t.Fatalf("the start after the cancel wrote a %s entry", keyExpiredAction)
		}
	}
}

// testWaitingJobAfterKeyClearApproves proves that the clear of the expired key
// of a waiting job leaves the job usable: it takes its approvals and
// dispatches.
func testWaitingJobAfterKeyClearApproves(t *testing.T, h Harness) {
	t.Helper()

	requireAgeJob(t, h)
	f := setUp(t, h)
	waiting := awaitingApprovalKeyed(t, h, f, job.OperationApply, "start-waiting")
	if waiting.State != job.StateAwaitingApproval {
		t.Fatalf("the waiting job = %s, want awaiting-approval", waiting.State)
	}

	h.AgeJob(t, waiting.ID, idempotency.MinRetention+time.Millisecond)

	next := create(t, h, f, newJob(f.unit, job.OperationApply, "start-waiting"), nil)
	if next.ID == waiting.ID {
		t.Fatal("the expired start answered the waiting job")
	}

	cleared, err := h.Jobs.Get(t.Context(), waiting.ID)
	if err != nil {
		t.Fatalf("Get the waiting job: %v", err)
	}

	if cleared.IdempotencyKey != "" {
		t.Fatalf("the waiting job holds key %q after the clear, want no key", cleared.IdempotencyKey)
	}

	first := apply(t, h, f, verdict(&cleared, "cy", job.VerdictApprove, job.EventApprovalRecorded))
	second := apply(t, h, f, verdict(&first, "di", job.VerdictApprove, job.EventApproved))
	if second.State != job.StateQueued {
		t.Fatalf("the waiting job after its approvals = %s, want queued", second.State)
	}

	dispatched := apply(t, h, f, dispatch(&second))
	if dispatched.State != job.StateDispatched || dispatched.Phases[second.Current].Operation == "" {
		t.Fatalf("the dispatched job = %s, operation %q; want dispatched with an operation", dispatched.State,
			dispatched.Phases[second.Current].Operation)
	}
}

// testFailedExpiredStartKeepsKey proves that a start that fails after the
// clear rolls back, so the old job keeps its key.
func testFailedExpiredStartKeepsKey(t *testing.T, h Harness) {
	t.Helper()

	requireAgeJob(t, h)
	f := setUp(t, h)
	old := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-busy"), nil)

	h.AgeJob(t, old.ID, idempotency.MinRetention+time.Millisecond)

	// The apply job holds the unit for a change, so the next dispatch is busy.
	runApplyPhase(t, h, f)

	j := newJob(f.unit, job.OperationRefresh, "start-busy")

	_, _, err := h.Jobs.Create(t.Context(), *j, dispatchOf(j), f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunApply)})
	if !errors.Is(err, job.ErrUnitBusy) {
		t.Fatalf("Create under an expired key on a busy unit = %v, want ErrUnitBusy", err)
	}

	got, err := h.Jobs.Get(t.Context(), old.ID)
	if err != nil {
		t.Fatalf("Get the old job: %v", err)
	}

	if got.IdempotencyKey != "start-busy" {
		t.Fatalf("the old job holds key %q after the rollback, want start-busy", got.IdempotencyKey)
	}

	entries := allEntries(t, h, f)
	for i := range entries {
		if entries[i].Action == keyExpiredAction {
			t.Fatal("the failed start left a job:key-expired entry")
		}
	}
}

// otherUnit creates a second unit in the namespace of f.
func otherUnit(t *testing.T, h Harness, f fixture) identity.Object {
	t.Helper()

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "other")
	if err != nil {
		t.Fatalf("CreateUnit: %v", err)
	}

	return unit
}

// keyExpiredEntriesOf returns the job:key-expired entries of the namespace of f.
func keyExpiredEntriesOf(t *testing.T, h Harness, f fixture) []audit.Entry {
	t.Helper()

	var out []audit.Entry

	entries := allEntries(t, h, f)
	for i := range entries {
		if entries[i].Action == keyExpiredAction {
			out = append(out, entries[i])
		}
	}

	return out
}

// testKeyExpiredOtherUnit proves that an expired key that names a job on one
// unit is free for a start on another unit of the namespace: the new job
// holds the key, the old job holds none, and one job:key-expired entry names
// the old job, the unit of the old job and the unit of the new start.
func testKeyExpiredOtherUnit(t *testing.T, h Harness) {
	t.Helper()

	requireAgeJob(t, h)
	f := setUp(t, h)
	second := otherUnit(t, h, f)
	old := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-other-unit"), nil)

	h.AgeJob(t, old.ID, idempotency.MinRetention+time.Millisecond)

	next, created, err := h.Jobs.Create(t.Context(), *newJob(second, job.OperationPlan, "start-other-unit"), nil,
		f.fence, []audit.Entry{entry(second, job.ActionUnitRunPlan)})
	if err != nil || !created || next.ID == old.ID {
		t.Fatalf("Create on the other unit = %s, created %v, error %v; want a new job", next.ID, created, err)
	}

	if next.IdempotencyKey != "start-other-unit" {
		t.Fatalf("the job on the other unit holds key %q, want start-other-unit", next.IdempotencyKey)
	}

	got, err := h.Jobs.Get(t.Context(), old.ID)
	if err != nil || got.IdempotencyKey != "" {
		t.Fatalf("the old job = key %q, error %v; want no key", got.IdempotencyKey, err)
	}

	checkOtherUnitClear(t, h, f, &old, second)
}

// checkOtherUnitClear checks the one job:key-expired entry of the clear: the
// old job, the unit of the old job, the principal and the full reason, which
// names both units by their stable unit IDs.
func checkOtherUnitClear(t *testing.T, h Harness, f fixture, old *job.Job, second identity.Object) {
	t.Helper()

	cleared := keyExpiredEntriesOf(t, h, f)
	if len(cleared) != 1 {
		t.Fatalf("job:key-expired entries = %d, want 1", len(cleared))
	}

	if old.Spec.Unit.UnitID() == "" || second.UnitID() == "" {
		t.Fatalf("unit IDs = %q and %q, want both set", old.Spec.Unit.UnitID(), second.UnitID())
	}

	wantReason := "the idempotency key of job " + string(old.ID) + " on unit ID " + old.Spec.Unit.UnitID() +
		" is older than the key retention; the new start is on unit ID " + second.UnitID()

	if cleared[0].JobID != string(old.ID) || cleared[0].Object != f.unit.String() ||
		cleared[0].Subject != "al" || cleared[0].Reason != wantReason {
		t.Fatalf("job:key-expired entry = %+v, want the old job, unit %s, the principal and reason %q",
			cleared[0], f.unit, wantReason)
	}
}

// testKeyExpiredOtherPrincipal proves that a start under the key of another
// principal clears nothing: the store keeps the key of each principal apart,
// so the aged job keeps its key and its version, and no job:key-expired entry
// exists.
func testKeyExpiredOtherPrincipal(t *testing.T, h Harness) {
	t.Helper()

	requireAgeJob(t, h)
	f := setUp(t, h)
	old := create(t, h, f, newJob(f.unit, job.OperationPlan, "k1:principal-a"), nil)

	h.AgeJob(t, old.ID, idempotency.MinRetention+time.Millisecond)

	next := create(t, h, f, newJob(f.unit, job.OperationPlan, "k1:principal-b"), nil)
	if next.ID == old.ID {
		t.Fatal("the start of the other principal answered the old job")
	}

	got, err := h.Jobs.Get(t.Context(), old.ID)
	if err != nil {
		t.Fatalf("Get the old job: %v", err)
	}

	if got.IdempotencyKey != "k1:principal-a" || got.Version != old.Version {
		t.Fatalf("the old job = key %q, version %d; want key k1:principal-a, version %d",
			got.IdempotencyKey, got.Version, old.Version)
	}

	if n := len(keyExpiredEntriesOf(t, h, f)); n != 0 {
		t.Fatalf("job:key-expired entries = %d, want none", n)
	}
}

// testKeyOtherUnitWithin24Hours proves that the same key on another unit
// inside the retention gives ErrKeyConflict, stores no job, and leaves the key
// of the first job.
func testKeyOtherUnitWithin24Hours(t *testing.T, h Harness) {
	t.Helper()

	requireAgeJob(t, h)
	f := setUp(t, h)
	second := otherUnit(t, h, f)
	first := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-inside-other"), nil)

	h.AgeJob(t, first.ID, idempotency.MinRetention-time.Hour)

	next, created, err := h.Jobs.Create(t.Context(), *newJob(second, job.OperationPlan, "start-inside-other"), nil,
		f.fence, []audit.Entry{entry(second, job.ActionUnitRunPlan)})
	if !errors.Is(err, job.ErrKeyConflict) || created {
		t.Fatalf("Create = %s, created %v, error %v; want ErrKeyConflict", next.ID, created, err)
	}

	got, getErr := h.Jobs.Get(t.Context(), first.ID)
	if getErr != nil || got.IdempotencyKey != "start-inside-other" {
		t.Fatalf("the first job = key %q, error %v; want its key", got.IdempotencyKey, getErr)
	}

	if n := len(keyExpiredEntriesOf(t, h, f)); n != 0 {
		t.Fatalf("job:key-expired entries = %d, want none", n)
	}
}
