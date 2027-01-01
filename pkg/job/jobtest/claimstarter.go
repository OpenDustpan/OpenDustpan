package jobtest

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
)

// claimStarterCases returns the case of the starter at the claim: a starter
// that got a classification after the start starts no more phases.
func claimStarterCases() []suiteCase {
	return []suiteCase{{"ClassifiedStarterGetsNoClaim", testClassifiedStarter}}
}

// The texts of the reasons of a refused claim.
const (
	classifiedReason = "has a classification as a service principal"
	noClassesReason  = "the server cannot check the classification"
)

func testClassifiedStarter(t *testing.T, h Harness) {
	t.Helper()

	if h.Classes == nil || h.Classify == nil {
		t.Fatal("the harness does not set Classes and Classify")
	}

	f := setUp(t, h)
	h.Claimer = starterClaimer(h, h.Classes)

	starterOfWaitingJob(t, h, f)
	starterOfRunningPhase(t, h, f)
	starterOfTakeover(t, h, f)
	starterBetweenReads(t, h, f)
	starterThatCannotBeRead(t, h, f)
	starterWithNoReader(t, h, f)
}

// starterClaimer returns a claimer with no gate that reads the starters from
// classes.
func starterClaimer(h Harness, classes starterClasses, opts ...job.ClaimerOption) *job.DurableClaimer {
	return job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, NoGates{}, append(opts, job.WithStarterClasses(classes))...)
}

// newStarter makes the person subject and returns its ID.
func newStarter(t *testing.T, h Harness, subject string) string {
	t.Helper()

	if err := h.Domain.CreatePrincipal(t.Context(), subject, identity.KindPerson); err != nil {
		t.Fatalf("create the starter %s: %v", subject, err)
	}

	id, err := h.Domain.IDOf(t.Context(), subject)
	if err != nil || id == "" {
		t.Fatalf("ID of the starter %s = %q, %v", subject, id, err)
	}

	return id
}

// startedPlan stores a plan job of two steps of a new person subject on its own
// unit, and dispatches its phase.
func startedPlan(t *testing.T, h Harness, f fixture, subject string) job.Job {
	t.Helper()

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "unit-of-"+subject)
	if err != nil {
		t.Fatalf("create the unit of %s: %v", subject, err)
	}

	j := newJob(unit, job.OperationPlan, "")
	j.StartedBy, j.StartedByID = subject, newStarter(t, h, subject)
	first := j.Spec.Steps[0]
	first.Name = stepPrepare
	j.Spec.Steps = []job.Step{first, j.Spec.Steps[0]}

	return create(t, h, fixture{fence: f.fence, unit: unit}, j, dispatchOf(j))
}

// starterOfWaitingJob classifies the starter of a job that waits for an
// approval. Another person approves it later. No runner gets the apply phase,
// and the job fails with a record that names the classification.
func starterOfWaitingJob(t *testing.T, h Harness, f fixture) {
	t.Helper()

	gates := standardApprovalGates()
	gates[0].Approvals = 1

	starter := newStarter(t, h, "al")
	j := waitingForStarter(t, h, f, approvalSpec{op: job.OperationApply, key: "", gates: gates}, starter)
	h.Classify(t, starter)

	approved := apply(t, h, f, verdict(&j, "cy", job.VerdictApprove, job.EventApproved))
	sent := apply(t, h, f, dispatch(&approved))

	wantStarterRefused(t, h, f, &sent, classifiedReason)
}

// wantStarterRefused claims the dispatched phase of j with the claimer of h, and
// wants no
// phase, a failed job with reason and one denied entry.
func wantStarterRefused(t *testing.T, h Harness, f fixture, j *job.Job, reason string) {
	t.Helper()

	a, err := h.Claimer.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(j)))
	if !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim = %s, %v; want durable.ErrNoWork", a.Job.ID, err)
	}

	got := jobOf(t, h, j.ID)
	phase := got.Phases[j.Current]

	if got.State != job.StateFailed || !strings.Contains(got.Reason, reason) || phase.Claims != 0 {
		t.Fatalf("job = %s, reason %q, %d claims; want failed with no claim and a reason with %q",
			got.State, got.Reason, phase.Claims, reason)
	}

	op, err := h.Durable.Get(t.Context(), durable.ID(phase.Operation))
	if err != nil || op.State != durable.StateFailed {
		t.Fatalf("operation = %s, %v; want failed", op.State, err)
	}

	checkDeniedEntry(t, h, f, &got, "the refused starter")
}

// starterOfRunningPhase classifies the starter of a phase that runs. The second
// step still gets its token, the claim renews, and the phase ends.
func starterOfRunningPhase(t *testing.T, h Harness, f fixture) {
	t.Helper()

	j := startedPlan(t, h, f, "bo")

	a, err := h.Claimer.Claim(t.Context(), request(runnerOne, time.Minute, runnerKind(&j)))
	if err != nil {
		t.Fatalf("Claim of a person = %v", err)
	}

	issueStepToken(t, h, &a)
	record(t, h, &a, ended(&a, stepPrepare))
	h.Classify(t, j.StartedByID)
	issueStepToken(t, h, &a)

	if a.Claim, err = h.Claimer.Renew(t.Context(), a.Claim, time.Minute); err != nil {
		t.Fatalf("Renew after the classification = %v", err)
	}

	endSteps(t, h, &a)

	err = h.Claimer.Finish(
		t.Context(),
		a.Claim,
		job.Outcome{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil},
	)
	if err != nil {
		t.Fatalf("Finish after the classification = %v", err)
	}

	assertState(t, h, j.ID, job.StateSucceeded)
}

// issueStepToken issues the job token of a step of the phase of a.
func issueStepToken(t *testing.T, h Harness, a *job.Assignment) {
	t.Helper()

	if h.Tokens == nil {
		return
	}

	j := jobOf(t, h, a.Job.ID)
	secret, err := jobtoken.NewService(h.Tokens, time.Now).Issue(t.Context(), &jobtoken.IssueRequest{
		StarterID: j.StartedByID, StarterSubject: j.StartedBy, Job: j, Claim: a.Claim.Claim,
		ExpiresAt: time.Now().Add(time.Minute), Fence: a.Claim.Fence, Entry: entry(j.Spec.Unit, job.ActionRunnerClaim),
	})
	if err != nil || secret.Reveal() == "" {
		t.Fatalf("token of a step = %v, want a token", err)
	}
}

// starterOfTakeover classifies the starter of a phase whose runner went away.
// The takeover goes on with the phase.
func starterOfTakeover(t *testing.T, h Harness, f fixture) {
	t.Helper()

	j := startedPlan(t, h, f, "kai")

	a, err := h.Claimer.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))
	if err != nil {
		t.Fatalf("Claim of a person = %v", err)
	}

	h.Classify(t, j.StartedByID)
	lapse(t, h, &a)

	next, err := claimAgain(t, h, runnerTwo, runnerKind(&j))
	if err != nil || next.Job.ID != j.ID {
		t.Fatalf("takeover = %s, %v; want the phase of job %s", next.Job.ID, err, j.ID)
	}

	endSteps(t, h, &next)

	err = h.Claimer.Finish(
		t.Context(),
		next.Claim,
		job.Outcome{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil},
	)
	if err != nil {
		t.Fatalf("Finish of the takeover = %v", err)
	}
}

// failingClasses is a starterClasses that answers err.
type failingClasses struct{ err error }

func (c failingClasses) IsClassified(context.Context, string) (bool, error) { return true, c.err }

// staleClasses is a starterClasses that knows no classification, as a read
// before the classification.
type staleClasses struct{}

func (staleClasses) IsClassified(context.Context, string) (bool, error) { return false, nil }

// starterBetweenReads proves the layer of the store alone: the claimer reads no
// classification, and the transaction of the claim finds one. The job gets the
// same record as a refusal of the claimer. A takeover of a running phase is not
// refused.
func starterBetweenReads(t *testing.T, h Harness, f fixture) {
	t.Helper()

	h.Claimer = starterClaimer(h, staleClasses{})
	j := startedPlan(t, h, f, "gus")
	h.Classify(t, j.StartedByID)
	wantStarterRefused(t, h, f, &j, classifiedReason)
}

// noServerStore is an audit.ServerStore that takes no entry: the counter of the
// case writes none.
type noServerStore struct{ audit.ServerStore }

// starterThatCannotBeRead proves that the claim gives the phase back when the
// classification cannot be read, that the error shows no detail of the cause,
// and that a later claim takes the phase.
func starterThatCannotBeRead(t *testing.T, h Harness, f fixture) {
	t.Helper()

	j := startedPlan(t, h, f, "nia")
	logs := &rawLog{mu: sync.Mutex{}, values: nil}

	var codes []string

	count := func(code, id string, _ func(code, id string, count int) bool) { codes = append(codes, code+" "+id) }
	c := starterClaimer(h, failingClasses{err: errGateStoreLines}, job.WithClaimerLogger(slog.New(logs)),
		job.WithGiveBackAudit(noServerStore{ServerStore: nil}, count, func(func(code, id string, count int) bool) {}))

	a, err := c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))
	if err == nil || errors.Is(err, durable.ErrNoWork) || a.Job.ID != "" || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("Claim = %s, %v; want an error with no detail and no phase", a.Job.ID, err)
	}

	logs.check(t, string(j.ID))

	if want := []string{"starter-unread " + string(j.ID)}; !slices.Equal(codes, want) {
		t.Fatalf("codes of the give-back = %q, want %q", codes, want)
	}

	if got := jobOf(t, h, j.ID); got.State != job.StateDispatched || got.Phases[0].Claims != 0 {
		t.Fatalf("job = %s, %d claims; want dispatched and no claim", got.State, got.Phases[0].Claims)
	}

	a, err = starterClaimer(h, h.Classes).Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))
	if err != nil || a.Job.ID != j.ID {
		t.Fatalf("Claim after the store recovers = %s, %v; want job %s", a.Job.ID, err, j.ID)
	}
}

// starterWithNoReader proves that a claimer with no reader of the
// classifications refuses a job that has a starter, and runs one that has none.
func starterWithNoReader(t *testing.T, h Harness, f fixture) {
	t.Helper()

	h.Claimer = starterClaimer(h, nil)
	j := startedPlan(t, h, f, "flo")
	wantStarterRefused(t, h, f, &j, noClassesReason)

	none := dispatched(t, h, f, plannedJob{unit: "unit-of-none", op: job.OperationPlan, steps: nil})

	a, err := h.Claimer.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&none)))
	if err != nil || a.Job.ID != none.ID {
		t.Fatalf("Claim of a job with no starter ID = %s, %v; want job %s", a.Job.ID, err, none.ID)
	}
}
