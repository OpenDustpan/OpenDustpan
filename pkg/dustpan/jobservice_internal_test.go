package dustpan

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

var errJobStoreDown = errors.New("store: password=hunter2 refused")

func jobTestUnit(t *testing.T, ns, name string) identity.Object {
	t.Helper()

	u, err := identity.UnitObject("opentofu", namespace.Name(ns), name)
	if err != nil {
		t.Fatalf("UnitObject = %v", err)
	}

	return u
}

// inventoryEntry returns the entry of a unit in the inventory.
func inventoryEntry(name, unitID string) inventory.Entry {
	return inventory.Entry{
		LastRelease: nil,
		LastChanged: time.Time{}, Namespace: "acme", Tool: "opentofu", Name: name, UnitID: unitID,
		DisplayName: "", Status: "", ResourceCount: nil, Lock: nil, ManualLock: nil, Collection: "", Labels: nil,
	}
}

// namespaceInventory lists the entries of the namespace that is asked, as the
// real reader does.
type namespaceInventory struct {
	fakeInventory
}

func (f namespaceInventory) ListUnits(_ context.Context, ns namespace.Name) ([]inventory.Entry, error) {
	var out []inventory.Entry

	for i := range f.entries {
		if f.entries[i].Namespace == ns {
			out = append(out, f.entries[i])
		}
	}

	return out, f.err
}

// QueryUnits implements inventory.Reader over the entries of ListUnits.
func (f namespaceInventory) QueryUnits(ctx context.Context, q inventory.UnitQuery) ([]inventory.Entry, error) {
	all, err := f.ListUnits(ctx, q.Namespace)
	if err != nil {
		return nil, err
	}

	return inventory.PageUnits(all, q), nil
}

func inventoryOf(entries ...inventory.Entry) namespaceInventory {
	return namespaceInventory{fakeInventory{entries: entries, err: nil}}
}

// unitCase is one case of TestJobUnits.
type unitCase struct {
	name    string
	ref     identity.Object
	reader  namespaceInventory
	wantID  string
	wantErr error
}

func unitCases(t *testing.T) []unitCase {
	t.Helper()

	web := inventoryEntry("web", "ws-1")
	db := inventoryEntry("db", "ws-2")
	noID := inventoryEntry("web", "")

	return []unitCase{
		{"a live unit", jobTestUnit(t, "acme", "web"), inventoryOf(web), "ws-1", nil},
		// Defense in depth: the resolver drops the ID of a caller and finds its own.
		{
			"an ID from the caller is dropped",
			jobTestUnit(t, "acme", "web").WithUnitID("ws-evil"),
			inventoryOf(web),
			"ws-1",
			nil,
		},
		{
			"an ID of another unit does not find the other unit", jobTestUnit(t, "acme", "web").WithUnitID("ws-2"),
			inventoryOf(web, db), "ws-1", nil,
		},
		{"no such unit", jobTestUnit(t, "acme", "nope"), inventoryOf(web), "", job.ErrNotFound},
		{"a unit of another namespace", jobTestUnit(t, "other", "web"), inventoryOf(web), "", job.ErrNotFound},
		{"an entry with no ID", jobTestUnit(t, "acme", "web"), inventoryOf(noID), "", errUnitMismatch},
		{
			"the reader fails", jobTestUnit(t, "acme", "web"),
			namespaceInventory{fakeInventory{entries: nil, err: errReaderDown}},
			"", errReaderDown,
		},
	}
}

func TestJobUnits(t *testing.T) {
	t.Parallel()

	cases := unitCases(t)

	for i := range cases {
		tt := &cases[i]

		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			u := jobUnits{facts: inventoryFacts{reader: tt.reader, ids: nil, deleted: nil}}
			got, err := u.Unit(t.Context(), tt.ref)

			if tt.wantErr != nil {
				// Only a missing unit is ErrNotFound: any other failure is not "no such unit".
				if !errors.Is(err, tt.wantErr) ||
					errors.Is(err, job.ErrNotFound) != errors.Is(tt.wantErr, job.ErrNotFound) {
					t.Fatalf("Unit = %v, want %v", err, tt.wantErr)
				}

				return
			}

			if err != nil || got.UnitID() != tt.wantID || got.UnitName() != "web" || got.Namespace() != "acme" ||
				got.Tool() != "opentofu" {
				t.Fatalf("Unit = %v, %v; want web with the ID %q", got, err, tt.wantID)
			}
		})
	}
}

// wrongEntryInventory answers GetUnit with entry, whatever ID is asked, as a
// reader that fails to look up by ID.
type wrongEntryInventory struct {
	fakeInventory

	entry inventory.Entry
}

func (f wrongEntryInventory) GetUnit(context.Context, string) (inventory.Entry, error) {
	return f.entry, nil
}

// TestJobUnitsByID is the hostile table of UnitByID: each case sends its input
// straight to the lookup, as if the caller had not checked it.
func TestJobUnitsByID(t *testing.T) {
	t.Parallel()

	web := inventoryEntry("web", "ws-1")
	other := inventoryEntry("web", "ws-1")
	other.Namespace = "other"
	longID := strings.Repeat("a", maxJobUnitIDLength+1)

	tests := []struct {
		name    string
		reader  inventory.Reader
		ns      namespace.Name
		unitID  string
		wantErr error
		// wantMiss is true when the answer must be job.ErrNotFound.
		wantMiss bool
	}{
		{"a live unit", inventoryOf(web), "acme", "ws-1", nil, false},
		{"a unit of another namespace", inventoryOf(other), "acme", "ws-1", nil, true},
		{"an unknown ID", inventoryOf(web), "acme", "ws-9", nil, true},
		{"a deleted unit", fakeInventory{entries: nil, err: inventory.ErrUnitNotFound}, "acme", "ws-1", nil, true},
		{"an empty ID", inventoryOf(web), "acme", "", nil, true},
		{"an ID with a slash", inventoryOf(web), "acme", "ws-1/../x", nil, true},
		{"an overlong ID", inventoryOf(web), "acme", longID, nil, true},
		{"no reader", nil, "acme", "ws-1", nil, true},
		{"the reader fails", fakeInventory{entries: nil, err: errReaderDown}, "acme", "ws-1", errReaderDown, false},
		// The reader answers any ID that it is asked, so only the check of the ID can stop these.
		{
			"an ID with a slash that the reader answers",
			wrongEntryInventory{fakeInventory{nil, nil}, inventoryEntry("web", "ws-1/../x")},
			"acme", "ws-1/../x", nil, true,
		},
		{
			"an overlong ID that the reader answers",
			wrongEntryInventory{fakeInventory{nil, nil}, inventoryEntry("web", longID)},
			"acme", longID, nil, true,
		},
		{
			"the reader answers an entry with another ID",
			wrongEntryInventory{fakeInventory{nil, nil}, inventoryEntry("web", "ws-2")},
			"acme", "ws-1", nil, true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u := jobUnits{facts: inventoryFacts{reader: tc.reader, ids: nil, deleted: nil}}
			got, err := u.UnitByID(t.Context(), tc.ns, tc.unitID)

			switch {
			case tc.wantMiss:
				if !errors.Is(err, job.ErrNotFound) {
					t.Fatalf("UnitByID = %v, %v; want job.ErrNotFound", got, err)
				}

			case tc.wantErr != nil:
				// A failure of the reader is not "no such unit".
				if !errors.Is(err, tc.wantErr) || errors.Is(err, job.ErrNotFound) {
					t.Fatalf("UnitByID = %v; want %v and not job.ErrNotFound", err, tc.wantErr)
				}
			case err != nil || got.UnitID() != "ws-1" || got.Namespace() != "acme" || got.UnitName() != "web":
				t.Fatalf("UnitByID = %v, %v; want web with the ID ws-1", got, err)
			default:
			}
		})
	}
}

// TestJobUnitsByIDSaysGone checks that only a valid ID that no live unit has is the
// ID of a deleted unit.
func TestJobUnitsByIDSaysGone(t *testing.T) {
	t.Parallel()

	other := inventoryEntry("web", "ws-1")
	other.Namespace = "other"

	for _, tc := range []struct {
		reader inventory.Reader
		unitID string
		gone   bool
	}{
		{inventoryOf(inventoryEntry("web", "ws-1")), "ws-9", true},
		{fakeInventory{entries: nil, err: inventory.ErrUnitNotFound}, "ws-1", true},
		{inventoryOf(other), "ws-1", false},
		{inventoryOf(other), "", false},
		{inventoryOf(other), "ws-1/../x", false},
		{fakeInventory{entries: nil, err: errReaderDown}, "ws-1", false},
		{nil, "ws-1", false},
	} {
		u := jobUnits{facts: inventoryFacts{reader: tc.reader, ids: nil, deleted: nil}}

		if _, err := u.UnitByID(t.Context(), "acme", tc.unitID); errors.Is(err, job.ErrUnitGone) != tc.gone {
			t.Errorf("UnitByID(%q) = %v; job.ErrUnitGone must be %v", tc.unitID, err, tc.gone)
		}
	}
}

// fakePools serves the pools of every namespace that is asked.
type fakePools struct {
	runner.PoolStore

	pools []runner.Pool
	err   error
}

func (f fakePools) Pools(context.Context, namespace.Name) ([]runner.Pool, error) {
	return f.pools, f.err
}

func poolsOf(pools ...runner.Pool) fakePools {
	return fakePools{PoolStore: nil, pools: pools, err: nil}
}

func testPool(id, ns, name string, purpose runner.Purpose) runner.Pool {
	return runner.Pool{
		PodCheck: "",
		ID:       id, Namespace: namespace.Name(ns), Name: name, Purpose: purpose, Lease: 0, Concurrency: 0,
		Isolation: nil, GitCredentials: runner.GitCredentials{Mode: "", Helper: ""}, CreatedAt: time.Time{},
		UpdatedAt: time.Time{},
	}
}

// fakeConnections owns the connections in owned for the namespace acme.
type fakeConnections struct {
	owned []string
	err   error
}

func (f fakeConnections) Owns(_ context.Context, ns namespace.Name, id string) (bool, error) {
	return f.err == nil && ns == "acme" && slices.Contains(f.owned, id), f.err
}

// plannerCase is one case of TestJobPlanner. A nil change leaves the request
// as it is.
type plannerCase struct {
	name     string
	pools    fakePools
	conns    connectionOwner
	change   func(*job.StartRequest)
	wantErr  error
	wantPool string
}

func plannerRequest(unit identity.Object) job.StartRequest {
	return job.StartRequest{
		Unit:      unit,
		Operation: job.OperationPlan,
		Purpose:   "",
		Executor:  "",
		Location: job.Location{
			Connection: "",
			Repository: "acme/infra",
			Ref:        "main",
			Directory:  "net",
			Revision:   "",
		},
		Pool:           "",
		RequiredLabels: nil,
		Edits:          nil,
		Delivery:       "",
		Source:         "",
		IdempotencyKey: "",
		Reason:         "",
		BreakGlass:     nil,
		Trigger:        nil,
		Channel:        "",
		SourceIP:       "",
		UserAgent:      "",
		RequestID:      "",
	}
}

func runPlannerCases(t *testing.T, cases []plannerCase) {
	t.Helper()

	for i := range cases {
		tt := &cases[i]

		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			checkPlan(t, tt)
		})
	}
}

func checkPlan(t *testing.T, tt *plannerCase) {
	t.Helper()

	p := jobPlanner{pools: tt.pools, connections: tt.conns}
	unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")
	req := plannerRequest(unit)

	if tt.change != nil {
		tt.change(&req)
	}

	spec, err := p.Plan(t.Context(), unit, &req)
	if tt.wantErr != nil {
		checkPlanRefusal(t, err, tt.wantErr)

		return
	}

	if err != nil {
		t.Fatalf("Plan = %v", err)
	}

	checkPlanSpec(t, &spec, &req, tt.wantPool)
}

func checkPlanRefusal(t *testing.T, err, want error) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Fatalf("Plan = %v, want %v", err, want)
	}

	if errors.Is(err, identity.ErrDenied) && strings.Contains(err.Error(), "conn-1") {
		t.Fatalf("Plan = %v: the answer for a refused connection names the connection", err)
	}
}

func checkPlanSpec(t *testing.T, spec *job.Spec, req *job.StartRequest, wantPool string) {
	t.Helper()

	if spec.Pool != wantPool || spec.Unit.String() != req.Unit.String() || spec.Unit.UnitID() != "ws-1" ||
		spec.Operation != job.OperationPlan || spec.Executor != job.ExecutorRunner ||
		spec.Location != req.Location || len(spec.Steps) != 2 || len(spec.Profiles) != 0 ||
		len(spec.Edits) != 0 || spec.Delivery != "" {
		t.Fatalf("spec = %+v, want a plan of web on pool %q at %+v", *spec, wantPool, req.Location)
	}
}

func TestJobPlannerPools(t *testing.T) {
	t.Parallel()

	ci := testPool("pool-1", "acme", "ci", runner.PurposeJobs)
	deploy := testPool("pool-2", "acme", "deploy", runner.PurposeJobs)
	sweeper := testPool("pool-s", "acme", "sweeper", runner.PurposeSweeps)
	foreign := testPool("pool-x", "other", "ci", runner.PurposeJobs)

	named := func(name string) func(*job.StartRequest) { return func(q *job.StartRequest) { q.Pool = name } }

	runPlannerCases(t, []plannerCase{
		{"the only job pool is the default", poolsOf(ci), nil, nil, nil, "pool-1"},
		{"a sweep pool is no default", poolsOf(ci, sweeper), nil, nil, nil, "pool-1"},
		{"a named pool", poolsOf(ci, deploy), nil, named("deploy"), nil, "pool-2"},
		{"zero pools", poolsOf(), nil, nil, runner.ErrPoolRequired, ""},
		{"only a sweep pool", poolsOf(sweeper), nil, nil, runner.ErrPoolRequired, ""},
		{"two job pools", poolsOf(ci, deploy), nil, nil, job.ErrUnsupported, ""},
		{"a pool of another namespace is no default", poolsOf(foreign), nil, nil, runner.ErrPoolRequired, ""},
		{"a named pool of another namespace", poolsOf(foreign), nil, named("ci"), runner.ErrPoolRequired, ""},
		{"a named sweep pool", poolsOf(sweeper), nil, named("sweeper"), runner.ErrPoolRequired, ""},
		{"an invalid pool name", poolsOf(), nil, named("a b"), job.ErrInvalid, ""},
		{"an unknown pool name", poolsOf(ci), nil, named("nope"), runner.ErrPoolRequired, ""},
		{
			"the store of pools fails",
			fakePools{PoolStore: nil, pools: nil, err: errJobStoreDown},
			nil,
			nil,
			errJobStoreDown,
			"",
		},
	})
}

// TestJobPlannerNoPoolNamesTheNextStep proves that the refusal of a namespace
// with no runner pool for jobs names the route that makes a pool and the
// setting that the route needs, and that the drift check answer holds the whole
// text also for the longest namespace name.
func TestJobPlannerNoPoolNamesTheNextStep(t *testing.T) {
	t.Parallel()

	ns := strings.Repeat("a", 100)
	sweeper := testPool("pool-s", ns, "sweeper", runner.PurposeSweeps)

	for _, pools := range []fakePools{poolsOf(), poolsOf(sweeper)} {
		p := jobPlanner{pools: pools, connections: nil}
		unit := jobTestUnit(t, ns, "web").WithUnitID("ws-1")
		req := plannerRequest(unit)

		_, err := p.Plan(t.Context(), unit, &req)
		if !errors.Is(err, runner.ErrPoolRequired) {
			t.Fatalf("Plan = %v, want ErrPoolRequired", err)
		}

		for _, want := range []string{"POST /api/dustpan/v1/namespaces/{namespace}/runner-pools", "purpose jobs", "DUSTPAN_PUBLIC_URL"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Plan = %v, want a text that has %q", err, want)
			}
		}

		if answer := "start drift check: plan job: " + err.Error(); len(answer) > 300 {
			t.Errorf("the drift check answer has %d bytes, want 300 or fewer: %s", len(answer), answer)
		}
	}
}

func TestJobPlannerLocation(t *testing.T) {
	t.Parallel()

	pools := poolsOf(testPool("pool-1", "acme", "ci", runner.PurposeJobs))
	withConn := func(q *job.StartRequest) { q.Location.Connection = "conn-1" }
	owned := fakeConnections{owned: []string{"conn-1"}, err: nil}

	runPlannerCases(t, []plannerCase{
		{"no code location", pools, nil, func(q *job.StartRequest) {
			q.Location = job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""}
		}, job.ErrUnsupported, ""},
		{
			"a location that is not valid",
			pools,
			nil,
			func(q *job.StartRequest) { q.Location.Ref = "--upload-pack=x" },
			job.ErrInvalid,
			"",
		},
		{"a connection of the namespace", pools, owned, withConn, nil, "pool-1"},
		{
			"a connection of another namespace",
			pools,
			fakeConnections{owned: nil, err: nil},
			withConn,
			identity.ErrDenied,
			"",
		},
		{"a server with no connections", pools, nil, withConn, identity.ErrDenied, ""},
		{
			"the connection lookup fails",
			pools,
			fakeConnections{owned: nil, err: errJobStoreDown},
			withConn,
			errJobStoreDown,
			"",
		},
	})
}

func TestJobPlannerRequest(t *testing.T) {
	t.Parallel()

	pools := poolsOf(testPool("pool-1", "acme", "ci", runner.PurposeJobs))

	runPlannerCases(t, []plannerCase{
		{
			"a refresh that is no drift check",
			pools,
			nil,
			func(q *job.StartRequest) { q.Operation = job.OperationRefresh },
			job.ErrUnsupported,
			"",
		},
		{
			"an apply with edits",
			pools,
			nil,
			func(q *job.StartRequest) {
				q.Operation = job.OperationApply
				q.Edits = []job.FileEdit{{Path: "main.tf", Keys: nil}}
			},
			job.ErrInvalid,
			"",
		},
		{
			"an apply with a delivery",
			pools,
			nil,
			func(q *job.StartRequest) {
				q.Operation = job.OperationApply
				q.Delivery = job.DeliveryDirectPush
			},
			job.ErrInvalid,
			"",
		},
		{
			"write-back",
			pools,
			nil,
			func(q *job.StartRequest) { q.Executor = job.ExecutorWriteBack },
			job.ErrUnsupported,
			"",
		},
		{
			"the runner executor by name",
			pools,
			nil,
			func(q *job.StartRequest) { q.Executor = job.ExecutorRunner },
			nil,
			"pool-1",
		},
		{
			"edits", pools, nil,
			func(q *job.StartRequest) { q.Edits = []job.FileEdit{{Path: "main.tf", Keys: nil}} }, job.ErrInvalid, "",
		},
		{
			"a delivery",
			pools,
			nil,
			func(q *job.StartRequest) { q.Delivery = job.DeliveryDirectPush },
			job.ErrInvalid,
			"",
		},
	})
}

// TestJobPlannerStartsApplyAndDestroyOfOpenTofu proves that an apply and a
// destroy of a workspace get a plan phase and an apply phase, that only a step
// of the apply phase changes resources, and that a refresh and a stack are
// refused with no step.
func TestJobPlannerStartsApplyAndDestroyOfOpenTofu(t *testing.T) {
	t.Parallel()

	p := jobPlanner{pools: poolsOf(testPool("pool-1", "acme", "ci", runner.PurposeJobs)), connections: nil}
	unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")

	for _, op := range []job.Operation{job.OperationApply, job.OperationDestroy} {
		req := plannerRequest(unit)
		req.Operation = op

		spec, err := p.Plan(t.Context(), unit, &req)
		if err != nil || spec.Operation != op || spec.Executor != job.ExecutorRunner || spec.Pool != "pool-1" {
			t.Fatalf("Plan(%s) = %+v, %v; want a runner job of the operation in pool-1", op, spec, err)
		}

		checkPhasesOfApply(t, spec.Steps)
	}

	stack := testUnit(t, pulumiTool, "app/prod").WithUnitID("stk-1")

	for _, tc := range []struct {
		op   job.Operation
		unit identity.Object
	}{
		{job.OperationRefresh, unit},
		{"applyy", unit},
		{job.OperationApply, stack},
		{job.OperationDestroy, stack},
	} {
		req := plannerRequest(tc.unit)
		req.Operation = tc.op

		spec, err := p.Plan(t.Context(), tc.unit, &req)
		if !errors.Is(err, job.ErrUnsupported) || len(spec.Steps) != 0 {
			t.Errorf("Plan(%s of %s) = %+v, %v; want ErrUnsupported and no step", tc.op, tc.unit, spec, err)
		}
	}
}

// checkPhasesOfApply checks that steps plan first, that a plan step changes no
// resource, and that a step of the apply phase does.
func checkPhasesOfApply(t *testing.T, steps []job.Step) {
	t.Helper()

	if len(steps) == 0 || steps[0].Phase != job.PhasePlan {
		t.Fatalf("steps = %+v, want a plan phase first", steps)
	}

	changes := false

	for i := range steps {
		if steps[i].ChangesResources && steps[i].Phase != job.PhaseApply {
			t.Errorf("the step %s of the phase %s changes resources", steps[i].Name, steps[i].Phase)
		}

		changes = changes || steps[i].ChangesResources
	}

	if !changes {
		t.Error("no step of the apply phase changes resources")
	}
}

func TestPlanSteps(t *testing.T) {
	t.Parallel()

	steps, err := planSteps(testUnit(t, "opentofu", "network"))
	if err != nil || len(steps) != 2 {
		t.Fatalf("planSteps(opentofu) = %d steps, %v; want 2", len(steps), err)
	}

	checkOpenTofuSteps(t, steps)

	// A caller that changes one result must not change the next one.
	steps[1].Args[0] = "sh"
	steps[1].Env["TF_IN_AUTOMATION"] = "0"

	again, err := planSteps(testUnit(t, "opentofu", "network"))
	if err != nil || again[1].Args[0] != "tofu" || again[1].Env["TF_IN_AUTOMATION"] != "1" {
		t.Fatalf("planSteps after a change = %+v, %v; want fresh steps", again, err)
	}
}

func checkOpenTofuSteps(t *testing.T, steps []job.Step) {
	t.Helper()

	wantArgs := [][]string{{"tofu", "init", "-input=false"}, {"tofu", "plan", "-input=false", "-out=tfplan"}}
	for i := range steps {
		s := &steps[i]
		if !slices.Equal(s.Args, wantArgs[i]) || s.Role != job.RoleTool || s.Phase != job.PhasePlan ||
			s.ChangesResources || s.AllowFailure || s.Env["TF_IN_AUTOMATION"] != "1" {
			t.Errorf("step %d = %+v, want a plan-phase tool step with args %v that changes no resource", i, *s,
				wantArgs[i])
		}
	}

	checkStepNames(t, steps)
}

func checkStepNames(t *testing.T, steps []job.Step) {
	t.Helper()

	if steps[0].Name != "init" || steps[1].Name != "plan" {
		t.Errorf("step names = %q, %q; want init, plan", steps[0].Name, steps[1].Name)
	}

	want := []job.Output{
		{Kind: job.OutputPlanApply, Path: "tfplan", Args: nil},
		{Kind: job.OutputPlanDisplay, Path: "", Args: []string{"tofu", "show", "-json", "tfplan"}},
	}
	if len(steps[0].Outputs) != 0 || !reflect.DeepEqual(steps[1].Outputs, want) {
		t.Errorf("outputs = %+v, %+v; want both parts of the plan on the plan step only", steps[0].Outputs,
			steps[1].Outputs)
	}
}

func TestPlanStepsRefuseOtherTools(t *testing.T) {
	t.Parallel()

	for _, tool := range []string{"terraform", "Pulumi", "OpenTofu", "opentofu-x"} {
		if _, err := planSteps(testUnit(t, tool, "network")); !errors.Is(err, job.ErrUnsupported) {
			t.Errorf("planSteps(%q) = %v, want ErrUnsupported", tool, err)
		}
	}

	if _, err := planSteps(identity.Object{}); !errors.Is(err, job.ErrUnsupported) {
		t.Errorf("planSteps(no unit) = %v, want ErrUnsupported", err)
	}
}

func TestCheckRunnerTool(t *testing.T) {
	t.Parallel()

	for _, tool := range []string{"opentofu", "pulumi"} {
		if err := checkRunnerTool(tool, job.OperationPlan); err != nil {
			t.Errorf("checkRunnerTool(%q, plan) = %v, want nil", tool, err)
		}
	}

	for _, tool := range []string{"Pulumi", "OpenTofu", "terraform", "opentofu-x", "", "opentofu\n"} {
		if err := checkRunnerTool(tool, job.OperationPlan); !errors.Is(err, job.ErrUnsupported) {
			t.Errorf("checkRunnerTool(%q, plan) = %v, want ErrUnsupported", tool, err)
		}
	}

	for _, op := range []job.Operation{job.OperationApply, job.OperationDestroy} {
		if err := checkRunnerTool("pulumi", op); !errors.Is(err, job.ErrUnsupported) {
			t.Errorf("checkRunnerTool(pulumi, %s) = %v, want ErrUnsupported", op, err)
		}
	}
}

func TestPlannerRefusesPulumiDriftCheck(t *testing.T) {
	t.Parallel()

	unit := testUnit(t, "pulumi", "web/prod")
	req := driftRequest(unit)
	_, err := jobPlanner{pools: nil, connections: nil}.Plan(t.Context(), unit, &req)
	if !errors.Is(err, job.ErrUnsupported) || !strings.Contains(err.Error(), "refresh") {
		t.Fatalf("Plan(pulumi, drift-check) = %v, want a refusal that names refresh", err)
	}
}

func TestPlannerPulumiStackChecksLocation(t *testing.T) {
	t.Parallel()

	unit := testUnit(t, "pulumi", "web/prod")
	req := plannerRequest(unit)
	req.Location = job.Location{
		Connection: "", Repository: "", Ref: "", Directory: "", Revision: "",
	}

	_, err := jobPlanner{pools: nil, connections: nil}.Plan(t.Context(), unit, &req)
	if !errors.Is(err, job.ErrUnsupported) || !strings.Contains(err.Error(), "the unit has no code location") {
		t.Errorf("Plan(pulumi, plan) = %v, want the ErrUnsupported refusal of the location", err)
	}
}

// testUnit returns the unit object of the tool in the namespace acme.
func testUnit(t *testing.T, tool, name string) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject(tool, "acme", name)
	if err != nil {
		t.Fatalf("UnitObject(%q, %q) = %v", tool, name, err)
	}

	return obj
}

func TestPlanStepsPulumi(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		unit string
		// wantArgs is the exact argument list of a valid stack.
		wantArgs []string
	}{
		{"project and stack", "web/prod", pulumiArgs("acme/web/prod")},
		{"dots, underscores and digits", "my_proj.v2/prod-1.eu", pulumiArgs("acme/my_proj.v2/prod-1.eu")},
		{"upper case letters", "Web/Prod", pulumiArgs("acme/Web/Prod")},
		{"digits first", "1web/2prod", pulumiArgs("acme/1web/2prod")},
		{"underscore first", "_web/_prod", pulumiArgs("acme/_web/_prod")},
		{"shell word after the stack", "web/prod;rm", nil},
		{"command substitution", "web/$(id)", nil},
		{"backtick", "web/`id`", nil},
		{"double quote", `web/a"b`, nil},
		{"single quote", "web/a'b", nil},
		{"shell word in the project", "we;b/prod", nil},
		{"pipe", "web/a|b", nil},
		{"ampersand", "web/a&b", nil},
		{"redirect", "web/a>b", nil},
		{"backslash", `web/a\b`, nil},
		{"equals sign", "web/a=b", nil},
		{"space", "web/a b", nil},
		{"tab", "web/a\tb", nil},
		{"newline in the stack", "web/pr\nod", nil},
		{"carriage return", "web/pr\rod", nil},
		{"NUL in the stack", "web/pr\x00od", nil},
		{"NUL in the project", "we\x00b/prod", nil},
		{"non-ASCII letter", "web/prod\u00e9", nil},
		{"non-ASCII project", "w\u00e9b/prod", nil},
		{"two dots as the project", "../prod", nil},
		{"two dots as the stack", "web/..", nil},
		{"one dot as the project", "./prod", nil},
		{"one dot as the stack", "web/.", nil},
		{"leading dot", ".web/prod", nil},
		{"leading dash in the project", "-web/prod", nil},
		{"leading dash in the stack", "web/-prod", nil},
		{"flag like name", "-x/--y", nil},
		{"no project", "prod", nil},
		{"empty stack", "web/", nil},
		{"empty project", "/prod", nil},
		{"three parts", "a/b/c", nil},
		{"stack above the length limit", "web/" + strings.Repeat("a", 101), nil},
		{"project above the length limit", strings.Repeat("a", 101) + "/prod", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkPulumiPlanCase(t, tt.name, tt.unit, tt.wantArgs)
		})
	}
}

// stopsAtUnitObject reports whether identity.UnitObject refuses the name of
// the case of TestPlanStepsPulumi, so that the name never reaches the step.
func stopsAtUnitObject(name string) bool {
	switch name {
	case "empty stack", "empty project", "tab", "newline in the stack", "carriage return",
		"NUL in the stack", "NUL in the project":
		return true
	default:
		return false
	}
}

// TestValidPulumiNameRefusesHiddenRunes sends each hidden rune and bytes that
// are not valid UTF-8 directly to the allowlist of the step, as if
// identity.UnitObject accepted the name.
func TestValidPulumiNameRefusesHiddenRunes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		part string
	}{
		{"tab", "pr\tod"},
		{"line feed", "pr\nod"},
		{"carriage return", "pr\rod"},
		{"NUL", "pr\x00od"},
		{"right-to-left override U+202E", "pr" + string(rune(0x202e)) + "od"},
		{"left-to-right isolate U+2066", "pr" + string(rune(0x2066)) + "od"},
		{"line separator U+2028", "pr" + string(rune(0x2028)) + "od"},
		{"zero width space U+200B", "pr" + string(rune(0x200b)) + "od"},
		{"invalid UTF-8", "pr\xffod"},
		{"hidden rune first", "\x00prod"},
	}

	if !validPulumiName("prod") {
		t.Fatal(`validPulumiName("prod") = false, want true`)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if validPulumiName(tt.part) {
				t.Errorf("validPulumiName(%q) = true, want false", tt.part)
			}
		})
	}
}

// checkPulumiPlanCase plans the Pulumi stack unit. A nil wantArgs means that
// the step must refuse the name.
func checkPulumiPlanCase(t *testing.T, name, ref string, wantArgs []string) {
	t.Helper()

	unit, err := identity.UnitObject("pulumi", "acme", ref)
	if err != nil {
		// Only a name with an empty part or a hidden rune stops at
		// identity.UnitObject. Each other hostile name must reach the step.
		// TestValidPulumiNameRefusesHiddenRunes sends the hidden runes to the
		// check of the step directly.
		if wantArgs != nil || !stopsAtUnitObject(name) {
			t.Fatalf("UnitObject(%q) = %v: the name must reach the step", ref, err)
		}

		return
	}

	if stopsAtUnitObject(name) {
		t.Fatalf("UnitObject(%q) = nil error, want ErrInvalidObject", ref)
	}

	steps, err := planSteps(unit)
	if wantArgs == nil {
		if !errors.Is(err, job.ErrInvalid) || steps != nil {
			t.Fatalf("planSteps(%q) = %+v, %v; want ErrInvalid and no step", ref, steps, err)
		}

		return
	}

	if err != nil {
		t.Fatalf("planSteps(%q) = %v, want one step", ref, err)
	}

	checkPulumiSteps(t, steps, wantArgs)
}

// pulumiArgs returns the argument list of the preview of the stack ref.
func pulumiArgs(ref string) []string {
	return []string{"pulumi", "preview", "--non-interactive", "--stack=" + ref}
}

func checkPulumiSteps(t *testing.T, steps []job.Step, wantArgs []string) {
	t.Helper()

	if len(steps) != 1 {
		t.Fatalf("planSteps(pulumi) = %d steps, want 1", len(steps))
	}

	s := &steps[0]
	if s.Name != "preview" || !slices.Equal(s.Args, wantArgs) || s.Role != job.RoleTool ||
		s.Phase != job.PhasePlan || s.ChangesResources || s.AllowFailure || len(s.Outputs) != 0 ||
		s.Env["PULUMI_SKIP_UPDATE_CHECK"] != "true" {
		t.Errorf("step = %+v, want a plan-phase tool step named preview with args %v that changes no resource",
			*s, wantArgs)
	}

	err := job.ValidateSteps(steps)
	if err != nil {
		t.Errorf("ValidateSteps = %v, want nil", err)
	}

	// A caller that changes one result must not change the next one.
	steps[0].Args[0] = "sh"
	steps[0].Env["PULUMI_SKIP_UPDATE_CHECK"] = "0"
}

func TestPlanStepsPulumiFresh(t *testing.T) {
	t.Parallel()

	unit := testUnit(t, "pulumi", "web/prod")

	first, err := planSteps(unit)
	if err != nil {
		t.Fatal(err)
	}

	first[0].Args[0] = "sh"
	first[0].Env["PULUMI_SKIP_UPDATE_CHECK"] = "0"

	again, err := planSteps(unit)
	if err != nil || again[0].Args[0] != "pulumi" || again[0].Env["PULUMI_SKIP_UPDATE_CHECK"] != "true" {
		t.Fatalf("planSteps after a change = %+v, %v; want fresh steps", again, err)
	}
}

// fakeSnapshots serves one configuration and records the scopes it was asked for.
type fakeSnapshots struct {
	cfg    gate.Config
	err    error
	chains [][]gate.Scope
}

func (f *fakeSnapshots) Snapshot(_ context.Context, scopes []gate.Scope) (gate.Config, error) {
	f.chains = append(f.chains, scopes)

	return f.cfg, f.err
}

func configOf(gates ...gate.Gate) gate.Config {
	return gate.Config{
		Gates: gates, AccessLimits: nil, ApprovalRules: nil, OwnershipRules: nil, PathSets: nil,
		ApprovalDefaults: nil, CarryOver: nil,
	}
}

func snapshotsOf(gates ...gate.Gate) *fakeSnapshots {
	return &fakeSnapshots{cfg: configOf(gates...), err: nil, chains: nil}
}

func testGate(scope gate.Scope, id string, point gate.DecisionPoint, mode gate.Mode) gate.Gate {
	return gate.Gate{
		Scope: scope, ID: gate.ID(id), Version: 1, DecisionPoint: point, Condition: "", Unless: "",
		Outcome: gate.OutcomeDeny, Message: "", Mode: mode, OnError: "", Final: false,
		CheckedWith: gate.CheckedWith{Engine: "", Schema: gate.SchemaVersion{Subject: "", Major: 0, Minor: 0}},
		State:       "", Reads: nil,
	}
}

// gateCase is one case of TestJobGates.
type gateCase struct {
	name    string
	snaps   *fakeSnapshots
	reader  namespaceInventory
	want    []job.EnforcedGate
	wantErr error
}

func gateCases(t *testing.T) []gateCase {
	t.Helper()

	ns := gate.NamespaceScope("acme")

	unitScope, err := gate.UnitScope("acme", "opentofu", "web")
	if err != nil {
		t.Fatalf("UnitScope = %v", err)
	}

	live := inventoryOf(gateTestEntry())
	enforced := func(scope gate.Scope, id, point string) job.EnforcedGate {
		return job.EnforcedGate{Scope: scope.Key(), ID: id, Point: point}
	}

	return []gateCase{
		{"no gate", snapshotsOf(), live, nil, nil},
		{
			"an enforced gate at state.write",
			snapshotsOf(testGate(unitScope, "no-plans", gate.PointStateWrite, gate.ModeEnforce)), live,
			[]job.EnforcedGate{enforced(unitScope, "no-plans", "state.write")},
			nil,
		},
		{
			"an enforced gate at change.propose",
			snapshotsOf(testGate(ns, "review", gate.PointChangePropose, gate.ModeEnforce)), live,
			[]job.EnforcedGate{enforced(ns, "review", "change.propose")},
			nil,
		},
		{
			"a gate in audit mode",
			snapshotsOf(
				testGate(unitScope, "watch", gate.PointStateWrite, gate.ModeEvaluate),
				testGate(ns, "watch-propose", gate.PointChangePropose, gate.ModeEvaluate),
			), live, nil, nil,
		},
		{
			// Fail closed: a mode that this code does not know counts as enforced.
			"a gate with an unknown mode", snapshotsOf(testGate(ns, "odd", gate.PointStateWrite, gate.Mode(""))), live,
			[]job.EnforcedGate{enforced(ns, "odd", "state.write")},
			nil,
		},
		{
			"gates after the plan",
			snapshotsOf(
				testGate(ns, "later", gate.PointChangeApply, gate.ModeEnforce),
				testGate(ns, "planned", gate.PointChangePlanned, gate.ModeEnforce),
			), live,
			[]job.EnforcedGate{enforced(ns, "later", "change.apply"), enforced(ns, "planned", "change.planned")},
			nil,
		},
		{
			"a gate at a point that this code does not know",
			snapshotsOf(testGate(ns, "new", "change.other", gate.ModeEnforce)), live,
			[]job.EnforcedGate{enforced(ns, "new", "change.other")},
			nil,
		},
		{
			"the gates of a profile",
			snapshotsOf(
				testGate(ns, "save", gate.PointProfileSave, gate.ModeEnforce),
				testGate(ns, "open", gate.PointProfileOpen, gate.ModeEnforce),
			), live, nil, nil,
		},
		{
			"one gate of each kind",
			snapshotsOf(
				testGate(ns, "a", gate.PointStateWrite, gate.ModeEvaluate),
				testGate(ns, "b", gate.PointStateWrite, gate.ModeEnforce),
				testGate(unitScope, "c", gate.PointChangePropose, gate.ModeEnforce),
			), live,
			[]job.EnforcedGate{enforced(ns, "b", "state.write"), enforced(unitScope, "c", "change.propose")},
			nil,
		},
		{
			"the store fails", &fakeSnapshots{cfg: configOf(), err: errJobStoreDown, chains: nil}, live, nil,
			errJobStoreDown,
		},
		{
			"the inventory fails", snapshotsOf(),
			namespaceInventory{fakeInventory{entries: nil, err: errReaderDown}},
			nil, errReaderDown,
		},
	}
}

// TestMissingParts proves that the guard of the start and the guard of the claim
// name both missing parts, also with the gates off.
func TestMissingParts(t *testing.T) {
	t.Parallel()

	none := jobGates{snapshots: nil, members: inventoryFacts{reader: nil, ids: nil, deleted: nil}}

	for name, guard := range map[string]job.GateGuard{
		"start":                none,
		"claim":                claimGuard{gates: none, offReason: ""},
		"claim with gates off": claimGuard{gates: none, offReason: "off"},
	} {
		err := guard.MissingParts()
		if !errors.Is(err, job.ErrNoSource) || !errors.Is(err, job.ErrNoResourceClaim) {
			t.Errorf("%s: MissingParts = %v, want both parts", name, err)
		}
	}
}

func TestJobGates(t *testing.T) {
	t.Parallel()

	for _, tt := range gateCases(t) {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			g := jobGates{snapshots: tt.snaps, members: inventoryFacts{reader: tt.reader, ids: nil, deleted: nil}}

			got, err := g.Enforced(t.Context(), jobTestUnit(t, "acme", "web"))
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Enforced = %v, want %v", err, tt.wantErr)
				}

				return
			}

			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("Enforced = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

// scopeKeys returns the keys of the scopes that the first snapshot asked for.
func scopeKeys(snaps *fakeSnapshots) []string {
	keys := make([]string, 0, len(snaps.chains[0]))
	for _, s := range snaps.chains[0] {
		keys = append(keys, s.Key())
	}

	return keys
}

// TestJobGatesAskForTheWholeChain proves the snapshot covers the installation,
// the namespace, the collection of the unit and the unit.
func TestJobGatesAskForTheWholeChain(t *testing.T) {
	t.Parallel()

	snaps := snapshotsOf()
	g := jobGates{
		snapshots: snaps,
		members:   inventoryFacts{reader: inventoryOf(gateTestEntry()), ids: nil, deleted: nil},
	}

	if _, err := g.Enforced(t.Context(), jobTestUnit(t, "acme", "web")); err != nil {
		t.Fatalf("Enforced = %v", err)
	}

	want := []string{"installation", "namespace/acme", "collection/acme/prod", "unit/acme/opentofu/web"}
	if keys := scopeKeys(snaps); !slices.Equal(keys, want) {
		t.Fatalf("scopes = %v, want %v", keys, want)
	}

	// A unit in no collection has the shorter chain.
	snaps = snapshotsOf()
	g = jobGates{
		snapshots: snaps,
		members: inventoryFacts{
			reader:  inventoryOf(inventoryEntry("web", "ws-1")),
			ids:     nil,
			deleted: nil,
		},
	}

	if _, err := g.Enforced(t.Context(), jobTestUnit(t, "acme", "web")); err != nil || len(snaps.chains[0]) != 3 {
		t.Fatalf("Enforced = %v, scopes %d; want 3 scopes for a unit in no collection", err, len(snaps.chains[0]))
	}
}

// recordAuthorizer records the calls and answers with err.
type recordAuthorizer struct {
	calls []string
	err   error
}

func (a *recordAuthorizer) Authorize(_ context.Context, _ identity.Principal, action identity.Action,
	obj identity.Object,
) error {
	a.calls = append(a.calls, string(action)+" "+obj.String())

	return a.err
}

func (*recordAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Every(), nil
}

func adaPrincipal() identity.Principal {
	return identity.Principal{
		Subject: "ada", DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson, Credential: "",
		JobID: "",
	}
}

// TestUnitLimits proves an action on a unit goes through the access limits,
// and an action on a namespace goes through the grants alone.
func TestUnitLimits(t *testing.T) {
	t.Parallel()

	grants := &recordAuthorizer{calls: nil, err: nil}
	limited := &recordAuthorizer{calls: nil, err: identity.ErrDenied}
	a := unitLimits{grants: grants, limited: limited, known: knowsAll}

	unit := jobTestUnit(t, "acme", "web")

	err := a.Authorize(t.Context(), adaPrincipal(), identity.ActionUnitRunPlan, unit)
	if !errors.Is(err, identity.ErrDenied) || len(limited.calls) != 1 || len(grants.calls) != 0 {
		t.Fatalf("unit action = %v, limited %v, grants %v; want a refusal by the limits", err, limited.calls,
			grants.calls)
	}

	err = a.Authorize(t.Context(), adaPrincipal(), identity.ActionNamespaceManageRunners,
		identity.NamespaceObject("acme"))
	if err != nil || len(grants.calls) != 1 || len(limited.calls) != 1 {
		t.Fatalf("namespace action = %v, grants %v; want the grants alone to decide", err, grants.calls)
	}
}

// TestNewJobServiceNeedsTheGateService proves the server starts no job when it
// lacks a port, and first of all the gate service that checks the limits.
func TestNewJobServiceNeedsTheGateService(t *testing.T) {
	t.Parallel()

	var svc services

	starter, err := newJobService(svc, new(settings))
	if starter != nil || err != nil {
		t.Fatalf("newJobService with no port = %v, %v; want no service", starter, err)
	}
}

// noDenialStore is a namespace store and a gate store that has no Append, so it
// is no job.DenialAuditor.
type noDenialStore struct {
	namespaces
	gate.Store
}

// namespaces names namespace.Store, so that noDenialStore can embed it beside
// gate.Store.
type namespaces = namespace.Store

// TestNewJobServiceNeedsTheDenialAuditor proves the server starts no job when
// the namespace store cannot record a refused start. The control row has every
// other port, and the same settings build the service with the real store.
func TestNewJobServiceNeedsTheDenialAuditor(t *testing.T) {
	t.Parallel()

	st := openCollectionStore(t)
	now := time.Unix(0, 0).UTC()

	cfg := defaultSettings()
	cfg.namespaceStore = st
	cfg.jobStore = st.Jobs()
	cfg.inventoryReader = st
	cfg.runners = st.Runners()
	cfg.authorizer = identity.AdminOnly{}
	cfg.now = func() time.Time { return now }

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: cfg.now, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	gates, err := newStateWriteGates(cfg, namespaces, cfg.authorizer)
	if err != nil || gates.svc == nil {
		t.Fatalf("gate service: %v, %v", gates.svc, err)
	}

	svc := services{
		holdRelease:        nil,
		forgeSvc:           nil,
		jobReads:           nil,
		namespaces:         namespaces,
		stacks:             nil,
		updates:            nil,
		secrets:            nil,
		workspaces:         nil,
		manualLocks:        nil,
		tokens:             nil,
		collections:        nil,
		placements:         nil,
		gates:              gates.svc,
		stateWrite:         gates,
		deleted:            nil,
		claimSweeper:       nil,
		grantExpiry:        nil,
		historyExpiry:      nil,
		changeOrders:       nil,
		changeOrderExpirer: nil,
		access:             nil,
		tempAdmins:         nil,
		issuer:             nil,
	}

	starter, err := newJobService(svc, cfg)
	if starter == nil || err != nil {
		t.Fatalf("newJobService with every port = %v, %v; want a service", starter, err)
	}

	cfg.namespaceStore = noDenialStore{namespaces: st, Store: st}
	if _, ok := cfg.namespaceStore.(job.DenialAuditor); ok {
		t.Fatal("the store of the case is a job.DenialAuditor")
	}

	starter, err = newJobService(svc, cfg)
	if starter != nil || err != nil {
		t.Fatalf("newJobService with no denial auditor = %v, %v; want no service", starter, err)
	}
}

func driftRequest(unit identity.Object) job.StartRequest {
	req := plannerRequest(unit)
	req.Operation, req.Purpose = job.OperationRefresh, job.PurposeDriftCheck

	return req
}

func TestJobPlannerDriftCheck(t *testing.T) {
	t.Parallel()

	pools := poolsOf(testPool("pool-1", "acme", "ci", runner.PurposeJobs))
	p := jobPlanner{pools: pools, connections: nil}
	unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")

	spec, err := p.Plan(t.Context(), unit, new(driftRequest(unit)))
	if err != nil {
		t.Fatalf("Plan = %v", err)
	}

	if spec.Operation != job.OperationRefresh || spec.Purpose != job.PurposeDriftCheck ||
		spec.Executor != job.ExecutorRunner || spec.Pool != "pool-1" || spec.Changes() || len(spec.Steps) != 2 {
		t.Fatalf("spec = %+v, want a drift check of web on pool-1 with two steps that changes nothing", spec)
	}

	// The runner executor accepts the steps of the planner, and the phase list
	// is the plan phase alone.
	if validateErr := job.ValidateDriftSteps(spec.Steps); validateErr != nil {
		t.Fatalf("ValidateDriftSteps of the planned steps = %v", validateErr)
	}

	kinds, err := job.PhasesFor(spec.Executor, spec.Operation, spec.Purpose)
	if err != nil || !slices.Equal(kinds, []job.PhaseKind{job.PhasePlan}) {
		t.Fatalf("PhasesFor = %v, %v; want the plan phase", kinds, err)
	}
}

func TestJobPlannerDriftCheckRefusals(t *testing.T) {
	t.Parallel()

	pools := poolsOf(testPool("pool-1", "acme", "ci", runner.PurposeJobs))

	tests := []struct {
		name   string
		change func(*job.StartRequest)
		want   error
	}{
		{"a drift check of a plan", func(q *job.StartRequest) { q.Operation = job.OperationPlan }, job.ErrInvalid},
		{"a drift check of an apply", func(q *job.StartRequest) { q.Operation = job.OperationApply }, job.ErrInvalid},
		{"a refresh with no purpose", func(q *job.StartRequest) { q.Purpose = job.PurposeNone }, job.ErrUnsupported},
		{"write-back", func(q *job.StartRequest) { q.Executor = job.ExecutorWriteBack }, job.ErrUnsupported},
		{"edits", func(q *job.StartRequest) { q.Edits = []job.FileEdit{{Path: "a.json", Keys: nil}} }, job.ErrInvalid},
		{"a delivery", func(q *job.StartRequest) { q.Delivery = job.DeliveryDirectPush }, job.ErrInvalid},
		{
			"no code location",
			func(q *job.StartRequest) {
				q.Location = job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""}
			},
			job.ErrUnsupported,
		},
		{"a tool with no refresh-only plan", nil, job.ErrUnsupported},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := jobPlanner{pools: pools, connections: nil}
			unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")
			req := driftRequest(unit)

			if tt.change != nil {
				tt.change(&req)
			} else {
				pulumi, err := identity.UnitObject("pulumi", "acme", "proj/stack")
				if err != nil {
					t.Fatalf("unit object: %v", err)
				}

				unit, req.Unit = pulumi.WithUnitID("stk-1"), pulumi
			}

			if _, err := p.Plan(t.Context(), unit, &req); !errors.Is(err, tt.want) {
				t.Fatalf("Plan = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestDriftSteps(t *testing.T) {
	t.Parallel()

	steps, err := driftSteps(opentofuTool)
	if err != nil || len(steps) != 2 {
		t.Fatalf("driftSteps(opentofu) = %d steps, %v; want 2", len(steps), err)
	}

	want := [][]string{
		{"tofu", "init", "-input=false"},
		{"tofu", "plan", "-refresh-only", "-input=false", "-out=drift.tfplan"},
	}

	for i := range steps {
		checkDriftStep(t, i, &steps[i], want[i])
	}

	// A caller that changes one result must not change the next one.
	steps[1].Args[0] = "sh"
	steps[1].Env["TF_CLI_ARGS"] = "-lock=false"

	again, err := driftSteps(opentofuTool)
	if err != nil || again[1].Args[0] != "tofu" || len(again[1].Env) != 1 {
		t.Fatalf("driftSteps after a change = %+v, %v; want fresh steps", again, err)
	}

	for _, tool := range []string{"pulumi", "", "OpenTofu"} {
		if _, toolErr := driftSteps(tool); !errors.Is(toolErr, job.ErrUnsupported) {
			t.Errorf("driftSteps(%q) = %v, want ErrUnsupported", tool, toolErr)
		}
	}
}

// checkDriftStep checks that step i is a plan-phase tool step with the
// arguments want that changes nothing, sets one variable and leaves no output.
func checkDriftStep(t *testing.T, i int, s *job.Step, want []string) {
	t.Helper()

	// No step may carry -lock=false: a check keeps the default state lock.
	if !slices.Equal(s.Args, want) || slices.Contains(s.Args, "-lock=false") {
		t.Errorf("step %d args = %v, want %v with the default state lock", i, s.Args, want)
	}

	if s.Role != job.RoleTool || s.Phase != job.PhasePlan || s.ChangesResources || s.AllowFailure ||
		len(s.Outputs) != 0 {
		t.Errorf("step %d = %+v, want a plan-phase tool step that changes nothing and leaves no output", i, *s)
	}

	if !maps.Equal(s.Env, map[string]string{"TF_IN_AUTOMATION": "1"}) {
		t.Errorf("step %d env = %v, want TF_IN_AUTOMATION alone", i, s.Env)
	}
}

func TestPlanStepsPulumiRefuseHostileNamespaces(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		ns   string
	}{
		{"semicolon", "a;b"},
		{"leading dash", "-x"},
		{"two dots", ".."},
		{"one dot", "."},
		{"slash", "a/b"},
		{"space", "a b"},
		{"newline", "a\nb"},
		{"NUL", "a\x00b"},
		{"quote", `a"b`},
		{"command substitution", "$(id)"},
		{"above the length limit", strings.Repeat("a", 101)},
		{"empty", ""},
		{"non-ASCII", "caf\u00e9"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			unit, err := identity.UnitObject("pulumi", namespace.Name(tt.ns), "web/prod")
			if err != nil {
				t.Fatalf("UnitObject(%q) = %v: the namespace must reach the step", tt.ns, err)
			}

			steps, err := planSteps(unit)
			if !errors.Is(err, job.ErrInvalid) || steps != nil {
				t.Fatalf("planSteps in the namespace %q = %+v, %v; want ErrInvalid and no step", tt.ns, steps, err)
			}

			if strings.ContainsAny(err.Error(), "\n\x00") || len(err.Error()) > 400 {
				t.Errorf("error text %q holds a control character or is not bounded", err.Error())
			}
		})
	}
}

func TestPlanStepsPulumiErrorEchoIsBounded(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("pulumi", "acme", "web/"+strings.Repeat("a;", 140))
	if err != nil {
		t.Fatalf("UnitObject = %v", err)
	}

	_, err = planSteps(unit)
	if !errors.Is(err, job.ErrInvalid) || len(err.Error()) > 400 || !strings.Contains(err.Error(), "cut") {
		t.Errorf("planSteps with a long name = %v; want ErrInvalid with a bounded text that says it is cut", err)
	}
}

// fakeSettings is the unit settings store of the planner tests. It keeps one
// record for the unit web and the defaults of the namespace acme.
type fakeSettings struct {
	unitsettings.Store

	record      *unitsettings.Settings
	defaults    unitsettings.NamespaceDefaults
	getErr      error
	defaultsErr error
}

func newFakeSettings(record *unitsettings.Settings, pool string) fakeSettings {
	return fakeSettings{
		Store:  nil,
		record: record,
		defaults: unitsettings.NamespaceDefaults{
			Namespace:            "acme",
			Pool:                 pool,
			ApplyTiming:          "",
			ForbidTimingOverride: false,
			Version:              0,
			UpdatedAt:            time.Time{},
		},
		getErr:      nil,
		defaultsErr: nil,
	}
}

func (f fakeSettings) Get(context.Context, identity.Object) (unitsettings.Settings, error) {
	if f.getErr != nil {
		return unitsettings.Settings{}, f.getErr
	}

	if f.record == nil {
		return unitsettings.Settings{}, unitsettings.ErrNotFound
	}

	return *f.record, nil
}

func (f fakeSettings) Defaults(context.Context, namespace.Name) (unitsettings.NamespaceDefaults, error) {
	if f.defaultsErr != nil {
		return unitsettings.NamespaceDefaults{}, f.defaultsErr
	}

	return f.defaults, nil
}

// fakeForge keeps the connection records of the planner tests.
type fakeForge struct {
	records []forge.ConnectionRecord
	getErr  error
	listErr error
}

func (f fakeForge) GetConnection(_ context.Context, ns namespace.Name, id string) (forge.ConnectionRecord, error) {
	if f.getErr != nil {
		return forge.ConnectionRecord{}, f.getErr
	}

	for i := range f.records {
		if f.records[i].Namespace == ns && f.records[i].ID == id {
			return f.records[i], nil
		}
	}

	return forge.ConnectionRecord{}, forge.ErrConnectionNotFound
}

func (f fakeForge) ListConnections(_ context.Context, ns namespace.Name) ([]forge.ConnectionRecord, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}

	var out []forge.ConnectionRecord

	for i := range f.records {
		if f.records[i].Namespace == ns {
			out = append(out, f.records[i])
		}
	}

	return out, nil
}

func forgeFailing(getErr, listErr error) fakeForge {
	return fakeForge{records: nil, getErr: getErr, listErr: listErr}
}

func settingsFailing(record *unitsettings.Settings, getErr, defaultsErr error) fakeSettings {
	fs := newFakeSettings(record, "")
	fs.getErr = getErr
	fs.defaultsErr = defaultsErr

	return fs
}

func forgeRecord(ns, id string, isDefault bool) forge.ConnectionRecord {
	return forge.ConnectionRecord{
		CreatedAt: time.Time{}, UpdatedAt: time.Time{}, Namespace: namespace.Name(ns), ID: id, Kind: "", Auth: "",
		Scope: "", InstallationID: "", Version: 1, Push: false, Default: isDefault,
	}
}

func plannerLocation(conn, repo, ref, dir string) job.Location {
	return job.Location{Connection: conn, Repository: repo, Ref: ref, Directory: dir, Revision: ""}
}

func unitRecord(pool string, loc job.Location) *unitsettings.Settings {
	return &unitsettings.Settings{
		Execution: unitsettings.Execution{Source: "", Profile: ""},
		Unit:      identity.Object{}, Executor: "", Pool: pool,
		CodeLocation: unitsettings.CodeLocation{
			Connection: loc.Connection, Repository: loc.Repository, Ref: loc.Ref, Directory: loc.Directory,
		},
		WriteBack:      unitsettings.WriteBack{Delivery: "", Files: nil},
		ReviewRequests: unitsettings.ReviewRequests{Enabled: false}, ApplyTiming: "",
		Steps: nil, Version: 1, UpdatedAt: time.Time{},
		Approved: unitsettings.ApprovedLocation{Connection: "", Repository: ""}, Approval: nil,
	}
}

func newSettingsPlanner(pools fakePools, conns fakeForge, record *unitsettings.Settings, pool string) settingsPlanner {
	return settingsPlanner{
		base:        jobPlanner{pools: pools, connections: storeConnections{connections: conns}},
		settings:    newFakeSettings(record, pool),
		connections: conns,
	}
}

func TestSettingsPlannerLocation(t *testing.T) {
	t.Parallel()

	pools := poolsOf(
		testPool("pool-1", "acme", "ci", runner.PurposeJobs), testPool("pool-2", "acme", "deploy", runner.PurposeJobs),
	)
	conns := fakeForge{records: []forge.ConnectionRecord{
		forgeRecord("acme", "conn-1", true), forgeRecord("other", "conn-2", true), forgeRecord("acme", "conn-3", false),
	}, getErr: nil, listErr: nil}
	zero := plannerLocation("", "", "", "")
	cleared := func(q *job.StartRequest) { q.Location = zero }
	unitLoc := plannerLocation("conn-3", "acme/unit-repo", "dev", "unit-dir")

	tests := []struct {
		name       string
		record     *unitsettings.Settings
		change     func(*job.StartRequest)
		wantLoc    job.Location
		wantPool   string
		wantSource job.LocationSource
		wantErr    error
	}{
		{
			"the unit location and pool",
			unitRecord("pool-2", unitLoc), cleared,
			unitLoc, "pool-2", job.LocationSourceUnit, nil,
		},
		{
			"the namespace default connection and pool",
			unitRecord("", plannerLocation("", "acme/unit-repo", "dev", "")), cleared,
			plannerLocation("conn-1", "acme/unit-repo", "dev", ""), "pool-1", job.LocationSourceNamespace, nil,
		},
		{
			"a request location and pool win",
			unitRecord("pool-2", unitLoc),
			func(q *job.StartRequest) { q.Pool = "ci" },
			plannerLocation("", "acme/infra", "main", "net"), "pool-1", job.LocationSourceRequest, nil,
		},
		{
			"a request with only a revision",
			unitRecord("pool-2", unitLoc),
			func(q *job.StartRequest) {
				q.Location = job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: "abcdef0"}
			},
			zero, "", "", job.ErrInvalid,
		},
		{"no setting and no request location", nil, cleared, zero, "", "", job.ErrUnsupported},
		{
			"a request connection of another namespace", nil,
			func(q *job.StartRequest) { q.Location.Connection = "conn-2" }, zero, "", "", identity.ErrDenied,
		},
		{
			"an unknown request connection", nil, func(q *job.StartRequest) { q.Location.Connection = "nope" },
			zero, "", "", identity.ErrDenied,
		},
		{
			"a unit connection of another namespace",
			unitRecord("", plannerLocation("conn-2", "acme/unit-repo", "dev", "")), cleared, zero, "", "",
			identity.ErrDenied,
		},
		{
			"a unit pool that is no job pool",
			unitRecord("pool-9", plannerLocation("", "acme/unit-repo", "dev", "")), cleared, zero, "", "",
			runner.ErrPoolRequired,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := newSettingsPlanner(pools, conns, tt.record, "pool-1")
			unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")
			req := plannerRequest(unit)
			tt.change(&req)

			spec, err := p.Plan(t.Context(), unit, &req)
			if tt.wantErr != nil {
				checkPlanRefusal(t, err, tt.wantErr)

				return
			}

			if err != nil {
				t.Fatalf("Plan = %v", err)
			}

			if spec.Location != tt.wantLoc || spec.Pool != tt.wantPool || spec.LocationSource != tt.wantSource {
				t.Fatalf("spec location %+v pool %q source %q, want %+v pool %q source %q",
					spec.Location, spec.Pool, spec.LocationSource, tt.wantLoc, tt.wantPool, tt.wantSource)
			}
		})
	}
}

// TestSettingsPlannerRefusalsMatch proves that a connection of another
// namespace and a connection that does not exist give the same answer.
func TestSettingsPlannerRefusalsMatch(t *testing.T) {
	t.Parallel()

	conns := fakeForge{
		records: []forge.ConnectionRecord{forgeRecord("other", "conn-2", true)}, getErr: nil, listErr: nil,
	}
	pools := poolsOf(testPool("pool-1", "acme", "ci", runner.PurposeJobs))
	p := newSettingsPlanner(pools, conns, nil, "")
	unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")

	answer := func(id string) string {
		req := plannerRequest(unit)
		req.Location.Connection = id

		_, err := p.Plan(t.Context(), unit, &req)
		if !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("Plan(%q) = %v, want ErrDenied", id, err)
		}

		return err.Error()
	}

	if foreign, unknown := answer("conn-2"), answer("nope"); foreign != unknown {
		t.Fatalf("answers differ: %q and %q", foreign, unknown)
	}
}

// TestSettingsPlannerFailsClosed proves that a store that fails gives that
// error and no spec, and that a request which names a full location reads no
// connection list.
func TestSettingsPlannerFailsClosed(t *testing.T) {
	t.Parallel()

	pools := poolsOf(testPool("pool-1", "acme", "ci", runner.PurposeJobs))
	record := unitRecord("", plannerLocation("", "acme/unit-repo", "dev", ""))
	cleared := func(q *job.StartRequest) { q.Location = plannerLocation("", "", "", "") }
	named := func(q *job.StartRequest) { q.Location.Connection = "conn-1" }

	tests := []struct {
		name     string
		conns    fakeForge
		settings fakeSettings
		change   func(*job.StartRequest)
		wantErr  error
	}{
		{
			"the unit settings read fails", forgeFailing(nil, nil), settingsFailing(nil, errJobStoreDown, nil), cleared,
			errJobStoreDown,
		},
		{
			"the defaults read fails", forgeFailing(nil, nil), settingsFailing(record, nil, errJobStoreDown), cleared,
			errJobStoreDown,
		},
		{
			"the connection list fails", forgeFailing(nil, errJobStoreDown), settingsFailing(record, nil, nil), cleared,
			errJobStoreDown,
		},
		{
			"the connection lookup fails", forgeFailing(errJobStoreDown, nil), settingsFailing(record, nil, nil), named,
			errJobStoreDown,
		},
		{
			"a location and no pool, settings store down", forgeFailing(nil, nil),
			settingsFailing(nil, errJobStoreDown, nil),
			func(*job.StartRequest) {}, errJobStoreDown,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := settingsPlanner{
				base:        jobPlanner{pools: pools, connections: storeConnections{connections: tt.conns}},
				settings:    tt.settings,
				connections: tt.conns,
			}
			unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")
			req := plannerRequest(unit)
			tt.change(&req)

			spec, err := p.Plan(t.Context(), unit, &req)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Plan = %v, want %v", err, tt.wantErr)
			}

			if spec.Pool != "" || len(spec.Steps) != 0 {
				t.Fatalf("spec = %+v, want no spec", spec)
			}
		})
	}

	// A full location and a pool: the connection list is not read.
	p := settingsPlanner{
		base:        jobPlanner{pools: pools, connections: nil},
		settings:    newFakeSettings(nil, ""),
		connections: fakeForge{records: nil, getErr: nil, listErr: errJobStoreDown},
	}
	unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")
	req := plannerRequest(unit)

	_, err := p.Plan(t.Context(), unit, &req)
	if err != nil {
		t.Fatalf("Plan with a location and the default pool = %v, want no read of the connections", err)
	}
}

func TestReconcileLiveDefault(t *testing.T) {
	t.Parallel()
	env := artifactWiring(t)
	env.cfg.authorizer = allowAllAuthorizer{}
	env.cfg.durableStore = env.store.DurableOperations()
	unit := seedUnit(t, env.store, env.ns, "opentofu", "network")
	units := jobUnits{facts: newInventoryFacts(env.cfg)}
	live, err := units.Unit(t.Context(), unit)
	if err != nil {
		t.Fatal(err)
	}
	var logRef job.LogRef
	j := artifactRouteJobValue(t, env.ns.Name, logRef)
	j.Spec.Operation = job.OperationApply
	j.Spec.Unit = live
	j.Current = 1
	var phase job.Phase
	phase.Kind = job.PhaseApply
	j.Phases = append(j.Phases, phase)
	created, _, err := env.cfg.jobStore.Create(t.Context(), j, nil, env.ns.Fence(), nil)
	env.cfg.now = func() time.Time { return created.CreatedAt }
	if err != nil {
		t.Fatal(err)
	}
	var d gate.ApprovalDefault
	d.Scope = gate.NamespaceScope(env.ns.Name)
	d.Count = 2
	e := nsChange(env.ns.CreatedAt, env.ns.Name, "approval-default")
	if _, err = env.store.Settings().PutApprovalDefault(t.Context(), d, 0, env.ns.Fence(), e); err != nil {
		t.Fatal(err)
	}
	r, err := newJobReconciler(env.svc, env.cfg)
	if err != nil || r == nil {
		t.Fatalf("newJobReconciler: %v", err)
	}
	res, err := r.Reconcile(t.Context())
	if err != nil || res.Gated != 1 || res.Dispatched != 0 {
		t.Fatalf("recheck: %+v %v", res, err)
	}
	got, err := env.cfg.jobStore.Get(t.Context(), j.ID)
	if err != nil || got.State != job.StateAwaitingApproval {
		t.Fatalf("wait: %v %v", got.State, err)
	}
	checkLiveDefault(t, &got.Phases[1])
}

func checkLiveDefault(t *testing.T, p *job.Phase) {
	t.Helper()
	if p.Operation != "" || len(p.Gates) != 1 || p.Gates[0].Name != "default" || p.Gates[0].Approvals != 2 ||
		!p.Gates[0].BindPlan {
		t.Fatal("missing plan-bound default")
	}
}

func TestQueuedMembershipRefusesWrongUnit(t *testing.T) {
	t.Parallel()
	unit := jobTestUnit(t, "acme", "web").WithUnitID("unt-abc")
	for _, tc := range []struct {
		name string
		edit func(*inventory.Entry)
	}{
		{"namespace", func(e *inventory.Entry) { e.Namespace = "other" }},
		{"tool", func(e *inventory.Entry) { e.Tool = "pulumi" }},
		{"ID", func(e *inventory.Entry) { e.UnitID = "unt-other" }},
		{"ID of a new unit with the same name", func(e *inventory.Entry) { e.UnitID, e.Name = "unt-new", "web" }},
		{"collection", func(e *inventory.Entry) { e.Collection = "bad\nname" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var inv wrongEntryInventory
			inv.entry = inventoryEntry("web", "unt-abc")
			tc.edit(&inv.entry)
			m := queuedMembership{reader: inv}
			col, err := m.Collection(t.Context(), unit)
			if err == nil || errors.Is(err, gate.ErrNotFound) || col != "" {
				t.Fatal("accepted a foreign or malformed inventory row")
			}
		})
	}
}

func TestQueuedRecheckRefusesAnotherNamespace(t *testing.T) {
	t.Parallel()
	env := artifactWiring(t)
	unit := seedUnit(t, env.store, env.ns, "opentofu", "network")
	units := jobUnits{facts: newInventoryFacts(env.cfg)}
	live, err := units.Unit(t.Context(), unit)
	if err != nil {
		t.Fatal(err)
	}
	recheck, err := queuedRecheck(env.svc, env.cfg)
	if err != nil || recheck == nil {
		t.Fatalf("queuedRecheck: %v", err)
	}
	var logRef job.LogRef
	j := artifactRouteJobValue(t, env.ns.Name, logRef)
	j.Spec.Operation = job.OperationApply
	j.Spec.Unit = live
	j.NamespaceID = env.ns.ID
	if _, err = recheck(t.Context(), &j); err != nil {
		t.Fatalf("same namespace: %v", err)
	}
	// A namespace that was removed and made again has the same name and a
	// new ID. The defaults of the new namespace do not apply to the job.
	j.NamespaceID = "nsp-other"
	if _, err = recheck(t.Context(), &j); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("other namespace ID: %v", err)
	}
	j.NamespaceID = ""
	if _, err = recheck(t.Context(), &j); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("no namespace ID: %v", err)
	}
	other, err := identity.UnitObject("opentofu", "missing", "network")
	if err != nil {
		t.Fatal(err)
	}
	j.NamespaceID = env.ns.ID
	j.Spec.Unit = other.WithUnitID(live.UnitID())
	if _, err = recheck(t.Context(), &j); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("missing namespace: %v", err)
	}
}

func TestSameJobNamespace(t *testing.T) {
	t.Parallel()
	unit := jobTestUnit(t, "acme", "web").WithUnitID("unt-abc")
	var j job.Job
	j.NamespaceID = "nsp-acme"
	j.Spec.Unit = unit
	for _, tc := range []struct {
		name string
		id   namespace.ID
		ns   namespace.Name
		job  namespace.ID
		want bool
	}{
		{"same", "nsp-acme", "acme", "nsp-acme", true},
		{"other ID", "nsp-other", "acme", "nsp-acme", false},
		{"other name", "nsp-acme", "other", "nsp-acme", false},
		{"empty IDs", "", "acme", "", false},
	} {
		var ns namespace.Namespace
		ns.ID, ns.Name = tc.id, tc.ns
		x := j
		x.NamespaceID = tc.job
		if got := sameJobNamespace(&ns, &x); got != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

type startSettings struct {
	unitsettings.Store

	reads int
}

func (s *startSettings) Get(ctx context.Context, unit identity.Object) (unitsettings.Settings, error) {
	s.reads++
	return s.Store.Get(ctx, unit)
}

type startConnections struct {
	forge.Store

	reads int
}

func (s *startConnections) ListConnections(ctx context.Context, ns namespace.Name) ([]forge.ConnectionRecord, error) {
	s.reads++
	return s.Store.ListConnections(ctx, ns)
}

// TestStartResolvesFromSettings uses a planner who may run a plan but
// cannot choose a pool or a code location. Two job pools rule out a
// successful start by the single-pool fallback.
func TestStartResolvesFromSettings(t *testing.T) {
	t.Parallel()
	const base = `{"unit":{"tool":"opentofu","name":"net"},"operation":"plan"`
	for _, tc := range []struct {
		name, extra string
		status      int
		action      string
	}{
		{"viewer", "", http.StatusForbidden, "unit:run-plan"},
		{"stored", "", http.StatusCreated, "unit:run-plan"},
		{"pool", `,"pool":"prod"`, http.StatusForbidden, "namespace:manage-runners"},
		{"location", `,"location":{"repository":"acme/canary","ref":"main"}`, http.StatusForbidden, "unit:define-steps"},
		{"missing", "", http.StatusUnprocessableEntity, "unit:run-plan"},
		{"locked", "", http.StatusCreated, "unit:run-plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := artifactWiring(t)
			unit, pool := seedStartSettings(t, &env, tc.name)
			settings := &startSettings{Store: env.store.UnitSettings(), reads: 0}
			runners := &scheduleRunners{RunnerStores: env.cfg.runners, reads: 0}
			connections := &startConnections{Store: env.store.GitHost(), reads: 0}
			env.cfg.runners = runners
			env.cfg.unitSettingsStore = settings
			env.cfg.gitHost.store = connections
			handler := settingsStartHandler(t, &env, unit, tc.name)
			before := len(scheduleEntries(t, &env))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/api/dustpan/v1/namespaces/acme/jobs", strings.NewReader(base+tc.extra+"}"))
			req.Header.Set("Authorization", "token "+artifactRouteToken)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d", rec.Code, tc.status)
			}
			checkStartReads(t, tc.name, settings.reads, runners.reads, connections.reads)
			checkStartRows(t, &env, unit, pool, tc.name)
			if tc.status != http.StatusCreated {
				checkStartRefusal(t, &env, before, rec, tc.action)
			}
		})
	}
}

func checkStartReads(t *testing.T, scenario string, settings, pools, connections int) {
	t.Helper()
	if (scenario == "pool" || scenario == "location" || scenario == "viewer") &&
		(settings != 0 || pools != 0 || connections != 0) {
		t.Error("denied start reached a protected lookup")
	}
	if scenario == "stored" && (settings == 0 || pools == 0 || connections == 0) {
		t.Error("stored start did not exercise all lookup counters")
	}
}

func settingsStartHandler(t *testing.T, env *artifactEnv, unit identity.Object, scenario string) http.Handler {
	t.Helper()
	env.cfg.watch = newWorkerWatch(env.cfg)
	env.cfg.settingsConfig = settingsConfig{
		store:        env.store.SettingStore(),
		declarations: access.SettingDeclarations(),
		static:       nil,
	}
	grants := wireAccess(t, env.cfg)
	if scenario == "viewer" {
		createPrincipals(t, env.store, env.ns.CreatedAt, "alice")
		env.cfg.authenticator = subjectAuthenticator{subject: "alice"}
		in := access.GrantInput{
			Object: identity.NamespaceObject(env.ns.Name), Role: access.RoleViewer, ExpiresAt: nil,
			Subject: access.Subject{Kind: access.SubjectPrincipal, ID: "prn-alice"},
		}
		change := nsChange(env.ns.CreatedAt, env.ns.Name, "grant:viewer")
		if _, err := grants.Grant(t.Context(), change, driftActor().Principal, in); err != nil {
			t.Fatal(err)
		}
	} else {
		grantApplyTestPlanner(t, env, grants, unit)
	}
	starter, err := newJobService(env.svc, env.cfg)
	if err != nil || starter == nil {
		t.Fatalf("service: %v", err)
	}
	h, err := newJobsHandler(env.svc, env.cfg, func() {}, starter)
	if err != nil || h == nil {
		t.Fatalf("handler: %v", err)
	}
	return h
}

func checkStartRefusal(t *testing.T, env *artifactEnv, before int, rec *httptest.ResponseRecorder, action string) {
	t.Helper()
	const route = " on POST /api/dustpan/v1/namespaces/{namespace}/jobs"
	object, kind := "opentofu:acme/net", "unit"
	if action == "namespace:manage-runners" {
		object, kind = "acme", "namespace"
	}
	reason := "denied by policy"
	want := fmt.Sprintf(`{"message":"forbidden: you need the action %s on this %s",`+
		`"code":403,"errorCode":"access.denied","errorArgs":{"action":"%s","objectKind":"%s"}}`, action, kind, action, kind)
	if rec.Code == http.StatusUnprocessableEntity {
		reason = "the server cannot start this job"
		want = `{"message":"the unit has no code location; name one in the request","code":422,"errorCode":"job.unsupported"}`
	}
	if strings.TrimSpace(rec.Body.String()) != want || rec.Header().Get("ETag") != "" ||
		rec.Header().Get("Location") != "" {
		t.Error("unexpected refusal body or success headers")
	}
	entries := scheduleEntries(t, env)
	if len(entries) != before+1 {
		t.Fatalf("got %d audit entries, want one", len(entries)-before)
	}
	e := entries[0]
	if e.Namespace != env.ns.Name || e.Action != action || e.Object != object || e.Outcome != audit.OutcomeDenied ||
		e.Reason != reason+route {
		t.Error("wrong refusal audit scope or reason")
	}
}

func checkStartRows(t *testing.T, env *artifactEnv, unit identity.Object, pool, scenario string) {
	t.Helper()
	var filter job.Filter
	filter.Namespace = env.ns.Name
	page, err := env.store.Jobs().List(t.Context(), filter)
	if err != nil || len(page.Damaged) != 0 {
		t.Fatal("cannot read jobs")
	}
	dispatch := startDispatch(t, env, scenario)
	if scenario != "stored" && scenario != "locked" {
		if len(page.Jobs) != 0 {
			t.Fatal("refusal created a job")
		}
		return
	}
	if len(page.Jobs) != 1 {
		t.Fatal("want one job")
	}
	j := page.Jobs[0]
	if j.Spec.Unit != unit || j.Spec.Pool != pool ||
		j.Spec.Location != plannerLocation("", "acme/project", "main", "net") ||
		j.Spec.LocationSource != job.LocationSourceUnit ||
		!slices.Equal(j.Spec.Defaulted, []string{job.DefaultedPool, job.DefaultedLocation}) {
		t.Error("job did not preserve the unit, pool, location and their sources")
	}
	checkStartPhase(t, &j, scenario, dispatch)
}

func startDispatch(t *testing.T, env *artifactEnv, scenario string) string {
	t.Helper()
	ops, err := env.store.DurableOperations().List(t.Context(), durable.Filter{Kind: "", States: nil, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if scenario != "stored" && len(ops) != 0 {
		t.Fatal("unexpected dispatch")
	}
	if scenario != "stored" {
		return ""
	}
	if len(ops) != 1 || ops[0].ID == "" {
		t.Fatal("want one durable operation")
	}
	return string(ops[0].ID)
}

func checkStartPhase(t *testing.T, j *job.Job, scenario, dispatch string) {
	t.Helper()
	if len(j.Phases) == 0 {
		t.Fatal("missing job phase")
	}
	if scenario == "locked" {
		if j.State != job.StateQueued || j.Wait != job.WaitLocked || j.Phases[0].Operation != "" {
			t.Error("want queued job waiting for unlock")
		}
	} else if j.State != job.StateDispatched || j.Phases[0].Operation != dispatch {
		t.Error("want one dispatch for this job")
	}
}

func seedStartSettings(t *testing.T, env *artifactEnv, scenario string) (identity.Object, string) {
	t.Helper()
	ctx, ns := t.Context(), env.ns
	ref := seedUnit(t, env.store, ns, "opentofu", "net")
	unit, err := (jobUnits{facts: newInventoryFacts(env.cfg)}).Unit(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	createJobPool(t, env.cfg.runners, ns, ns.CreatedAt)
	pools, err := env.cfg.runners.Pools(ctx, ns.Name)
	if err != nil || len(pools) != 1 {
		t.Fatal("want one pool")
	}
	other := pools[0]
	other.ID, other.Name = "", "selected"
	pool, err := env.cfg.runners.CreatePool(ctx, other, ns.Fence(), nil)
	if err != nil {
		t.Fatal(err)
	}
	loc := plannerLocation("", "acme/project", "main", "net")
	if scenario == "missing" {
		loc = plannerLocation("", "", "", "")
	}
	record := unitRecord(pool.ID, loc)
	record.Unit, record.UpdatedAt = unit, ns.CreatedAt
	_, err = env.store.UnitSettings().Put(ctx, record, 0, ns.Fence(), nsChange(ns.CreatedAt, ns.Name, "settings"))
	if err != nil {
		t.Fatal(err)
	}
	if scenario == "locked" {
		target := manuallock.UnitTarget(
			collection.UnitRef{Namespace: ns.Name, Tool: unit.Tool(), Name: unit.UnitName()},
		)
		lock := manuallock.Lock{Since: ns.CreatedAt, Target: target, Holder: "bob", Reason: "maintenance"}
		if err := env.store.PutLock(ctx, lock, ns.Fence(), nsChange(ns.CreatedAt, ns.Name, "lock")); err != nil {
			t.Fatal(err)
		}
	}
	return unit, pool.ID
}
