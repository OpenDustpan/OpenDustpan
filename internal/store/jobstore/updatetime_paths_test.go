package jobstore_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// The write paths of the tests share one clock time, one namespace and one
// claim.
const (
	testClockMs    = int64(1_700_000_000_000)
	testNamespace  = namespace.Name("acme")
	testUnitID     = "unt-1"
	testClaimToken = int64(7)
)

// testUnit returns the unit of the jobs of the tests.
func testUnit(t *testing.T) identity.Object {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", testNamespace, "net")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	return unit.WithUnitID(testUnitID)
}

// testFence returns the fence of the namespace of the tests.
func testFence() namespace.Fence {
	return namespace.Fence{Namespace: testNamespace, FailoverVersion: 0}
}

// testClaim returns the claim of the first phase of the jobs of the tests.
func testClaim() durable.Claim {
	return durable.Claim{Operation: "op-1", Owner: "runner-1", Token: testClaimToken, ExpiresAt: time.Time{}}
}

// testPhase returns a phase of kind k with the operation op.
func testPhase(kind job.PhaseKind, op string) job.Phase {
	return job.Phase{
		Kind: kind, Operation: op, Claims: 0, Executor: "", Steps: nil, ProxyLogs: nil, StateVersion: "", Plan: nil,
		Gates: nil, Approvals: nil, StartedAt: time.Time{}, FinishedAt: time.Time{},
		Refusals:   nil,
		Waits:      0,
		HeldToken:  0,
		Decision:   nil,
		Earlier:    nil,
		ReportedAt: time.Time{},
	}
}

// testJob returns the job of the tests with every field set. A test row
// changes the fields of its path only.
func testJob(unit identity.Object, updatedAt time.Time) job.Job {
	return job.Job{
		ID:          "job-1",
		NamespaceID: "",
		Spec: job.Spec{
			Unit: unit, Operation: job.OperationApply, Purpose: job.PurposeNone, Executor: job.ExecutorRunner,
			Location:       job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""},
			LocationSource: "",
			Steps: []job.Step{{
				Name: "apply", Role: job.RoleTool, Phase: job.PhaseApply, Args: nil, Env: nil, Dir: "",
				Timeout: 0, AllowFailure: false, ChangesResources: true, Outputs: nil,
			}},
			Pool: "", Profile: "", Edits: nil, Delivery: "", Defaulted: nil,
			RefProtected: false,
		},
		State:            job.StateQueued,
		Wait:             job.WaitNone,
		WaitsFor:         "",
		Reason:           "",
		Phases:           []job.Phase{testPhase(job.PhaseApply, "")},
		Current:          0,
		StartedBy:        "ada",
		Source:           job.SourceAPI,
		Agent:            "",
		AgentMode:        "",
		BreakGlass:       nil,
		Trigger:          nil,
		Delivery:         nil,
		Closed:           nil,
		Intent:           nil,
		Cleanup:          nil,
		Verification:     job.VerificationNone,
		VerificationNote: nil,
		IdempotencyKey:   "",
		RequestHash:      "",
		Version:          1,
		CreatedAt:        updatedAt.Add(-time.Hour),
		UpdatedAt:        updatedAt,
		StateChangedAt:   time.Time{},
		StartedByID:      "",
		StartedWith:      "",
		Restored:         nil,
	}
}

// awaitJob returns the job of the closeAwaiting path: a write-back job that
// waits for the state version of its unit.
func awaitJob(id job.ID, unit identity.Object, updatedAt time.Time) job.Job {
	j := testJob(unit, updatedAt)
	j.ID = id
	j.State = job.StateAwaitingState
	j.Spec.Executor = job.ExecutorWriteBack
	j.Phases = []job.Phase{testPhase(job.PhaseDeliver, "")}
	j.Delivery = &job.DeliveryResult{
		Delivery: job.DeliveryDirectPush, Commit: "c0ffee", Branch: "main", ReviewRequest: "",
		MergedAt: time.Time{}, DeliveredAt: updatedAt.Add(-time.Hour),
	}

	return j
}

// closedJob returns the job of the setVerificationIn path: a write-back job
// that a state version closed.
func closedJob(unit identity.Object, updatedAt time.Time) job.Job {
	j := testJob(unit, updatedAt)
	j.ID = "job-verify"
	j.State = job.StateSucceeded
	j.Spec.Executor = job.ExecutorWriteBack
	j.Phases = []job.Phase{testPhase(job.PhaseDeliver, "")}
	j.Closed = &job.StateVersion{
		Unit: unit, VersionID: "sv-1", Commit: "c0ffee", Job: "job-verify",
		At: updatedAt.Add(-time.Hour), Final: true,
	}
	j.Verification = job.VerificationPending

	return j
}

// runningJob returns the job of the record and save paths: a runner job that
// runs the first phase of the operation op-1.
func runningJob(id job.ID, unit identity.Object, updatedAt time.Time) job.Job {
	j := testJob(unit, updatedAt)
	j.ID = id
	j.State = job.StateRunning
	j.Phases = []job.Phase{testPhase(job.PhaseApply, "op-1")}

	return j
}

// changeOf returns a change of the job id from the version v by the event ev.
func changeOf(id job.ID, v int64, ev job.Event) job.Change {
	return job.Change{
		Job: id, Version: v, Event: ev, Wait: job.WaitNone, Reason: "", Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{},
		Approval: nil, End: nil,
	}
}

// phaseClaimOf returns the claim of the first phase of the job id.
func phaseClaimOf(id job.ID) job.PhaseClaim {
	return job.PhaseClaim{Job: id, Phase: 0, Claim: testClaim(), Fence: testFence()}
}

// readJob reads the job id back through the store.
func readJob(t *testing.T, s *jobstore.Store, id job.ID) job.Job {
	t.Helper()

	j, err := s.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("get job %s: %v", id, err)
	}

	return j
}

// writeApply performs one write of the job id through the applyIn path: the
// event need-approval on a queued job, and the event cancel on the job that
// waits for approval.
func writeApply(t *testing.T, s *jobstore.Store, _ *fakeTx, id job.ID) {
	t.Helper()

	cur := readJob(t, s, id)

	ev := job.EventNeedApproval
	if cur.State != job.StateQueued {
		ev = job.EventCancel
	}

	_, err := s.Apply(t.Context(), changeOf(id, cur.Version, ev), testFence(), nil)
	if err != nil {
		t.Fatalf("apply %s: %v", ev, err)
	}
}

// writeAwait closes the awaiting job id through the closeAwaiting path, with
// a final state version of the unit at the clock time.
func writeAwait(t *testing.T, tx jobstore.CloseTx, id job.ID, unit identity.Object, clock time.Time) {
	t.Helper()

	closed, err := jobstore.CloseAwaiting(t.Context(), tx, testNamespace, jobstore.FinalVersion{
		UnitID: unit.UnitID(), VersionID: "sv-1", Commit: "c0ffee", Job: "", At: clock,
	}, nil)
	if err != nil {
		t.Fatalf("close awaiting: %v", err)
	}

	if len(closed) != 1 || closed[0].ID != id {
		t.Fatalf("closed %d jobs, want the job %s", len(closed), id)
	}
}

// writeVerification performs one write of the job id through the
// setVerificationIn path.
func writeVerification(t *testing.T, s *jobstore.Store, _ *fakeTx, id job.ID) {
	t.Helper()

	v := job.VerificationResult{
		State: job.VerificationVerified, Note: job.VerificationNote{Rule: job.RuleContent, Reason: ""},
	}

	if err := s.SetVerification(t.Context(), id, v, testFence(), nil); err != nil {
		t.Fatalf("set verification %+v: %v", v, err)
	}
}

// writeStepRecord appends one step record to the job id through the
// AppendStepRecord path.
func writeStepRecord(t *testing.T, s *jobstore.Store, _ *fakeTx, id job.ID) {
	t.Helper()

	cur := readJob(t, s, id)
	name := fmt.Sprintf("step-%d", len(cur.Phases[0].Steps)+1)

	r := job.StepRecord{
		Name: name, Token: testClaimToken, ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, Log: nil,
		Earlier:     nil,
		CleanupMode: "",
		RunAs:       nil,
	}

	if err := s.AppendStepRecord(t.Context(), phaseClaimOf(id), r); err != nil {
		t.Fatalf("append step record %s: %v", name, err)
	}
}

// writeSave performs one write of the job id through the save path: it begins
// the step apply on the first write, and ends it on the second.
func writeSave(t *testing.T, s *jobstore.Store, _ *fakeTx, id job.ID) {
	t.Helper()

	cur := readJob(t, s, id)
	pc := phaseClaimOf(id)

	if len(cur.Phases[0].Steps) == 0 {
		if err := s.BeginStep(t.Context(), pc, "apply"); err != nil {
			t.Fatalf("begin step: %v", err)
		}

		return
	}

	end := job.StepEndRecord{Exit: 0, Closing: nil, CleanupMode: "", RunAs: nil}

	if err := s.EndStep(t.Context(), pc, "apply", end); err != nil {
		t.Fatalf("end step: %v", err)
	}
}

// writeNeedApproval performs one write of the job id through the applyIn
// path, with the event need-approval.
func writeNeedApproval(t *testing.T, s *jobstore.Store, _ *fakeTx, id job.ID) {
	t.Helper()

	cur := readJob(t, s, id)

	_, err := s.Apply(t.Context(), changeOf(id, cur.Version, job.EventNeedApproval), testFence(), nil)
	if err != nil {
		t.Fatalf("apply need-approval: %v", err)
	}
}

// writeClaim performs one write of the job id through the applyIn path, with
// the event claim of the first phase.
func writeClaim(t *testing.T, s *jobstore.Store, _ *fakeTx, id job.ID) {
	t.Helper()

	cur := readJob(t, s, id)
	claim := testClaim()
	c := changeOf(id, cur.Version, job.EventClaim)
	c.Executor, c.Claim = "runner-1", &claim

	_, err := s.Apply(t.Context(), c, testFence(), nil)
	if err != nil {
		t.Fatalf("apply claim: %v", err)
	}
}

// writePhaseDone performs one write of the job id through the applyIn path,
// with the event phase-done.
func writePhaseDone(t *testing.T, s *jobstore.Store, _ *fakeTx, id job.ID) {
	t.Helper()

	cur := readJob(t, s, id)

	_, err := s.Apply(t.Context(), changeOf(id, cur.Version, job.EventPhaseDone), testFence(), nil)
	if err != nil {
		t.Fatalf("apply phase-done: %v", err)
	}
}

// checkStateChangedAt fails unless the job changed its state at want.
func checkStateChangedAt(t *testing.T, got *job.Job, want time.Time) {
	t.Helper()

	if !got.StateChangedAt.Equal(want) {
		t.Fatalf("state changed at = %v, want the clock time %v", got.StateChangedAt, want)
	}
}

// checkPhaseStartedAt fails unless the first phase of the job started at want.
func checkPhaseStartedAt(t *testing.T, got *job.Job, want time.Time) {
	t.Helper()

	if !got.Phases[0].StartedAt.Equal(want) {
		t.Fatalf("phase started at = %v, want the clock time %v", got.Phases[0].StartedAt, want)
	}
}

// checkPhaseFinishedAt fails unless the first phase of the job finished at want.
func checkPhaseFinishedAt(t *testing.T, got *job.Job, want time.Time) {
	t.Helper()

	if !got.Phases[0].FinishedAt.Equal(want) {
		t.Fatalf("phase finished at = %v, want the clock time %v", got.Phases[0].FinishedAt, want)
	}
}

// fakeTx is a jobstore.Tx over rows in memory. It carries the methods that
// the write paths of these tests reach. The embedded interface stays nil.
type fakeTx struct {
	jobstore.Tx

	// restarted holds the operations of the calls of RestartOperation.
	restarted []durable.ID
	// last is the last claim of the last call of RestartOperation.
	last int64

	now   time.Time
	rows  map[job.ID]jobstore.Row
	order []job.ID
	// keyRead, when set, answers the next call of JobByKey, so that a test
	// shows a read of a row that another writer replaced before the update.
	// JobByKey clears it.
	keyRead *jobstore.Row
	// audits holds the entries that AppendAudit received, in order.
	audits []audit.Entry
	// auditErr, when set, fails the next call of AppendAudit, so that a test
	// shows a start whose record fails.
	auditErr error
	// noticeErr, when set, fails each call of AppendNotice.
	noticeErr error
}

// AppendNotice implements jobstore.Tx. It keeps nothing.
func (f *fakeTx) AppendNotice(context.Context, namespace.Name, notify.Notification) error {
	return f.noticeErr
}

// newFakeTx returns a transaction over no rows, on the clock time now.
func newFakeTx(now time.Time) *fakeTx {
	return &fakeTx{
		Tx: nil, now: now, rows: map[job.ID]jobstore.Row{}, order: nil, keyRead: nil, audits: nil, auditErr: nil,
		noticeErr: nil, restarted: nil, last: 0,
	}
}

// Now implements jobstore.Tx.
func (*fakeTx) FreshWindow(context.Context) (time.Duration, error) {
	return job.ConfirmFreshness, nil
}

func (f *fakeTx) Now(context.Context) (time.Time, error) { return f.now, nil }

// Job implements jobstore.Tx.
func (f *fakeTx) Job(_ context.Context, id job.ID) (jobstore.Row, bool, error) {
	r, ok := f.rows[id]

	return r, ok, nil
}

// JobByKey implements jobstore.Tx.
func (f *fakeTx) JobByKey(_ context.Context, ns namespace.Name, key string) (jobstore.Row, bool, error) {
	if f.keyRead != nil {
		r := *f.keyRead
		f.keyRead = nil

		return r, true, nil
	}

	for _, id := range f.order {
		r := f.rows[id]
		if r.Namespace == ns && r.Key == key {
			return r, true, nil
		}
	}

	var none jobstore.Row

	return none, false, nil
}

// InsertJob implements jobstore.Tx.
func (f *fakeTx) InsertJob(_ context.Context, r jobstore.Row) error {
	for id := range f.rows {
		cur := f.rows[id]
		if r.Key != "" && cur.Namespace == r.Namespace && cur.Key == r.Key {
			return jobstore.ErrKeyIndex
		}
	}

	if _, ok := f.rows[r.ID]; ok {
		return job.ErrConflict
	}

	f.rows[r.ID] = r
	f.order = append(f.order, r.ID)

	return nil
}

// UnitNamespace implements jobstore.Tx: every unit is live in the test namespace.
func (f *fakeTx) UnitNamespace(context.Context, string) (namespace.Name, bool, error) {
	return testNamespace, true, nil
}

// CountOpen implements jobstore.Tx.
func (f *fakeTx) CountOpen(_ context.Context, ns namespace.Name, unitID string) (int, error) {
	n := 0

	for id := range f.rows {
		r := f.rows[id]
		if r.Namespace != ns || r.State.Terminal() {
			continue
		}

		if unitID != "" && r.UnitID != unitID {
			continue
		}

		n++
	}

	return n, nil
}

// UpdateJob implements jobstore.Tx. It clears the stored key only for the
// clear signal, as the query of an adapter does.
func (f *fakeTx) UpdateJob(_ context.Context, r jobstore.Row, prev int64) (bool, error) {
	cur, ok := f.rows[r.ID]
	if !ok || cur.Version != prev {
		return false, nil
	}

	key := cur.Key
	if r.ClearsKey() {
		key = ""
	}

	// The stored row keeps no clear signal, as a column of an adapter does.
	stored := jobstore.Row{
		ID: r.ID, Namespace: r.Namespace, NamespaceID: r.NamespaceID, UnitID: r.UnitID, Seq: r.Seq,
		State: r.State, Wait: r.Wait, Phase: r.Phase, Changes: r.Changes, Operation: r.Operation,
		Key: key, Version: r.Version, Body: r.Body, CreatedMs: r.CreatedMs,
		UpdatedMs: r.UpdatedMs, StateChangedMs: r.StateChangedMs,
	}

	f.rows[r.ID] = stored

	return true, nil
}

// Awaiting implements jobstore.Tx.
func (f *fakeTx) Awaiting(_ context.Context, ns namespace.Name, unitID string) ([]jobstore.Row, error) {
	var out []jobstore.Row

	for _, id := range f.order {
		r := f.rows[id]
		if r.Namespace == ns && r.UnitID == unitID && r.State == job.StateAwaitingState {
			out = append(out, r)
		}
	}

	return out, nil
}

// StartOperation implements jobstore.Tx.
func (f *fakeTx) StartOperation(_ context.Context, req *durable.StartRequest) (string, error) {
	return "op-" + string(req.Kind), nil
}

// CoveringLocks implements jobstore.Tx. No lock covers a unit.
func (*fakeTx) CoveringLocks(context.Context, namespace.Name, string) ([]manuallock.Lock, error) {
	return nil, nil
}

// HolderOf implements jobstore.Tx. No job holds a unit.
func (*fakeTx) HolderOf(context.Context, namespace.Name, string, job.ID) (job.ID, bool, error) {
	return "", false, nil
}

// ActiveFreeze implements jobstore.Tx. No freeze is active.
func (*fakeTx) ActiveFreeze(context.Context, namespace.Name, time.Time) (string, bool, error) {
	return "", false, nil
}

// RestartOperation implements jobstore.Tx.
func (f *fakeTx) RestartOperation(_ context.Context, id durable.ID, last int64) error {
	f.last = last
	f.restarted = append(f.restarted, id)

	return nil
}

// CheckClaim implements jobstore.Tx.
func (f *fakeTx) CheckClaim(context.Context, durable.Claim) error { return nil }

func (f *fakeTx) InsertHold(context.Context, namespace.Name, string, *changehold.Hold) error {
	return nil
}

func (f *fakeTx) HoldForOpening(context.Context, changehold.Opening) (*changehold.Hold, bool, error) {
	return nil, false, nil
}

func (f *fakeTx) ExpiredHolds(context.Context, changehold.Key, int32, time.Time) ([]changehold.Candidate, error) {
	return nil, nil
}

func (f *fakeTx) StandingHolds(context.Context, string, time.Time) ([]changehold.Row, error) {
	return nil, nil
}

func (f *fakeTx) ConfirmHold(
	context.Context, changehold.Key, durable.Claim, time.Time,
) (changehold.ConfirmResult, error) {
	return changehold.ConfirmConfirmed, nil
}

func (f *fakeTx) StateVersion(context.Context, namespace.Name, string) (string, error) {
	return "", nil
}

func (f *fakeTx) RecordHoldResult(context.Context, changehold.Key, durable.Claim, job.State) error {
	return nil
}

func (f *fakeTx) OpenHold(context.Context, changehold.Key, changehold.OpenCode, time.Time) (bool, error) {
	return true, nil
}

// AppendAudit implements jobstore.Tx.
func (f *fakeTx) AppendAudit(_ context.Context, e []audit.Entry) error {
	if f.auditErr != nil {
		err := f.auditErr
		f.auditErr = nil

		return err
	}

	f.audits = append(f.audits, e...)

	return nil
}

// SettingValue implements jobstore.Tx: no setting row, so the store uses the
// default of the resolver.
func (f *fakeTx) SettingValue(context.Context, string) (string, bool, error) { return "", false, nil }

// PrincipalKind implements jobstore.Tx: no principal row, so the rule of the
// approver refuses an approval of the authentication none.
func (f *fakeTx) PrincipalKind(context.Context, string, string) (identity.Kind, bool, error) {
	return "", false, nil
}

// put stores j as the row of its ID, as a write of the store would.
func (f *fakeTx) put(t *testing.T, j *job.Job) {
	t.Helper()

	body, err := jobstore.EncodeJobBody(j)
	if err != nil {
		t.Fatalf("encode body of job %s: %v", j.ID, err)
	}

	r := jobstore.Row{
		ID: j.ID, Namespace: j.Spec.Unit.Namespace(), NamespaceID: j.NamespaceID, UnitID: j.Spec.Unit.UnitID(), Seq: 0,
		State: j.State, Wait: j.Wait, Phase: j.Current, Changes: false, Operation: "",
		Key: j.IdempotencyKey, Version: j.Version, Body: body, CreatedMs: j.CreatedAt.UnixMilli(),
		UpdatedMs: j.UpdatedAt.UnixMilli(), StateChangedMs: j.StateChangedAt.UnixMilli(),
	}
	if j.Current < len(j.Phases) {
		r.Changes = j.Phases[j.Current].Kind.Changes()
		r.Operation = j.Phases[j.Current].Operation
	}

	if _, ok := f.rows[j.ID]; !ok {
		f.order = append(f.order, j.ID)
	}

	f.rows[j.ID] = r
}

// fakeRunner runs every read and write of a store on one fake transaction.
type fakeRunner struct {
	tx *fakeTx
}

// Write implements jobstore.Runner. It runs the write on the one fake
// transaction, and restores it when the write fails, as an adapter rolls its
// transaction back.
func (r fakeRunner) Write(_ context.Context, _ namespace.Fence, fn func(jobstore.Tx) error) error {
	rows := maps.Clone(r.tx.rows)
	order := slices.Clone(r.tx.order)
	audits := slices.Clone(r.tx.audits)

	err := fn(r.tx)
	if err != nil {
		r.tx.rows, r.tx.order, r.tx.audits = rows, order, audits
	}

	return err
}

// Read implements jobstore.Runner.
func (r fakeRunner) Read(_ context.Context, fn func(jobstore.Tx) error) error {
	return fn(r.tx)
}

// Logger implements jobstore.Runner: nil, so the store logs nothing.
func (fakeRunner) Logger() *slog.Logger { return nil }

// writePath is one path that writes a job row through a public store method.
type writePath struct {
	// first returns the job to store before the first write.
	first func() job.Job
	// write performs one write through the public store method of the path.
	write func(t *testing.T, s *jobstore.Store, tx *fakeTx, id job.ID)
	// second returns the job to store before the second write, given the job
	// after the first write, or nil to write the first job again.
	second func(first job.Job) job.Job
}

// TestUpdateTimeMovesOnEachWritePath proves that each write path moves the
// update time of its job row: the first write moves it past the clock, and
// the second write moves it at least one millisecond after the first, while
// the clock of the database stands still.
func TestUpdateTimeMovesOnEachWritePath(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)

	for name, tc := range map[string]writePath{
		"applyIn": {
			first: func() job.Job {
				j := testJob(unit, clock)
				j.ID = "job-apply"

				return j
			},
			write:  writeApply,
			second: nil,
		},
		"closeAwaiting": {
			// A final state version closes a job once, so the second write
			// closes a second job, which starts at the update time of the
			// first.
			first: func() job.Job {
				return awaitJob("job-await-1", unit, clock)
			},
			write: func(t *testing.T, _ *jobstore.Store, tx *fakeTx, id job.ID) {
				t.Helper()

				writeAwait(t, tx, id, unit, clock)
			},
			second: func(first job.Job) job.Job {
				return awaitJob("job-await-2", unit, first.UpdatedAt)
			},
		},
		"setVerificationIn": {
			first: func() job.Job {
				return closedJob(unit, clock)
			},
			// A job has one result, so the second write is for a second job.
			write: writeVerification,
			second: func(first job.Job) job.Job {
				next := closedJob(unit, first.UpdatedAt)
				next.ID = "job-verify-2"

				return next
			},
		},
		"AppendStepRecord": {
			first: func() job.Job {
				return runningJob("job-record", unit, clock)
			},
			write:  writeStepRecord,
			second: nil,
		},
		"save": {
			first: func() job.Job {
				return runningJob("job-save", unit, clock)
			},
			write:  writeSave,
			second: nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tx := newFakeTx(clock)
			s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

			first := tc.first()
			tx.put(t, &first)

			tc.write(t, s, tx, first.ID)
			gotFirst := readJob(t, s, first.ID)

			if !gotFirst.UpdatedAt.After(clock) {
				t.Fatalf("updated at of the first write = %v, want after the clock time %v", gotFirst.UpdatedAt, clock)
			}

			secondID := first.ID
			if tc.second != nil {
				next := tc.second(gotFirst)
				tx.put(t, &next)
				secondID = next.ID
			}

			tc.write(t, s, tx, secondID)
			gotSecond := readJob(t, s, secondID)

			if gotSecond.UpdatedAt.Before(gotFirst.UpdatedAt.Add(time.Millisecond)) {
				t.Fatalf("updated at of the second write = %v, want at least 1 ms after %v", gotSecond.UpdatedAt,
					gotFirst.UpdatedAt)
			}
		})
	}
}

// clockCase is one write path and the field that must keep the clock time.
type clockCase struct {
	// job returns the job to store before the write.
	job func() job.Job
	// write performs one write through the public store method of the path.
	write func(t *testing.T, s *jobstore.Store, tx *fakeTx, id job.ID)
	// check reads the field that must keep the clock time.
	check func(t *testing.T, got *job.Job, clock time.Time)
}

// TestWritePathsKeepTheClockTime proves that the shift of the update time
// moves only the update time: the state change, the start of a phase and the
// finish of a phase keep the clock time when the stored update time of the
// row is ahead of the clock.
func TestWritePathsKeepTheClockTime(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	ahead := clock.Add(5 * time.Millisecond)
	unit := testUnit(t)

	stackUnit, err := identity.UnitObject("pulumi", testNamespace, "web/prod")
	if err != nil {
		t.Fatalf("stack: %v", err)
	}

	for name, tc := range map[string]clockCase{
		"applyIn keeps the clock in the state change time": {
			job: func() job.Job {
				j := testJob(unit, ahead)
				j.ID = "job-apply"

				return j
			},
			write: writeNeedApproval,
			check: checkStateChangedAt,
		},
		"applyIn keeps the clock in the start of a phase": {
			job: func() job.Job {
				// A stack: the fake transaction holds no claims of a workspace.
				return runningJob("job-start", stackUnit, ahead)
			},
			write: writeClaim,
			check: checkPhaseStartedAt,
		},
		"applyIn keeps the clock in the finish of a phase": {
			job: func() job.Job {
				return runningJob("job-finish", unit, ahead)
			},
			write: writePhaseDone,
			check: checkPhaseFinishedAt,
		},
		"closeAwaiting keeps the clock in the state change time": {
			job: func() job.Job {
				return awaitJob("job-await", unit, ahead)
			},
			write: func(t *testing.T, _ *jobstore.Store, tx *fakeTx, id job.ID) {
				t.Helper()

				writeAwait(t, tx, id, unit, clock)
			},
			check: checkStateChangedAt,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tx := newFakeTx(clock)
			s := jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention())

			j := tc.job()
			tx.put(t, &j)

			tc.write(t, s, tx, j.ID)
			got := readJob(t, s, j.ID)
			tc.check(t, &got, clock)
		})
	}
}

// TestCloseDropsAnEarlierNote closes a job whose row has a result before its close, for
// example from a backup that a person changed. The row must still decode.
func TestCloseDropsAnEarlierNote(t *testing.T) {
	t.Parallel()

	clock := time.UnixMilli(testClockMs).UTC()
	unit := testUnit(t)
	tx := newFakeTx(clock)

	j := awaitJob("job-note", unit, clock)
	j.Verification = job.VerificationVerified
	j.VerificationNote = &job.VerificationNote{Rule: job.RuleContent, Reason: ""}
	tx.put(t, &j)
	writeAwait(t, tx, j.ID, unit, clock)

	got := readJob(t, jobstore.New(fakeRunner{tx: tx}, idempotency.JobStartRetention()), j.ID)
	if got.Verification != job.VerificationPending || got.VerificationNote != nil {
		t.Fatalf("verification = %q, %+v; want pending with no note", got.Verification, got.VerificationNote)
	}
}
