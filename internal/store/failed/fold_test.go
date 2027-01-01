package failed_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/failed"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/stack"
)

func transition(t *testing.T, from job.State, event job.Event) job.State {
	t.Helper()
	state, err := job.Next(from, event)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func terminal(t *testing.T) job.Job {
	t.Helper()
	obj, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatal(err)
	}
	var j job.Job
	j.ID, j.NamespaceID = "job-a", "ns-a"
	j.Spec.Unit = obj.WithUnitID("stk-a")
	j.Spec.Operation = job.OperationApply
	j.State = transition(t, job.StateRunning, job.EventLastPhaseDone)
	j.StateChangedAt = time.UnixMilli(30)
	j.UpdatedAt = time.UnixMilli(99)
	return j
}

func update() (stack.Stack, stack.Update) {
	var s stack.Stack
	s.NamespaceID, s.ID = "ns-a", "stk-a"
	s.Ref = stack.Ref{Namespace: "acme", Project: "web", Stack: "prod"}
	var u stack.Update
	u.Ref, u.ID, u.JobID = s.Ref, "update-a", "job-a"
	u.Kind, u.Status, u.EndedAt = stack.KindUpdate, stack.StatusFailed, time.UnixMilli(10)
	return s, u
}

func check(t *testing.T, want failed.Result, ends ...failed.End) {
	t.Helper()
	got, err := failed.Winner("ns-a", "stk-a", ends...)
	if err != nil {
		t.Fatal(err)
	}
	if got.Change != want.Change {
		t.Errorf("Change = %+v, want %+v", got.Change, want.Change)
	}
	if got.EndMS != want.EndMS {
		t.Errorf("EndMS = %d, want %d", got.EndMS, want.EndMS)
	}
	if got.Failed != want.Failed {
		t.Errorf("Failed = %t, want %t", got.Failed, want.Failed)
	}
}

func checkOrders(t *testing.T, want failed.Result, ends ...failed.End) {
	t.Helper()
	var permute func(int)
	permute = func(start int) {
		t.Helper()
		if start == len(ends) {
			check(t, want, ends...)
			checkReplay(t, ends)
			return
		}
		for i := start; i < len(ends); i++ {
			ends[start], ends[i] = ends[i], ends[start]
			permute(start + 1)
			ends[start], ends[i] = ends[i], ends[start]
		}
	}
	permute(0)
	for _, replay := range ends {
		ends = append(ends, replay)
		permute(0)
		ends = ends[:len(ends)-1]
	}
}

func TestRetainedEnds(t *testing.T) {
	t.Parallel()
	j := terminal(t)
	s, u := update()
	a10 := failed.FromUpdate(&s, &u)
	check(t, failed.Result{Change: failed.Change{ID: "job-a", Job: true}, EndMS: 10, Failed: true}, a10)
	a30 := failed.FromJob(&j)
	j.ID, j.StateChangedAt = "job-b", time.UnixMilli(20)
	b20 := failed.FromJob(&j)
	want := failed.Result{Change: failed.Change{ID: "job-a", Job: true}, EndMS: 30, Failed: true}
	check(t, failed.Result{Change: failed.Change{ID: "job-b", Job: true}, EndMS: 20, Failed: false}, a10, b20)
	check(t, want, a10, b20, a30, a10, a30)
	j.ID, j.StateChangedAt = "job-c", time.UnixMilli(40)
	c40 := failed.FromJob(&j)
	clearWinner := failed.Result{Change: failed.Change{ID: "job-c", Job: true}, EndMS: 40, Failed: false}

	j.ID, j.StateChangedAt = "job-a", time.UnixMilli(30)
	j.State = transition(t, job.StateRunning, job.EventPhaseFailed)
	u.Status = stack.StatusSucceeded
	success10, failure30 := failed.FromUpdate(&s, &u), failed.FromJob(&j)
	j.StateChangedAt, u.EndedAt = time.UnixMilli(10), time.UnixMilli(30)
	failure10, success30 := failed.FromJob(&j), failed.FromUpdate(&s, &u)
	for _, pair := range [][2]failed.End{
		{a10, a30},
		{success10, failure30},
		{failure10, success30},
	} {
		checkOrders(t, want, pair[0], b20, pair[1])
		checkOrders(t, clearWinner, pair[0], b20, pair[1], c40)
	}

	u.ID, u.Kind = "update-b", stack.KindImport
	check(t, want, a10, b20, failed.FromUpdate(&s, &u))
}

func TestTies(t *testing.T) {
	t.Parallel()
	j := terminal(t)
	j.Spec.Operation = job.OperationDestroy
	s, u := update()
	u.JobID, u.ID, u.Kind = "", "job-a", stack.KindDestroy
	u.EndedAt = j.StateChangedAt.Add(time.Microsecond)
	a := failed.FromJob(&j)
	collision := failed.FromUpdate(&s, &u)
	want := failed.Result{Change: failed.Change{ID: "job-a", Job: true}, EndMS: 30, Failed: false}
	checkOrders(t, want, a, collision)
	u.ID = "job-b"
	b := failed.FromUpdate(&s, &u)
	later := failed.Result{Change: failed.Change{ID: "job-b", Job: false}, EndMS: 30, Failed: true}
	checkOrders(t, later, b, a)
	checkOrders(t, later, collision, b, a)

	// A linked failure at the same millisecond belongs to the job.
	u.JobID = "job-a"
	want.Failed = true
	checkOrders(t, want, a, failed.FromUpdate(&s, &u))
}

func TestCancelAndLoss(t *testing.T) {
	t.Parallel()
	var empty failed.Result
	j := terminal(t)
	j.State = transition(t, job.StateRunning, job.EventCancel)
	check(t, empty, failed.FromJob(&j))
	release, _ := job.AfterLostClaim([]job.Step{}, []job.StepRecord{}, job.EventRelease)
	canceled := transition(t, j.State, release)
	j.State = transition(t, j.State, job.EventPhaseFailed)
	want := failed.Result{Change: failed.Change{ID: "job-a", Job: true}, EndMS: 30, Failed: true}
	check(t, want, failed.FromJob(&j))
	j.State = canceled
	check(t, empty, failed.FromJob(&j))
	var step job.Step
	step.Name, step.ChangesResources = "apply", true
	var record job.StepRecord
	record.Name, record.StartedAt = step.Name, time.UnixMilli(5)
	event, _ := job.AfterLostClaim([]job.Step{step}, []job.StepRecord{record}, job.EventRelease)
	j.State = transition(t, job.StateRunning, event)
	check(t, want, failed.FromJob(&j))
}

func TestIgnored(t *testing.T) {
	t.Parallel()
	var empty failed.Result
	j := terminal(t)
	for _, state := range []job.State{job.StateRejected, job.StateExpired, job.StateRunning, job.StateQueued} {
		j.State = state
		check(t, empty, failed.FromJob(&j))
	}
	j.State = job.StateFailed
	for _, op := range []job.Operation{job.OperationPlan, job.OperationRefresh, "unknown"} {
		j.Spec.Operation = op
		check(t, empty, failed.FromJob(&j))
	}
	j.Spec.Operation, j.Spec.Purpose = job.OperationApply, job.PurposeDriftCheck
	check(t, empty, failed.FromJob(&j))
	s, u := update()
	for _, kind := range []stack.UpdateKind{stack.KindPreview, stack.KindRefresh, stack.KindRestore, stack.KindResourceImport, "unknown"} {
		u.Kind = kind
		check(t, empty, failed.FromUpdate(&s, &u))
	}
	u.Kind, u.DryRun = stack.KindUpdate, true
	check(t, empty, failed.FromUpdate(&s, &u))
	u.DryRun = false
	for _, status := range []stack.UpdateStatus{stack.StatusRunning, stack.StatusCanceled, stack.StatusNotStarted} {
		u.Status = status
		check(t, empty, failed.FromUpdate(&s, &u))
	}
}

// TestWriteBack delivers a commit whose update fails in CI. The server ends the
// job as succeeded after it, and this end must not hide the failure.
func TestWriteBack(t *testing.T) {
	t.Parallel()
	j := terminal(t)
	j.Spec.Executor = job.ExecutorWriteBack
	s, u := update()
	u.JobID = ""
	want := failed.Result{Change: failed.Change{ID: "update-a", Job: false}, EndMS: 10, Failed: true}
	for _, op := range []job.Operation{job.OperationApply, job.OperationDestroy} {
		j.Spec.Operation = op
		j.State = transition(t, job.StateAwaitingState, job.EventStateObserved)
		checkOrders(t, want, failed.FromUpdate(&s, &u), failed.FromJob(&j))
		j.State = transition(t, job.StateRunning, job.EventPhaseFailed)
		checkOrders(t, want, failed.FromUpdate(&s, &u), failed.FromJob(&j))
		var none failed.Result
		check(t, none, failed.FromJob(&j))
	}
	j.Spec.Executor = job.ExecutorRunner
	check(t, failed.Result{Change: failed.Change{ID: "job-a", Job: true}, EndMS: 30, Failed: true}, failed.FromJob(&j))
}

func damaged() failed.JobRow {
	return failed.JobRow{
		Namespace: "ns-a", Unit: "stk-a", ID: "job-a", State: job.StateFailed, StateChangedAt: time.UnixMilli(30),
	}
}

func TestDamagedEvidence(t *testing.T) {
	t.Parallel()
	var none failed.Result
	row := damaged()
	jobA := failed.Change{ID: "job-a", Job: true}
	check(t, failed.Result{Change: jobA, EndMS: 30, Failed: true}, failed.FromDamagedJob(&row))
	s, u := update()
	u.Status, u.EndedAt = stack.StatusSucceeded, time.UnixMilli(20)
	unproven := failed.FromUnprovenUpdate(&s, &u)
	check(t, failed.Result{Change: jobA, EndMS: 20, Failed: true}, unproven)
	// The columns move the end of the damaged job past the success of another job.
	b := terminal(t)
	b.ID, b.StateChangedAt = "job-b", time.UnixMilli(25)
	checkOrders(t, failed.Result{Change: jobA, EndMS: 30, Failed: true},
		unproven, failed.FromJob(&b), failed.FromDamagedJob(&row))
	for _, state := range []job.State{job.StateSucceeded, job.StateCanceled, job.StateRunning, "unknown"} {
		row.State = state
		check(t, none, failed.FromDamagedJob(&row))
	}
	u.DryRun = true
	check(t, none, failed.FromUnprovenUpdate(&s, &u))
	if err := failed.FromUnprovenUpdate(&s, &u).Check("ns-a", "stk-a"); err != nil {
		t.Errorf("an ignored end is refused: %v", err)
	}
}

// TestMergeEqualsRebuild takes the ends in each order. After each one, the
// stored winner merged with the changed identity must equal the rebuild of all.
func TestMergeEqualsRebuild(t *testing.T) {
	t.Parallel()
	var ends []failed.End
	add := func(id string, ms int64, state job.State) {
		j := terminal(t)
		j.ID, j.StateChangedAt, j.State = job.ID(id), time.UnixMilli(ms), state
		ends = append(ends, failed.FromJob(&j))
	}
	add("job-a", 10, job.StateFailed)
	add("job-b", 20, job.StateSucceeded)
	add("job-a", 30, job.StateSucceeded)
	add("job-c", 30, job.StateFailed)
	add("job-b", 30, job.StateFailed)
	add("job-d", 5, job.StateFailed)
	var permute func(int)
	permute = func(start int) {
		if start == len(ends) {
			checkReplay(t, ends)
			return
		}
		for i := start; i < len(ends); i++ {
			ends[start], ends[i] = ends[i], ends[start]
			permute(start + 1)
			ends[start], ends[i] = ends[i], ends[start]
		}
	}
	permute(0)
}

func TestMergeKeepsKnownFailure(t *testing.T) {
	t.Parallel()
	a := failed.Change{ID: "job-a", Job: true}
	stored := failed.Result{Change: a, EndMS: 30, Failed: true}
	if got := failed.Merge(stored, failed.Result{Change: a, EndMS: 20, Failed: false}); got != stored {
		t.Errorf("less evidence changed the stored failure to %+v", got)
	}
	var none failed.Result
	if got := failed.Merge(stored, none); got != stored {
		t.Errorf("no end changed the stored winner to %+v", got)
	}
}

func TestInvalidTarget(t *testing.T) {
	t.Parallel()
	var empty failed.Result
	if got, err := failed.Winner("canary", "stk-a"); !errors.Is(err, failed.ErrEvidence) || got != empty {
		t.Fatal("accepted malformed namespace")
	}
	if got, err := failed.Winner("ns-a", "bad/canary"); !errors.Is(err, failed.ErrEvidence) || got != empty {
		t.Fatal("accepted malformed unit")
	}
}

func TestInvalidEvidence(t *testing.T) {
	t.Parallel()
	var empty failed.Result
	j := terminal(t)
	valid := failed.FromJob(&j)
	reject := func(end failed.End) {
		t.Helper()
		got, err := failed.Winner("ns-a", "stk-a", valid, end)
		if !errors.Is(err, failed.ErrEvidence) || err.Error() != failed.ErrEvidence.Error() || got != empty {
			t.Fatal("expected only the fixed evidence error")
		}
	}
	j.NamespaceID = "ns-b"
	reject(failed.FromJob(&j))
	j.NamespaceID, j.Spec.Unit = "ns-a", j.Spec.Unit.WithUnitID("stk-b")
	reject(failed.FromJob(&j))
	j = terminal(t)
	j.ID = "canary"
	reject(failed.FromJob(&j))
	j.ID = "job-a"
	for _, at := range []time.Time{{}, time.UnixMilli(0), time.UnixMilli(-5)} {
		j.StateChangedAt = at
		reject(failed.FromJob(&j))
	}
	row := damaged()
	row.ID = "canary"
	reject(failed.FromDamagedJob(&row))
	row = damaged()
	row.Namespace = "ns-b"
	reject(failed.FromDamagedJob(&row))
	row = damaged()
	row.Unit = "stk-b"
	reject(failed.FromDamagedJob(&row))
	row = damaged()
	row.StateChangedAt = time.UnixMilli(0)
	reject(failed.FromDamagedJob(&row))
	s, u := update()
	s.NamespaceID = "ns-b"
	reject(failed.FromUpdate(&s, &u))
	s.NamespaceID, s.ID = "ns-a", "stk-b"
	reject(failed.FromUpdate(&s, &u))
	s, u = update()
	u.Ref.Stack = "other"
	reject(failed.FromUpdate(&s, &u))
	u.Ref, u.JobID = s.Ref, "canary"
	reject(failed.FromUpdate(&s, &u))
	u.JobID, u.ID = "job-a", "bad/canary"
	reject(failed.FromUpdate(&s, &u))
	u.ID, u.EndedAt = "update-a", time.Time{}
	reject(failed.FromUpdate(&s, &u))
}

// checkReplay compares a streaming rebuild with the writer that rereads
// only the changed identity and with a fresh rebuild of each prefix.
func checkReplay(t *testing.T, ends []failed.End) {
	t.Helper()
	fold, err := failed.NewFold("ns-a", "stk-a")
	if err != nil {
		t.Fatal(err)
	}
	var stored failed.Result
	rows := make(map[failed.Change][]failed.End)
	for i, end := range ends {
		got, err := fold.Add(end)
		if err != nil {
			t.Fatal(err)
		}
		single, err := failed.Winner("ns-a", "stk-a", end)
		if err != nil {
			t.Fatal(err)
		}
		key := single.Change
		rows[key] = append(rows[key], end)
		changed, err := failed.Winner("ns-a", "stk-a", rows[key]...)
		if err != nil {
			t.Fatal(err)
		}
		stored = failed.Merge(stored, changed)
		check(t, got, ends[:i+1]...)
		if stored != got {
			t.Fatalf("end %d (%+v): stored %+v, rebuild %+v", i+1, single, stored, got)
		}
	}
}

func TestWinnerAloneLosesFailure(t *testing.T) {
	t.Parallel()
	j := terminal(t)
	s, u := update()
	first, last := failed.FromUpdate(&s, &u), failed.FromJob(&j)
	j.ID, j.StateChangedAt = "job-b", time.UnixMilli(20)
	middle := failed.FromJob(&j)
	var stored failed.Result
	for _, end := range []failed.End{first, middle, last} {
		single, err := failed.Winner("ns-a", "stk-a", end)
		if err != nil {
			t.Fatal(err)
		}
		stored = failed.Merge(stored, single)
	}
	if stored.Failed {
		t.Fatal("expected the winner alone to lose the first failure")
	}
	stored.Failed = true
	check(t, stored, first, middle, last)
}

func TestFoldRejectsForeignEnd(t *testing.T) {
	t.Parallel()
	j := terminal(t)
	var ignored failed.End
	var zero failed.Fold
	if _, err := zero.Add(ignored); !errors.Is(err, failed.ErrEvidence) {
		t.Fatal("accepted an end without a bound unit")
	}
	fold, err := failed.NewFold("ns-a", "stk-a")
	if err != nil {
		t.Fatal(err)
	}
	want, err := fold.Add(failed.FromJob(&j))
	if err != nil {
		t.Fatal(err)
	}
	j.NamespaceID, j.State = "ns-b", job.StateFailed
	var empty failed.Result
	if got, err := fold.Add(failed.FromJob(&j)); !errors.Is(err, failed.ErrEvidence) || got != empty {
		t.Fatal("accepted foreign end or returned a partial result")
	}
	if got, err := fold.Add(ignored); err != nil || got != want {
		t.Fatalf("after refusal: got %+v, %v, want %+v", got, err, want)
	}
}
