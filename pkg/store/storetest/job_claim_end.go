package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// JobClaimEndWorld is one fresh SQL store, seen through the ports that the
// job claim end suite uses, and one OpenTofu unit of one namespace.
type JobClaimEndWorld struct {
	Claims  workspace.ClaimStore
	Jobs    job.Store
	Durable durable.Store
	Fence   namespace.Fence
	Unit    identity.Object
}

// JobClaimEndFactory returns a fresh JobClaimEndWorld for one subtest.
type JobClaimEndFactory func(t *testing.T) JobClaimEndWorld

// jobClaimEndPool is the runner pool of the job of the suite.
const jobClaimEndPool = "rpl-default"

// RunJobClaimEnd executes the cases of workspace.ClaimStore.EndClaimsByJob
// that need the jobs and the durable operations of the same database: the
// store ends no claim of a job whose current phase holds a live durable
// claim, at the clock of the store, whatever time the caller gives.
func RunJobClaimEnd(t *testing.T, newWorld JobClaimEndFactory) {
	t.Helper()

	for _, scenario := range []string{"live", "released", "other attempt"} {
		t.Run("first exclusive snapshot with durable claim "+scenario, func(t *testing.T) {
			t.Parallel()
			testWholeFinalize(t, newWorld(t), scenario)
		})
	}
	t.Run("a job whose phase holds a live durable claim keeps its claims", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		jobID, _ := jobWithLiveClaim(t, w)

		// A caller clock far ahead of the clock of the store, as a server
		// with a wrong clock or a read before a renewal gives it.
		ahead := time.Now().Add(24 * time.Hour)

		for _, cause := range []string{workspace.ClaimEndedByLostRun, workspace.ClaimEndedByJob} {
			n, err := w.Claims.EndClaimsByJob(t.Context(), w.Fence, string(jobID), cause, ahead)
			if err != nil || n != 0 {
				t.Fatalf("end with cause %q while the phase holds a live claim = %d, %v; want 0, nil", cause, n, err)
			}
		}

		wantClaimState(t, w, workspace.ClaimAccepted)
	})

	t.Run("a job whose durable claim ended loses its claims", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		jobID, claim := jobWithLiveClaim(t, w)

		if err := w.Durable.Release(t.Context(), claim); err != nil {
			t.Fatalf("durable Release = %v", err)
		}

		n, err := w.Claims.EndClaimsByJob(
			t.Context(), w.Fence, string(jobID), workspace.ClaimEndedByLostRun, time.Now(),
		)
		if err != nil || n != 1 {
			t.Fatalf("end after the durable claim ended = %d, %v; want 1, nil", n, err)
		}

		wantClaimState(t, w, workspace.ClaimEnded)
	})
}

// jobWithLiveClaim stores a runner job of the unit of w with its first phase
// dispatched, claims the operation of that phase for an hour, and stores an
// accepted apply claim of the job. It returns the job ID and the durable
// claim.
func jobWithLiveClaim(t *testing.T, w JobClaimEndWorld) (job.ID, durable.Claim) {
	t.Helper()

	jobID, held := claimedJob(t, w.Jobs, w.Durable, w.Fence, w.Unit)

	ws := workspace.ID(w.Unit.UnitID())
	claim := workspace.Claim{
		ID:               "clm-run",
		NoState:          false,
		WorkspaceID:      ws,
		Base:             "sv-base",
		Addresses:        []string{"null_resource.a"},
		Principal:        "al",
		JobID:            string(jobID),
		Trigger:          "",
		State:            workspace.ClaimAccepted,
		BlockerID:        "",
		OverlapAddress:   "",
		StrictCase:       workspace.StrictNone,
		RefusalCase:      workspace.StrictNone,
		PlanID:           "pln-1",
		StartedAt:        time.Now().UTC().Truncate(time.Millisecond),
		EndedAt:          time.Time{},
		LeaseEndsAt:      time.Time{},
		RenewedAt:        time.Time{},
		LastClientSerial: nil,
	}

	err := w.Claims.WithClaims(t.Context(), ws, w.Fence, func(tx workspace.ClaimTx) error {
		return tx.Insert(t.Context(), claim, workspacetest.AcceptEntry(w.Fence))
	})
	if err != nil {
		t.Fatalf("insert the claim of the job = %v", err)
	}

	return jobID, held
}

// claimedJob stores a runner job of unit with its first phase dispatched, and
// claims the operation of that phase for an hour.
func claimedJob(
	t *testing.T, jobs job.Store, ops durable.Store, fence namespace.Fence, unit identity.Object,
) (job.ID, durable.Claim) {
	t.Helper()

	phases, err := job.DefaultPhases(job.ExecutorRunner, job.OperationApply)
	if err != nil {
		t.Fatalf("DefaultPhases = %v", err)
	}

	j := job.Job{
		ID: job.ID(
			ident.NewID(job.IDPrefix),
		),
		State:      job.StateQueued,
		Wait:       job.WaitNone,
		WaitsFor:   "",
		Reason:     "",
		Current:    0,
		StartedBy:  "al",
		Source:     job.SourceAPI,
		Agent:      "",
		AgentMode:  "",
		BreakGlass: nil,
		Trigger:    nil,
		Intent:     nil, Cleanup: nil,
		Delivery:         nil,
		Closed:           nil,
		Verification:     job.VerificationNone,
		VerificationNote: nil,
		IdempotencyKey:   "",
		RequestHash:      "",
		Version:          0,
		CreatedAt:        time.Time{},
		UpdatedAt:        time.Time{},
		StateChangedAt:   time.Time{},
		NamespaceID:      "",
		Spec: job.Spec{
			Unit: unit, Operation: job.OperationApply, Purpose: job.PurposeNone, Executor: job.ExecutorRunner,
			Location:       job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: "abc123"},
			LocationSource: job.LocationSourceRequest,
			Steps: []job.Step{{
				Name: "apply", Role: job.RoleTool, Phase: job.PhaseApply, Args: []string{"tofu", "apply"}, Env: nil,
				Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: true, Outputs: nil,
			}},
			Pool: jobClaimEndPool, Profile: "prf-default", Edits: nil, Delivery: "", Defaulted: nil,
			RefProtected: false,
		},
		Phases:      make([]job.Phase, len(phases)),
		StartedByID: "", Restored: nil,
		StartedWith: "",
	}

	for i, kind := range phases {
		j.Phases[i].Kind = kind
	}

	kind := job.RunnerKind(jobClaimEndPool)
	start := &durable.StartRequest{Key: job.PhaseKey(j.ID, 0), Kind: kind, Version: 1, Input: nil}

	stored, created, err := jobs.Create(t.Context(), j, start, fence, []audit.Entry{jobClaimEndEntry(unit)})
	if err != nil || !created {
		t.Fatalf("Create = created %v, %v; want a new job", created, err)
	}

	op, err := ops.Claim(t.Context(), durable.ClaimRequest{
		Owner: "runner-a", Kinds: []durable.Kind{kind}, MaxVersions: nil, Lease: time.Hour, TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("durable Claim = %v", err)
	}

	return stored.ID, op.Claim
}

// wantClaimState fails t unless the one claim of the unit of w is in state.
func wantClaimState(t *testing.T, w JobClaimEndWorld, state workspace.ClaimState) {
	t.Helper()

	claims, err := w.Claims.ListClaims(t.Context(), workspace.ID(w.Unit.UnitID()))
	if err != nil || len(claims) != 1 || claims[0].State != state {
		t.Fatalf("claims = %+v, %v; want one claim %s", claims, err, state)
	}
}

// jobClaimEndEntry returns a valid audit entry of a job start on unit.
func jobClaimEndEntry(unit identity.Object) audit.Entry {
	return audit.Entry{
		At: time.Now().UTC(), Namespace: unit.Namespace(), Subject: "al", IDPSubject: "",
		TokenID: "", Action: string(job.ActionUnitRunApply), Object: unit.String(), Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "",
		Origin: nil,
	}
}

// testWholeFinalize keeps the HTTP lock and the whole-workspace claim in
// place. Only the durable operation determines which attempt may commit.
func testWholeFinalize(t *testing.T, w JobClaimEndWorld, scenario string) {
	t.Helper()
	s, ok := w.Claims.(ClaimFinalizeStore)
	if !ok {
		t.Fatal("the test requires the state and claim ports of the same store")
	}
	ctx := t.Context()
	ns, err := s.GetNamespace(ctx, w.Fence.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := s.GetWorkspaceByID(ctx, workspace.ID(w.Unit.UnitID()))
	if err != nil {
		t.Fatal(err)
	}
	id, held := claimedJob(t, w.Jobs, w.Durable, w.Fence, w.Unit)
	ws = lockTestWorkspace(t, s, ns, ws, "alice")
	whole := jobClaim{
		id:     "clm-w",
		job:    string(id),
		base:   "",
		lease:  time.Time{},
		strict: workspace.StrictWholeWorkspace,
	}
	insertJobClaim(t, s, w.Fence, ws.ID, whole)
	token := snapshotAttempt(t, w, held, scenario)
	in := newPendingVersion(t, ws, ws.Lock.ID, stateInput("lin-1", "v1", 43))
	in.Origin = identity.StateOrigin{Job: string(id), Commit: ""}
	in = in.WithAttempt(identity.NewJobAttempt(string(held.Operation), token))
	version := finalizedVersion(createPendingVersion(t, s, ns, in), now().Add(time.Hour), "v1")
	if err = finalizeRecorded(t, s, w.Fence, version); !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("unbound finalize = %v, want ErrWholeUnitLocked", err)
	}
	commit := workspace.ClaimFinalize{
		Expect:       "",
		ClaimID:      whole.id,
		Now:          now().Add(time.Hour),
		AllAddresses: true,
		Addresses:    nil,
	}
	err = s.FinalizeStateVersionForClaim(ctx, version, w.Fence, commit)
	if scenario != "live" {
		if !errors.Is(err, workspace.ErrClaimEnded) {
			t.Fatalf("commit = %v, want ErrClaimEnded", err)
		}
		if _, readErr := s.CurrentStateVersion(ctx, ws.ID); !errors.Is(readErr, workspace.ErrNoState) {
			t.Fatalf("read refused commit = %v, want ErrNoState", readErr)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	assertFirstWhole(t, s, w.Fence, version)
}

func assertFirstWhole(t *testing.T, s ClaimFinalizeStore, fence namespace.Fence, version workspace.StateVersion) {
	t.Helper()
	assertLastSerial(t, s, version.Workspace, "clm-w", 43)
	touches := touchesOf(t, s, fence, version.Workspace)
	if len(touches) != 1 || !touches[0].All || touches[0].Version != version.ID {
		t.Fatalf("touches = %+v, want one whole-workspace touch", touches)
	}
	current, err := s.LatestStateVersionOfClaim(t.Context(), version.Workspace, "clm-w")
	if err != nil || current.ID != version.ID {
		t.Fatalf("version of the claim = %s, %v; want %s", current.ID, err, version.ID)
	}
}

func snapshotAttempt(t *testing.T, w JobClaimEndWorld, held durable.Claim, scenario string) int64 {
	t.Helper()
	switch scenario {
	case "released":
		if err := w.Durable.Release(t.Context(), held); err != nil {
			t.Fatal(err)
		}
	case "other attempt":
		return held.Token + 1
	case "live":
		return held.Token
	default:
		t.Fatalf("unknown snapshot scenario %q", scenario)
	}
	return held.Token
}
