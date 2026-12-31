//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package runnerapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestApplySessionClaimRuleByTool proves the session layer of the apply claim
// rule: the session of the apply phase of a Pulumi stack needs no claim, and
// the session of an apply of any other tool is refused when the server cannot
// find an accepted claim. These servers have no claim registry.
func TestApplySessionClaimRuleByTool(t *testing.T) {
	t.Parallel()

	cases := []struct {
		tool   string
		status int
	}{
		{"pulumi", http.StatusOK},
		{"opentofu", http.StatusConflict},
		{"terraform", http.StatusConflict},
		{"Pulumi", http.StatusConflict},
	}

	for _, b := range wiringBackends() {
		for _, tc := range cases {
			t.Run(b.name+"/"+tc.tool, func(t *testing.T) {
				t.Parallel()

				s := newPlanEnvOf(t, b, 1, storedPlan(), tc.tool)

				status, body := s.sendExchange(s.newExchange(s.runner.handoff(s.work.Operation)))
				if status != tc.status {
					t.Fatalf("session of the apply of a %s unit = %d %s, want %d", tc.tool, status, body, tc.status)
				}

				if tc.status == http.StatusConflict && !strings.Contains(string(body), protocol.ErrorClaimRequired) {
					t.Fatalf("refused session of a %s unit = %s, want the code %s",
						tc.tool, body, protocol.ErrorClaimRequired)
				}
			})
		}
	}
}

// toolJobs is a job reader with one job, whose apply phase belongs to a unit
// of the tool tool.
type toolJobs struct {
	tool string
}

func (f toolJobs) Get(_ context.Context, id job.ID) (job.Job, error) {
	unit, err := identity.UnitObject(f.tool, "acme", "network")
	if err != nil {
		return job.Job{}, fmt.Errorf("unit: %w", err)
	}

	var (
		j     job.Job
		apply job.Phase
	)

	apply.Kind, apply.Operation = job.PhaseApply, string(id)
	j.ID, j.Spec.Unit, j.Phases = id, unit, []job.Phase{apply}

	return j, nil
}

// plannedJobs is a job reader whose jobs stored the plan that the plan reader
// of the claims world gives for them.
type plannedJobs struct {
	job.Store
}

func (f plannedJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	j, err := f.Store.Get(ctx, id)
	if err != nil {
		return job.Job{}, fmt.Errorf("read the job: %w", err)
	}

	var plan job.PlanRef

	plan.ID = claimplantest.ManagedID(string(id))
	j.Phases[0].Plan = &plan

	return j, nil
}

// missingJobs is a job reader that has no job.
type missingJobs struct{}

func (missingJobs) Get(context.Context, job.ID) (job.Job, error) { return job.Job{}, job.ErrNotFound }

// TestApplyClaimGateRuleByTool proves the job layer of the apply claim rule:
// the gate allows the apply of a Pulumi stack with no claim, and denies the
// apply of an OpenTofu workspace with no claim registry, of an unknown tool
// and of a job that it cannot read.
func TestApplyClaimGateRuleByTool(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		jobs runnerapi.JobReader
		want error
	}{
		{"pulumi", toolJobs{tool: "pulumi"}, nil},
		{"opentofu with no claim registry", toolJobs{tool: "opentofu"}, job.ErrApplyClaimRequired},
		{"an unknown tool", toolJobs{tool: "terraform"}, job.ErrApplyClaimRequired},
		{"a tool name in another case", toolJobs{tool: "Pulumi"}, job.ErrApplyClaimRequired},
		{"a job that does not exist", missingJobs{}, job.ErrNotFound},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gate := runnerapi.NewApplyClaimGate(tc.jobs, nil, nil, time.Now)

			var pc job.PhaseClaim

			pc.Job = "job-1"

			err := gate.ApplyClaimHeld(t.Context(), pc)
			if tc.want == nil && err != nil {
				t.Fatalf("ApplyClaimHeld = %v, want nil", err)
			}

			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("ApplyClaimHeld = %v, want %v", err, tc.want)
			}
		})
	}
}

// errClaimStoreDown is the error of a claim store that does not answer.
var errClaimStoreDown = errors.New("the claim store does not answer")

// downClaims is a claim store whose list fails.
type downClaims struct {
	workspace.ClaimStore
}

// ListClaims implements workspace.ClaimStore.
func (downClaims) ListClaims(context.Context, workspace.ID) ([]workspace.Claim, error) {
	return nil, errClaimStoreDown
}

// TestApplyClaimGateOverRealRegistry proves the job-layer gate of the server
// over a real claim registry: an accepted claim gives nil, a refused claim and
// no claim give job.ErrApplyClaimRequired, a job of a tool with no claim rule
// is denied, and a registry error gives that error and never nil.
func TestApplyClaimGateOverRealRegistry(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	w.registerClaim(t, "job-1", "aws_instance.a")
	w.refuseOverlap(t, "aws_instance.a")

	pc := livePhaseClaim("job-1")
	ops := liveOps(pc)
	gate := runnerapi.NewApplyClaimGate(plannedJobs{w.env.store.jobs}, ops, w.registry, time.Now)

	if err := gate.ApplyClaimHeld(t.Context(), pc); err != nil {
		t.Fatalf("gate for an accepted claim = %v, want nil", err)
	}

	for jobID, why := range map[job.ID]string{"job-2": "a refused claim", "job-3": "no claim"} {
		pc.Job = jobID

		err := gate.ApplyClaimHeld(t.Context(), pc)
		if !errors.Is(err, job.ErrApplyClaimRequired) {
			t.Fatalf("gate for %s = %v, want ErrApplyClaimRequired", why, err)
		}
	}

	pc.Job = "job-2"

	denial, ok := errors.AsType[*job.ApplyDenialError](gate.ApplyClaimHeld(t.Context(), pc))
	if !ok || denial.Code != job.ApplyDenialOverlap || denial.ClaimState != "refused" || denial.Blocker == "" {
		t.Fatalf("gate for a refused claim = %+v, want the code claim-overlap with the blocker", denial)
	}

	broken, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: w.spaces,
		Versions:   &testClaimVersions{versions: nil},
		Deleted:    w.deleted,
		Store: downClaims{
			ClaimStore: w.store,
		},
		Manual:        nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: nil,
		Now:           nil,
		Lease:         0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	pc.Job = "job-1"

	got := runnerapi.NewApplyClaimGate(plannedJobs{w.env.store.jobs}, ops, broken, time.Now).
		ApplyClaimHeld(t.Context(), pc)
	if !errors.Is(got, errClaimStoreDown) {
		t.Fatalf("gate over a registry that fails = %v, want the error of the store, never nil", got)
	}

	none := runnerapi.NewApplyClaimGate(plannedJobs{w.env.store.jobs}, ops, nil, time.Now).
		ApplyClaimHeld(t.Context(), pc)
	if !errors.Is(none, job.ErrApplyClaimRequired) {
		t.Fatalf("gate with no registry = %v, want ErrApplyClaimRequired", none)
	}
}

// leaseOps is an operation reader with one operation, or the error err.
type leaseOps struct {
	op  durable.Operation
	err error
}

func (f leaseOps) Get(context.Context, durable.ID) (durable.Operation, error) { return f.op, f.err }

// liveOps returns an operation reader whose operation runs under the live
// claim of pc.
func liveOps(pc job.PhaseClaim) leaseOps {
	var op durable.Operation

	op.ID, op.State, op.Claim = pc.Claim.Operation, durable.StateRunning, pc.Claim

	return leaseOps{op: op, err: nil}
}

// livePhaseClaim returns the phase claim of jobID with a live lease.
func livePhaseClaim(jobID job.ID) job.PhaseClaim {
	var pc job.PhaseClaim

	pc.Job = jobID
	pc.Claim = durable.Claim{
		Operation: durable.ID("op-" + string(jobID)), Owner: "builder-1", Token: 3,
		ExpiresAt: time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC),
	}

	return pc
}

// applyJobStore is a job store that holds one OpenTofu job with a plan phase
// and an apply phase. The embedded interface is nil: any call but Get panics.
type applyJobStore struct {
	job.Store

	j job.Job
}

func (s *applyJobStore) Get(context.Context, job.ID) (job.Job, error) { return s.j, nil }

// applyJobOf returns the job jobID of unit with a plan phase and an apply phase.
func applyJobOf(jobID job.ID, unit identity.Object) job.Job {
	var j job.Job

	j.ID, j.Spec.Unit = jobID, unit
	j.Phases = make([]job.Phase, 2)
	j.Phases[0].Kind, j.Phases[1].Kind = job.PhasePlan, job.PhaseApply

	return j
}

// TestApplyClaimGateDeniesLostLease proves that the job-layer gate denies the
// apply of a job with an accepted claim when the runner lost its lease: the
// claim of a job holds no lease of its own, so the gate reads the operation of
// the phase claim. A store that does not answer gives its error, never nil.
// Each case isolates one check: "a phase claim that expired" has a live stored
// operation claim, so only the expiry of the phase claim denies, and "an
// operation that ended" keeps its token and a live expiry, so only the
// operation state denies. Each denial also writes one denial entry when the
// claimer ends the apply phase through the gate.
func TestApplyClaimGateDeniesLostLease(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	w.registerClaim(t, "job-1", "aws_instance.a")

	live := livePhaseClaim("job-1")
	live.Phase, live.Fence = 1, namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	expired := live
	expired.Claim.ExpiresAt = time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)

	taken := liveOps(live)
	taken.op.Claim.Token = live.Claim.Token + 1

	ended := liveOps(live)
	ended.op.State = durable.StateSucceeded

	expiredInStore := liveOps(live)
	expiredInStore.op.Claim.ExpiresAt = time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)

	var noOp durable.Operation

	missing := leaseOps{op: noOp, err: durable.ErrNotFound}
	down := leaseOps{op: noOp, err: errClaimStoreDown}

	cases := []struct {
		name string
		ops  runnerapi.OperationReader
		pc   job.PhaseClaim
		want error
	}{
		{"a live lease", liveOps(live), live, nil},
		{"a lease that expired in the store", expiredInStore, live, job.ErrApplyClaimRequired},
		{"a phase claim that expired", liveOps(live), expired, job.ErrApplyClaimRequired},
		{"a takeover by another claim", taken, live, job.ErrApplyClaimRequired},
		{"an operation that ended", ended, live, job.ErrApplyClaimRequired},
		{"an operation that does not exist", missing, live, job.ErrApplyClaimRequired},
		{"a store that does not answer", down, live, errClaimStoreDown},
		{"no operation reader", nil, live, job.ErrApplyClaimRequired},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gate := runnerapi.NewApplyClaimGate(plannedJobs{w.env.store.jobs}, tc.ops, w.registry, time.Now)

			err := gate.ApplyClaimHeld(t.Context(), tc.pc)
			if tc.want == nil && err != nil {
				t.Fatalf("ApplyClaimHeld = %v, want nil", err)
			}

			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("ApplyClaimHeld = %v, want %v", err, tc.want)
			}

			if !errors.Is(tc.want, job.ErrApplyClaimRequired) {
				return
			}

			wantDenialEntryOnFinish(t, w, gate, tc.pc)
		})
	}
}

// wantDenialEntryOnFinish ends the apply phase pc through a claimer that holds
// gate, and fails the test unless the end is denied and the audit log holds
// one denial entry.
func wantDenialEntryOnFinish(t *testing.T, w *claimWorld, gate job.ApplyClaimGate, pc job.PhaseClaim) {
	t.Helper()

	log := newTestAudit()

	claimer, err := job.NewApplyClaimer(job.ApplyClaimerConfig{
		Jobs: &applyJobStore{Store: nil, j: applyJobOf("job-1", w.unit)}, Operations: nil, Namespaces: nil,
		Gates: jobtest.NoGates{}, Gate: gate, Denials: log,
	})
	if err != nil {
		t.Fatalf("NewApplyClaimer: %v", err)
	}

	finishErr := claimer.Finish(
		t.Context(),
		pc,
		job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil},
	)
	if !errors.Is(finishErr, job.ErrApplyClaimRequired) {
		t.Fatalf("Finish = %v, want ErrApplyClaimRequired", finishErr)
	}

	if got := deniedEntries(t, log, string(job.ActionRunnerClaim)); len(got) != 1 {
		t.Fatalf("denial entries = %d, want 1", len(got))
	}
}

// TestApplyDeniedWhenBothLayersFail proves that each layer denies an apply
// with no accepted claim on its own. The session layer runs with a job layer
// that allows every apply (the fake recorder has no gate), and the job-layer
// gate runs with no session layer in front of it.
func TestApplyDeniedWhenBothLayersFail(t *testing.T) {
	t.Parallel()

	t.Run("session layer alone", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})
		s := newApplyEnv(t, w, "job-3")

		wantApplyDenied(t, s, protocol.ErrorClaimRequired)
	})

	t.Run("job layer alone", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})
		pc := livePhaseClaim("job-3")
		gate := runnerapi.NewApplyClaimGate(plannedJobs{w.env.store.jobs}, liveOps(pc), w.registry, time.Now)

		if err := gate.ApplyClaimHeld(t.Context(), pc); !errors.Is(err, job.ErrApplyClaimRequired) {
			t.Fatalf("gate = %v, want ErrApplyClaimRequired", err)
		}
	})
}
