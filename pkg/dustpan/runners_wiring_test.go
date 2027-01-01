package dustpan_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// wiringFence returns the fence of the namespace acme of the runner options.
func wiringFence() namespace.Fence {
	return namespace.Fence{Namespace: "acme", FailoverVersion: 1}
}

// applyJobOfWiring returns a queued OpenTofu job with a plan phase and an
// apply phase, on a workspace that has no claim.
func applyJobOfWiring(t *testing.T, id job.ID) job.Job {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	var j job.Job

	j.ID, j.Spec.Unit = id, unit.WithUnitID("ws-wiring-1")
	j.Spec.Operation, j.Spec.Executor, j.Spec.LocationSource = job.OperationApply, job.ExecutorRunner, job.LocationSourceRequest
	j.Spec.Location.Connection, j.Spec.Location.Repository = "github", "acme/infra"
	j.Spec.Location.Ref, j.Spec.Location.Directory, j.Spec.Location.Revision = "main", "network", "abc123"
	j.Spec.Pool = "ci"
	j.Spec.Steps = make([]job.Step, 2)
	j.Spec.Steps[0].Name, j.Spec.Steps[0].Role, j.Spec.Steps[0].Phase = "plan", job.RoleTool, job.PhasePlan
	j.Spec.Steps[0].Args = []string{"tofu", "plan"}
	j.Spec.Steps[1].Name, j.Spec.Steps[1].Role, j.Spec.Steps[1].Phase = "apply", job.RoleTool, job.PhaseApply
	j.Spec.Steps[1].Args, j.Spec.Steps[1].ChangesResources = []string{"tofu", "apply"}, true
	j.Phases = make([]job.Phase, 2)
	j.Phases[0].Kind, j.Phases[1].Kind = job.PhasePlan, job.PhaseApply
	j.State, j.Wait, j.StartedBy, j.Source = job.StateQueued, job.WaitNone, "ada", job.SourceAPI
	j.Verification = job.VerificationNone

	return j
}

// storeWiringJob creates the workspace of the job and the job in store.
func storeWiringJob(t *testing.T, store *sqlite.Store) job.Job {
	t.Helper()

	ns, err := store.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	at := time.UnixMilli(1_700_000_000_000).UTC()

	var space workspace.Workspace

	space.ID, space.NamespaceID, space.CreatedAt, space.UpdatedAt = "ws-wiring-1", ns.ID, at, at
	space.LastRelease, space.Revision = workspace.NoRelease(), 1
	space.Ref = workspace.Ref{Namespace: "acme", Name: "network"}

	if createErr := store.CreateWorkspace(t.Context(), space, wiringFence()); createErr != nil {
		t.Fatalf("create workspace: %v", createErr)
	}

	start := &durable.StartRequest{
		Key: job.PhaseKey("job-wiring-1", 0), Kind: job.RunnerKind("ci"), Version: 1, Input: nil,
	}

	j := applyJobOfWiring(t, "job-wiring-1")

	stored, created, err := store.Jobs().Create(t.Context(), j, start, wiringFence(), nil)
	if err != nil || !created {
		t.Fatalf("create job = created %v, %v; want a stored job", created, err)
	}

	return stored
}

// deniedApplyEntries returns the denial entries of the apply gate in the stored
// audit log of the namespace acme.
func deniedApplyEntries(t *testing.T, store *sqlite.Store) []audit.Entry {
	t.Helper()

	listing, err := store.List(t.Context(), "acme", audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	var denied []audit.Entry

	for i := range listing.Entries {
		if e := &listing.Entries[i]; e.Action == string(job.ActionRunnerClaim) && e.Outcome == audit.OutcomeDenied {
			denied = append(denied, *e)
		}
	}

	return denied
}

// TestApplyJobLayerDenialAuditedThroughWiring proves that the claimer that the
// server wires writes the audit entry of a denied apply: the job layer denies
// the finish of an apply phase of a job with no claim, the session layer is not
// in the call, and the stored audit log holds one entry with the outcome denied.
// It fails when the server does not give the denial auditor to the claimer.
func TestApplyJobLayerDenialAuditedThroughWiring(t *testing.T) {
	t.Parallel()

	var (
		store   *sqlite.Store
		claimer *job.DurableClaimer
	)

	opts := runnerOptions(t,
		withRunnerStores,
		func(s *sqlite.Store) dustpan.Option {
			store = s

			return dustpan.WithJobStore(s.Jobs())
		},
		func(s *sqlite.Store) dustpan.Option {
			return dustpan.WithJobClaimer(func(g job.GateGuard) job.Claimer {
				claimer = job.NewClaimer(s.Jobs(), s.DurableOperations(), s, g)

				return claimer
			})
		},
	)

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	startedHandler(t, srv)

	if claimer == nil {
		t.Fatal("the server did not build the claimer")
	}

	if store == nil {
		t.Fatal("the server did not build the store")
	}

	stored := storeWiringJob(t, store)

	var pc job.PhaseClaim

	pc.Job, pc.Phase, pc.Fence = stored.ID, 1, wiringFence()
	pc.Claim.Operation, pc.Claim.Owner, pc.Claim.Token = "op-wiring-1", "builder-1", 1
	pc.Claim.ExpiresAt = time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)

	success := job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil, UnstoredState: nil}
	if finishErr := claimer.Finish(t.Context(), pc, success); finishErr == nil {
		t.Fatal("finish of an apply phase with no claim = nil, want a denial")
	}

	if denied := deniedApplyEntries(t, store); len(denied) != 1 || denied[0].JobID != string(stored.ID) {
		t.Fatalf("denial entries = %+v, want one for job %s", denied, stored.ID)
	}
}

// unknownEncryptionJobs is a job store that refuses each claim of a phase, because it
// does not know whether the client encrypted the state. It counts the claims.
type unknownEncryptionJobs struct {
	job.Store

	claims *atomic.Int32
}

// Apply implements job.Store.
func (s unknownEncryptionJobs) Apply(
	ctx context.Context, change job.Change, fence namespace.Fence, entries []audit.Entry,
) (job.Job, error) {
	if change.Event == job.EventClaim {
		s.claims.Add(1)

		return job.Job{}, job.ErrStateEncryptionUnknown
	}

	return s.Store.Apply(ctx, change, fence, entries)
}

// TestEncryptionFinderThroughWiring proves that the claimer that the server wires looks
// for a missing encryption record: the read of the workspace gives no error, so the
// claimer tries the refused claim one more time. It fails when the server does not give
// the finder to the claimer.
func TestEncryptionFinderThroughWiring(t *testing.T) {
	t.Parallel()

	var (
		store   *sqlite.Store
		claimer *job.DurableClaimer
		claims  atomic.Int32
	)

	opts := runnerOptions(t,
		withRunnerStores,
		func(s *sqlite.Store) dustpan.Option {
			store = s

			return dustpan.WithJobStore(s.Jobs())
		},
		func(s *sqlite.Store) dustpan.Option {
			return dustpan.WithJobClaimer(func(job.GateGuard) job.Claimer {
				jobs := unknownEncryptionJobs{Store: s.Jobs(), claims: &claims}
				claimer = job.NewClaimer(jobs, s.DurableOperations(), s, jobtest.NoGates{})

				return claimer
			})
		},
	)

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	startedHandler(t, srv)

	if claimer == nil || store == nil {
		t.Fatal("the server did not build the claimer and the store")
	}

	storeWiringJob(t, store)

	_, err = claimer.Claim(t.Context(), job.ClaimRequest{
		Owner: "builder-1", Kinds: []durable.Kind{job.RunnerKind("ci")}, MaxVersions: nil, Lease: time.Minute,
		Labels: nil,
	})
	if n := claims.Load(); n != 2 {
		t.Fatalf("the claimer tried the claim %d times (%v), want 2", n, err)
	}
}
