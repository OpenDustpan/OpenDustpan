package job_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/unitsettingssvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

var errSettingsDown = errors.New("settings: connection to 10.0.0.5 refused")

const testProfileID = "prf-0000000000000000000000000000000a"

// fixedExecution is a resolver with one answer.
type fixedExecution struct {
	steps    []job.Step
	evidence job.Execution
	err      error
	calls    int
}

func (f *fixedExecution) Resolve(context.Context, *job.Spec) ([]job.Step, job.Execution, error) {
	f.calls++

	return f.steps, f.evidence, f.err
}

func blockSteps() []job.Step {
	return []job.Step{{
		Name: "mine", Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{"tofu", "plan"}, Env: nil, Dir: "",
		Timeout: 0, AllowFailure: false, ChangesResources: false, Outputs: nil,
	}}
}

func fromProfile(t *testing.T, steps []job.Step) *fixedExecution {
	t.Helper()

	origin := job.ProfileOrigin(testProfileID, 3, "sha256:"+strings.Repeat("ab", 32))

	e, err := job.NewExecution(origin, map[job.PhaseKind]time.Duration{job.PhasePlan: time.Hour}, origin)
	if err != nil {
		t.Fatal(err)
	}

	return &fixedExecution{steps: steps, evidence: e, err: nil, calls: 0}
}

// failedExecution is a resolver whose answer is err.
func failedExecution(err error) *fixedExecution {
	var f fixedExecution

	f.err = err

	return &f
}

func refusedExecution() *job.ExecutionRefusedError {
	return &job.ExecutionRefusedError{
		Reason: job.ExecutionSourceMissing, Source: job.SourceProfile, Version: "3",
		Detail: "the profile of the execution settings does not exist",
	}
}

// executionRig is a rig whose service resolves with x.
func executionRig(t *testing.T, x *fixedExecution) *rig {
	t.Helper()

	r := newRig(t)
	r.rebuild(t, func(cfg *job.ServiceConfig) { cfg.Execution = x })

	return r
}

// TestStartFixesTheExecution starts a job. It has the steps, the limit and the evidence
// of the resolver.
func TestStartFixesTheExecution(t *testing.T) {
	t.Parallel()

	r := executionRig(t, fromProfile(t, blockSteps()))

	j, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
	if err != nil {
		t.Fatal(err)
	}

	x := j.Spec.Execution()
	if len(j.Spec.Steps) != 1 || j.Spec.Steps[0].Name != "mine" || x.StepsOrigin().Revision != 3 ||
		x.Timeout(job.PhasePlan) != time.Hour {
		t.Errorf("job = %+v with %+v", j.Spec.Steps, x)
	}
}

// TestStartKeepsTheDefaultSteps resolves to evidence with no steps, as a block with only
// time limits does.
func TestStartKeepsTheDefaultSteps(t *testing.T) {
	t.Parallel()

	r := executionRig(t, fromProfile(t, nil))

	j, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
	if err != nil {
		t.Fatal(err)
	}

	plain := newRig(t)

	want, err := plain.svc.Start(t.Context(), actorOf("ada"), plain.plan(""))
	if err != nil || len(j.Spec.Steps) != len(want.Spec.Steps) {
		t.Errorf("steps = %+v, want the steps of the planner %+v, %v", j.Spec.Steps, want.Spec.Steps, err)
	}
}

// TestStartChecksTheStepsOfTheResolver gives the service steps that no rule accepts, as if
// the resolver checked nothing.
func TestStartChecksTheStepsOfTheResolver(t *testing.T) {
	t.Parallel()

	bad := blockSteps()
	bad[0].Dir = "../outside"

	r := executionRig(t, fromProfile(t, bad))

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("")); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("Start = %v, want ErrInvalid", err)
	}

	if len(r.store.creates) != 0 {
		t.Errorf("Create calls = %d, want none", len(r.store.creates))
	}
}

// TestSettingsMissingDeniedAudit refuses a start for each reason. Nothing starts, and one
// denied entry names the source, the reason and the revision.
func TestSettingsMissingDeniedAudit(t *testing.T) {
	t.Parallel()

	for _, reason := range []string{
		job.ExecutionSourceMissing, job.ExecutionStoredSteps, job.ExecutionInvalid, job.ExecutionLimit,
		job.ExecutionImageUnsupported,
	} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()

			refused := refusedExecution()
			refused.Reason = reason

			r := executionRig(t, failedExecution(refused))

			_, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("key-1"))
			if !errors.Is(err, job.ErrExecutionRefused) {
				t.Fatalf("Start = %v, want the refusal", err)
			}

			if _, ok := errors.AsType[*job.DenialRecordedError](err); !ok {
				t.Errorf("Start = %v, want a DenialRecordedError", err)
			}

			checkDenial(t, r, "execution settings from profile: "+reason)

			if e := r.store.denials[0]; e.Version != "3" || e.Action != string(job.ActionUnitRunPlan) {
				t.Errorf("entry = %+v, want the revision and the start action", e)
			}

			if len(r.store.creates) != 0 {
				t.Errorf("Create calls = %d, want none", len(r.store.creates))
			}
		})
	}
}

// TestRefusedStartKeepsTheRefusalWithAnAuditFault refuses a start while the audit log does
// not take the entry. The start stays refused.
func TestRefusedStartKeepsTheRefusalWithAnAuditFault(t *testing.T) {
	t.Parallel()

	r := executionRig(t, failedExecution(refusedExecution()))
	r.store.denyErr = errDenyWrite

	_, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
	if !errors.Is(err, job.ErrExecutionRefused) || len(r.store.creates) != 0 {
		t.Errorf("Start = %v with %d creates, want the refusal and none", err, len(r.store.creates))
	}
}

// TestStartWithASettingsFault makes the settings store fail. Nothing starts, and no denied
// entry blames the caller.
func TestStartWithASettingsFault(t *testing.T) {
	t.Parallel()

	r := executionRig(t, failedExecution(errSettingsDown))

	_, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("key-1"))
	if !errors.Is(err, errSettingsDown) || errors.Is(err, job.ErrExecutionRefused) {
		t.Errorf("Start = %v, want the error of the store", err)
	}

	if len(r.store.creates) != 0 || len(r.store.denials) != 0 {
		t.Errorf("creates, denials = %d, %d, want none", len(r.store.creates), len(r.store.denials))
	}
}

// TestSettingsRetry starts a job, then the source goes away. The retry with the same key gets
// the first job. Another request does not.
func TestSettingsRetry(t *testing.T) {
	t.Parallel()

	x := fromProfile(t, blockSteps())
	r := executionRig(t, x)

	first, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("key-1"))
	if err != nil || !created {
		t.Fatalf("first start = %v, %v", created, err)
	}

	x.err = refusedExecution()

	again, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("key-1"))
	if err != nil || created || again.ID != first.ID {
		t.Errorf("retry = %s, %v, %v, want the job %s", again.ID, created, err, first.ID)
	}

	if x.calls != 1 || len(r.store.denials) != 0 {
		t.Errorf("the settings were read %d times with %d denied entries, want 1 and none: a retry reads no source",
			x.calls, len(r.store.denials))
	}

	other := r.plan("key-1")
	other.Reason = "another request"

	if _, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), other); !errors.Is(err, job.ErrKeyConflict) {
		t.Errorf("another request with the key = %v, want ErrKeyConflict", err)
	}
}

// TestSettingsRetryOfAnotherCaller proves that a key belongs to its subject: another caller
// with the same key gets the refusal of the source, and not the job.
func TestSettingsRetryOfAnotherCaller(t *testing.T) {
	t.Parallel()

	x := fromProfile(t, blockSteps())
	r := executionRig(t, x)

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("key-1")); err != nil {
		t.Fatal(err)
	}

	x.err = refusedExecution()

	if _, _, err := r.svc.StartOnce(t.Context(), actorOf("carol"), r.plan("key-1")); !errors.Is(
		err, job.ErrExecutionRefused,
	) {
		t.Errorf("the key of another caller = %v, want the refusal", err)
	}

	if len(r.store.denials) != 1 || r.store.denials[0].Subject != "carol" ||
		r.store.denials[0].Reason != "execution settings from profile: "+job.ExecutionSourceMissing {
		t.Errorf("denied entries = %+v, want one of carol with the reason", r.store.denials)
	}
}

// TestSettingsRetryNeedsTheAction retries as a caller who lost the start action. The answer
// is the denial, and neither the settings nor the first job is read.
func TestSettingsRetryNeedsTheAction(t *testing.T) {
	t.Parallel()

	x := fromProfile(t, blockSteps())
	r := executionRig(t, x)

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("key-1")); err != nil {
		t.Fatal(err)
	}

	calls := x.calls
	x.err = refusedExecution()
	r.authz.allow = map[string]bool{}

	_, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("key-1"))
	if !errors.Is(err, identity.ErrDenied) || errors.Is(err, job.ErrExecutionRefused) {
		t.Errorf("retry with no action = %v, want ErrDenied alone", err)
	}

	if x.calls != calls {
		t.Errorf("the settings were read %d times, want none", x.calls-calls)
	}
}

// TestSettingsRetryOfAnotherUnit retries after the unit was removed and made again with the
// same name. The new unit has another stable ID, so the key names another request.
func TestSettingsRetryOfAnotherUnit(t *testing.T) {
	t.Parallel()

	x := fromProfile(t, blockSteps())
	r := executionRig(t, x)

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("key-1")); err != nil {
		t.Fatal(err)
	}

	other := r.unit.WithUnitID("unt-made-again")

	r.rebuild(t, func(cfg *job.ServiceConfig) {
		cfg.Execution = x
		cfg.Units = svcUnits{unit: r.unit, err: nil, other: &other, byID: nil}
	})

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("key-1"))
	if !errors.Is(err, job.ErrKeyConflict) || j.ID != "" {
		t.Errorf("retry on another unit = %q, %v, want ErrKeyConflict and no job", j.ID, err)
	}
}

// TestSettingsRetryNeedsTheActionOfTheJob retries as a caller who holds only the start
// action of another executor. A request that names no executor passes the first check, so
// the actions of the first job decide.
func TestSettingsRetryNeedsTheActionOfTheJob(t *testing.T) {
	t.Parallel()

	x := fromProfile(t, blockSteps())
	r := executionRig(t, x)

	req := r.plan("key-1")
	req.Operation = job.OperationApply

	runs := string(job.ActionUnitRunApply) + " " + r.unit.String()
	writes := string(job.ActionUnitWriteBack) + " " + r.unit.String()
	r.authz.allow[runs], r.authz.allow[writes] = true, true

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), req); err != nil {
		t.Fatal(err)
	}

	delete(r.authz.allow, runs)

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
	if !errors.Is(err, identity.ErrDenied) || j.ID != "" {
		t.Errorf("retry = %q, %v, want ErrDenied and no job", j.ID, err)
	}

	if x.calls != 1 {
		t.Errorf("the settings were read %d times, want 1", x.calls)
	}
}

// TestSettingsRetryFault makes the read of the first job fail.
func TestSettingsRetryFault(t *testing.T) {
	t.Parallel()

	r := executionRig(t, failedExecution(refusedExecution()))
	r.store.keyErr = errSettingsDown

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("key-1")); !errors.Is(err, errSettingsDown) {
		t.Errorf("Start = %v, want the error of the store", err)
	}
}

// TestDriftCheckKeepsItsSteps starts a drift check on a unit whose settings a start
// refuses. The check has fixed steps, so it does not read the settings.
func TestDriftCheckKeepsItsSteps(t *testing.T) {
	t.Parallel()

	x := failedExecution(refusedExecution())
	r := executionRig(t, x)

	req := refreshRequest(r)
	req.Purpose = job.PurposeDriftCheck

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), req); err != nil {
		t.Errorf("drift check = %v, want a job", err)
	}

	if x.calls != 0 {
		t.Errorf("the settings were read %d times, want none", x.calls)
	}
}

type invalidDisplaySettings struct{}

func (invalidDisplaySettings) Get(context.Context, identity.Object) (unitsettings.Settings, error) {
	return unitsettings.Parse(
		[]byte(
			`{"steps":[{"name":"preview","role":"tool","phase":"plan","args":["pulumi","preview"],"outputs":[{"kind":"plan-display","standardOutput":true}]}]}`,
		),
	)
}

func TestStartRefusesStandardOutputOfASetting(t *testing.T) {
	t.Parallel()
	x, err := unitsettingssvc.NewExecution(invalidDisplaySettings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	r.rebuild(t, func(cfg *job.ServiceConfig) { cfg.Execution = x })
	_, err = r.svc.Start(t.Context(), actorOf("ada"), r.plan("key-1"))
	if !errors.Is(err, job.ErrExecutionRefused) || len(r.store.creates) != 0 {
		t.Fatalf("Start = %v, creates = %d", err, len(r.store.creates))
	}
	checkDenial(t, r, "execution settings from default: invalid")
}

func TestStartRefusesStandardOutputOfACustomStep(t *testing.T) {
	t.Parallel()
	steps := blockSteps()
	steps[0].Outputs = []job.Output{job.StandardOutput()}
	r := executionRig(t, fromProfile(t, steps))
	_, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("key-1"))
	if !errors.Is(err, job.ErrInvalid) || len(r.store.creates) != 0 {
		t.Fatalf("Start = %v, creates = %d", err, len(r.store.creates))
	}
	checkDenial(t, r, "execution settings from profile: invalid")
}
