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
	if err != nil || got != want {
		t.Fatalf("Winner = %+v, %v, want %+v", got, err, want)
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
	for _, order := range [][]failed.End{
		{a10, b20, a30}, {a10, a30, b20}, {b20, a10, a30}, {b20, a30, a10}, {a30, a10, b20}, {a30, b20, a10},
	} {
		check(t, want, order...)
		check(t, want, append(order, a10, a30)...)
	}
	u.ID, u.Status, u.EndedAt, u.Kind = "update-b", stack.StatusSucceeded, time.UnixMilli(30), stack.KindImport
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
	check(t, want, a, collision)
	check(t, want, collision, a)
	u.ID = "job-b"
	b := failed.FromUpdate(&s, &u)
	later := failed.Result{Change: failed.Change{ID: "job-b", Job: false}, EndMS: 30, Failed: true}
	check(t, later, b, a)
	check(t, later, a, b)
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
	j.ID, j.StateChangedAt = "job-a", time.Time{}
	reject(failed.FromJob(&j))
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
