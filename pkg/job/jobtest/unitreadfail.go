package jobtest

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/noprofiles"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// UnitReadFailure is the fixture of RunUnitReadFailure: a fresh database, the
// audit port of its namespaces and the hook that makes the read of the unit of
// a job fail.
type UnitReadFailure struct {
	// Harness is the database. The case uses Jobs and Domain.
	Harness Harness
	// Denials appends the audit entry of a refused start, as the server wires it.
	Denials job.DenialAuditor
	// FailUnitRead makes each later read of the namespace of a unit fail in
	// the store, until the test ends. It returns text that the driver gives
	// for the failed read. The refusal must not hold this text.
	FailUnitRead func(t *testing.T) string
	// IsDriverError reports whether err holds an error of the database driver
	// in its chain, as errors.Is or errors.As find it.
	IsDriverError func(err error) bool
}

// RunUnitReadFailure proves that a start whose store cannot read the unit of
// the job fails closed: the job service answers job.ErrInvalid and
// job.ErrCheckUnavailable, the store holds no job, the error holds no text of the cause of the read, and the namespace
// of the fence
// holds one denial entry for the start.
func RunUnitReadFailure(t *testing.T, newFixture func(t *testing.T) UnitReadFailure) {
	t.Helper()

	fx := newFixture(t)
	h := fx.Harness

	fence, err := createNamespace(t, h, "acme")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	if err = h.Domain.CreatePrincipal(t.Context(), "ada", identity.KindPerson); err != nil {
		t.Fatalf("CreatePrincipal = %v", err)
	}

	unit, err := h.Domain.CreateUnit(t.Context(), fence, "opentofu", "network")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	cause := fx.FailUnitRead(t)

	started, err := readFailStart(t, fx, unit, fence)

	wantError(t, "Start with a failed read of the unit", err, job.ErrInvalid)
	wantError(t, "Start with a failed read of the unit", err, job.ErrCheckUnavailable)

	if started.ID != "" {
		t.Fatalf("Start returned job %s, want no job", started.ID)
	}

	if cause == "" || strings.Contains(err.Error(), cause) {
		t.Fatalf("Start error = %q, want a cause %q that is not in its text", err, cause)
	}

	if fx.IsDriverError(err) {
		t.Fatalf("Start error = %v, want no driver error in the error chain", err)
	}

	checkNoJobOneDenial(t, h, fence.Namespace, unit)
}

// readFailStart builds the job service over the stores of fx and starts a plan
// of unit as an administrator.
func readFailStart(
	t *testing.T, fx UnitReadFailure, unit identity.Object, fence namespace.Fence,
) (job.Job, error) {
	t.Helper()

	svc, err := job.NewService(job.ServiceConfig{
		Store: fx.Harness.Jobs, Units: readFailUnits{unit: unit}, Planner: readFailPlanner{},
		Executors:     []job.Executor{readFailExecutor{}},
		Decider:       readFailDecider{},
		Authorizer:    identity.AdminOnly{},
		FreshAccess:   access.WithRequestCache,
		Reviews:       nil,
		DeletedLimits: nil,
		Gates:         readFailGates{},
		Fences:        readFailFences{fence: fence},
		Denials:       fx.Denials,
		SourceLimit:   job.NewSourceLimit(),
		RefProtected:  nil,
		ResolveCommit: nil, SourceFilter: nil,
		Freezes: fx.Harness.Freezes, Switches: nil, Now: nil, NewID: nil,
		Profiles:  noprofiles.Port{},
		Log:       slog.New(slog.DiscardHandler),
		Approvers: nil, MaxPlanAge: 0, Groups: nil, Principals: nil,
		Owners: nil, GroupNames: nil, Artifacts: nil, FreshGuard: freshstep.Guard{}, DispatchQueued: nil,
		Execution: nil,
	})
	if err != nil {
		t.Fatalf("NewService = %v", err)
	}

	actor := job.Actor{
		Principal: identity.Principal{
			Subject: "ada", DisplayName: "", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
			Credential: "", JobID: "",
		},
		Agent: "", Mode: "", ConfirmAuth: "", AuthAt: time.Time{},
	}

	return svc.Start(t.Context(), actor, job.StartRequest{
		Unit:           unit,
		Operation:      job.OperationPlan,
		Purpose:        "",
		Executor:       "",
		Location:       job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""},
		Pool:           "",
		RequiredLabels: nil,
		Edits:          nil,
		Delivery:       "",
		Source:         "",
		IdempotencyKey: "",
		Reason:         "",
		BreakGlass:     nil,
		Trigger:        nil,
		Channel:        audit.ChannelAPI,
		SourceIP:       "192.0.2.7",
		UserAgent:      "test",
		RequestID:      "req-1",
	})
}

// checkNoJobOneDenial fails t unless ns holds no job and one denial entry for
// unit.
func checkNoJobOneDenial(t *testing.T, h Harness, ns namespace.Name, unit identity.Object) {
	t.Helper()

	all, err := h.Jobs.List(t.Context(), job.Filter{
		Namespace: ns, UnitID: "", States: nil, Limit: 0, After: "",
		StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
	})
	if err != nil || len(all.Jobs) != 0 {
		t.Fatalf("List after the refused start = %d jobs, %v; want none", len(all.Jobs), err)
	}

	entries, err := h.Domain.AuditEntries(t.Context(), ns)
	if err != nil {
		t.Fatalf("AuditEntries = %v", err)
	}

	denied := 0

	for i := range entries {
		if entries[i].Outcome == audit.OutcomeDenied && entries[i].Object == unit.String() {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("denial entries of %s = %d, want 1", ns, denied)
	}
}

// readFailUnits resolves the one unit of the case.
type readFailUnits struct{ unit identity.Object }

func (u readFailUnits) Unit(context.Context, identity.Object) (identity.Object, error) {
	return u.unit, nil
}

func (u readFailUnits) UnitByID(context.Context, namespace.Name, string) (identity.Object, error) {
	return u.unit, nil
}

// readFailPlanner plans a runner job with one tool step.
type readFailPlanner struct{}

func (readFailPlanner) Plan(_ context.Context, unit identity.Object, req *job.StartRequest) (job.Spec, error) {
	s := spec(unit, req.Operation)
	s.Profiles = nil // Only the server fixes the profiles of a job.

	return s, nil
}

// readFailExecutor is a runner executor that accepts each spec.
type readFailExecutor struct{}

func (readFailExecutor) Kind() job.ExecutorKind { return job.ExecutorRunner }

func (readFailExecutor) Phases(_ context.Context, s job.Spec) ([]job.PhaseKind, error) {
	return job.PhasesFor(job.ExecutorRunner, s.Operation, s.Purpose)
}

// readFailDecider allows each start.
type readFailDecider struct{}

func (readFailDecider) Decide(context.Context, job.DecisionInput) (job.Decision, error) {
	return job.Decision{Allow: true, Reason: "", Gates: nil, PolicyVersion: "v1"}, nil
}

// readFailGates enforces no gate.
type readFailGates struct{}

func (readFailGates) Enforced(context.Context, identity.Object) ([]job.EnforcedGate, error) {
	return nil, nil
}

func (readFailGates) MissingParts() error { return nil }

// readFailFences gives the fence of the case.
type readFailFences struct{ fence namespace.Fence }

func (f readFailFences) Fence(context.Context, namespace.Name) (namespace.Fence, error) {
	return f.fence, nil
}
