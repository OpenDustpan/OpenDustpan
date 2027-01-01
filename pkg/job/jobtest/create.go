package jobtest

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func testCreateGet(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	stored := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)

	if stored.State != job.StateQueued || stored.Version < 1 || stored.CreatedAt.IsZero() {
		t.Fatalf("Create = state %s, version %d, created %v; want queued, a version and a time",
			stored.State, stored.Version, stored.CreatedAt)
	}

	got, err := h.Jobs.Get(t.Context(), stored.ID)
	if err != nil {
		t.Fatalf("Get = %v", err)
	}

	if got.ID != stored.ID || got.Spec.Unit.String() != f.unit.String() || len(got.Phases) != 1 ||
		got.Spec.Steps[0].Args[0] != "tofu" || !reflect.DeepEqual(got.Spec.Profiles, testPins(f.unit)) || got.Source != job.SourceAPI {
		t.Fatalf("Get = %+v, want the stored job with source %s", got, job.SourceAPI)
	}
}

func testCreateTrigger(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	withRef := newJob(f.unit, job.OperationPlan, "")
	withRef.Trigger = &job.TriggerRef{ID: "trg-1", Saver: "user:ada"}
	withRef.Source = job.SourceTrigger

	plain := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	stored := create(t, h, f, withRef, nil)

	for _, tt := range []struct {
		name string
		id   job.ID
		want *job.TriggerRef
	}{
		{"a job that a trigger started", stored.ID, &job.TriggerRef{ID: "trg-1", Saver: "user:ada"}},
		{"a job that no trigger started", plain.ID, nil},
	} {
		got, err := h.Jobs.Get(t.Context(), tt.id)
		if err != nil {
			t.Fatalf("%s: Get = %v", tt.name, err)
		}

		if (got.Trigger == nil) != (tt.want == nil) || (tt.want != nil && *got.Trigger != *tt.want) {
			t.Errorf("%s: trigger = %+v, want %+v", tt.name, got.Trigger, tt.want)
		}
	}
}

// testCreateDefaulted proves that a job keeps the list of the values that the
// request did not give, and that a job with no list reads back with none.
func testCreateDefaulted(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for _, tt := range []struct {
		name string
		list []string
	}{
		{"nothing defaulted", nil},
		{"the pool", []string{"pool"}},
		{"both", []string{"pool", "location"}},
	} {
		j := newJob(f.unit, job.OperationPlan, "")
		j.Spec.Defaulted = tt.list

		stored := create(t, h, f, j, nil)

		got, err := h.Jobs.Get(t.Context(), stored.ID)
		if err != nil {
			t.Fatalf("%s: Get = %v", tt.name, err)
		}

		if !slices.Equal(got.Spec.Defaulted, tt.list) {
			t.Errorf("%s: Spec.Defaulted = %v, want %v", tt.name, got.Spec.Defaulted, tt.list)
		}
	}
}

func testGetUnknown(t *testing.T, h Harness) {
	t.Helper()

	if _, err := h.Jobs.Get(t.Context(), "job-unknown"); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("Get = %v, want ErrNotFound", err)
	}
}

func testCreateKeyOnce(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-1"), nil)

	again, created, err := h.Jobs.Create(t.Context(), *newJob(f.unit, job.OperationPlan, "start-1"), nil, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("second Create = %s, created %v, error %v; want %s", again.ID, created, err, first.ID)
	}
}

func testCreateKeyConflict(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	create(t, h, f, newJob(f.unit, job.OperationPlan, "start-1"), nil)

	_, _, err := h.Jobs.Create(t.Context(), *newJob(f.unit, job.OperationApply, "start-1"), nil, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunApply)})
	if !errors.Is(err, job.ErrKeyConflict) {
		t.Fatalf("Create with another spec = %v, want ErrKeyConflict", err)
	}
}

// testCreateKeyOtherLabels proves that the store compares the required labels
// of the spec: the same key and the same request hash with other required
// labels conflict, and the same labels give the first job again.
//
// Defense in depth: the request hash holds the labels too. The jobs of this
// test have one hash, so the store does not rely on it.
func testCreateKeyOtherLabels(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	withLabels := func(labels map[string]string) *job.Job {
		t.Helper()

		j := newJob(f.unit, job.OperationPlan, "start-1")
		j.RequestHash = hashA

		spec, err := j.Spec.WithRequiredLabels(labels)
		if err != nil {
			t.Fatalf("WithRequiredLabels = %v", err)
		}

		j.Spec = spec

		return j
	}

	stored := create(t, h, f, withLabels(map[string]string{labelGPU: labelA100}), nil)

	again, created, err := h.Jobs.Create(t.Context(), *withLabels(map[string]string{labelGPU: labelA100}), nil, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if err != nil || created || again.ID != stored.ID {
		t.Fatalf("Create with the same labels = %s, created %v, error %v; want the first job %s", again.ID, created,
			err, stored.ID)
	}

	for name, labels := range map[string]map[string]string{
		"another value": {labelGPU: "h100"},
		"one more":      {labelGPU: labelA100, labelRegion: regionEU},
		"none":          nil,
	} {
		_, _, err = h.Jobs.Create(t.Context(), *withLabels(labels), nil, f.fence,
			[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
		if !errors.Is(err, job.ErrKeyConflict) {
			t.Fatalf("Create with %s = %v, want ErrKeyConflict", name, err)
		}
	}
}

// testCreateKeyOtherPins proves that a retry of a start after a new revision of
// a profile gives the first job with its first pins.
func testCreateKeyOtherPins(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := newJob(f.unit, job.OperationPlan, "start-1")
	first.RequestHash = hashA
	stored := create(t, h, f, first, nil)

	next := newJob(f.unit, job.OperationPlan, "start-1")
	next.RequestHash = hashA
	next.Spec.Profiles = next.Spec.Profiles[:1]

	again, created, err := h.Jobs.Create(t.Context(), *next, nil, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if err != nil || created || again.ID != stored.ID || !reflect.DeepEqual(again.Spec.Profiles, testPins(f.unit)) {
		t.Fatalf("Create with other pins = %s, created %v, error %v; want the first job %s with its pins",
			again.ID, created, err, stored.ID)
	}
}

// testCreateForeignPins proves that the store refuses pins that no start makes:
// a stored job with such a pin could open a profile of another unit, and no
// read would accept the row.
func testCreateForeignPins(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	if f.unit.UnitID() == "" {
		t.Fatal("the unit of the harness has no stable ID")
	}

	pin := func(object identity.Object) job.ProfilePin {
		return mustPin(&job.ProfilePinParams{
			Attachment: "pat-9", Authority: "prn-base", Object: object,
			Root: job.ProfileRevision{ID: baseProfile, Name: "base", Revision: 1}, Reads: nil,
		})
	}

	for name, pins := range map[string][]job.ProfilePin{
		"the namespace victim":  {pin(identity.NamespaceObject("victim"))},
		"the unit ws-victim":    {pin(f.unit.WithUnitID("ws-victim"))},
		"a pin with no content": make([]job.ProfilePin, 1),
		"one attachment twice":  {pin(f.unit), pin(f.unit)},
	} {
		j := newJob(f.unit, job.OperationPlan, "")
		j.Spec.Profiles = pins

		_, created, err := h.Jobs.Create(t.Context(), *j, nil, f.fence,
			[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
		if created || !errors.Is(err, job.ErrInvalid) {
			t.Errorf("Create with %s = created %v, error %v; want ErrInvalid", name, created, err)
		}

		if _, getErr := h.Jobs.Get(t.Context(), j.ID); !errors.Is(getErr, job.ErrNotFound) {
			t.Errorf("Get after a refused create with %s = %v, want ErrNotFound", name, getErr)
		}
	}
}

// hashA and hashB are two request hashes.
const (
	hashA = "hash-a"
	hashB = "hash-b"
)

func testCreateKeyHashConflict(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := newJob(f.unit, job.OperationPlan, "start-1")
	first.RequestHash = hashA
	stored := create(t, h, f, first, nil)

	same := newJob(f.unit, job.OperationPlan, "start-1")
	same.RequestHash = hashA

	again, created, err := h.Jobs.Create(t.Context(), *same, nil, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if err != nil || created || again.ID != stored.ID || again.RequestHash != hashA {
		t.Fatalf("Create with the same hash = %s, created %v, error %v; want the first job %s", again.ID, created, err,
			stored.ID)
	}

	other := newJob(f.unit, job.OperationPlan, "start-1")
	other.RequestHash = hashB

	_, _, err = h.Jobs.Create(t.Context(), *other, nil, f.fence, []audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if !errors.Is(err, job.ErrKeyConflict) {
		t.Fatalf("Create with the same spec and another hash = %v, want ErrKeyConflict", err)
	}
}

func testCreateAwaitingApproval(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationPlan, "")
	j.State = job.StateAwaitingApproval
	stored := create(t, h, f, j, nil)

	if stored.State != job.StateAwaitingApproval || stored.Wait != job.WaitNone {
		t.Fatalf("Create = state %s, wait %q; want awaiting-approval with no wait", stored.State, stored.Wait)
	}

	got, err := h.Jobs.Get(t.Context(), stored.ID)
	if err != nil || got.State != job.StateAwaitingApproval {
		t.Fatalf("Get = state %s, error %v; want awaiting-approval", got.State, err)
	}

	// A job that waits for approval has no dispatch.
	d := newJob(f.unit, job.OperationPlan, "")
	d.State = job.StateAwaitingApproval

	_, _, err = h.Jobs.Create(t.Context(), *d, dispatchOf(d), f.fence, nil)
	if !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("Create awaiting-approval with a dispatch = %v, want ErrInvalid", err)
	}
}

func testCreateBadState(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for _, state := range []job.State{job.StateRunning, job.StateSucceeded, job.StateDispatched, ""} {
		j := newJob(f.unit, job.OperationPlan, "")
		j.State = state

		_, _, err := h.Jobs.Create(t.Context(), *j, nil, f.fence, nil)
		if !errors.Is(err, job.ErrInvalid) {
			t.Errorf("Create in state %q = %v, want ErrInvalid", state, err)
		}
	}
}

func testCreateDispatch(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationPlan, "")
	stored := create(t, h, f, j, dispatchOf(j))

	if stored.State != job.StateDispatched || stored.Phases[0].Operation == "" {
		t.Fatalf("Create = state %s, operation %q; want dispatched with an operation",
			stored.State, stored.Phases[0].Operation)
	}

	op, err := h.Durable.Get(t.Context(), durable.ID(stored.Phases[0].Operation))
	if err != nil || op.Key != job.PhaseKey(j.ID, 0) || op.Kind != job.RunnerKind(j.Spec.Pool) {
		t.Fatalf("durable Get = %+v, %v; want the operation of phase 0", op, err)
	}
}

func testUnexpectedAssignmentVersion(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationPlan, "")
	d := dispatchOf(j)
	d.Version = job.FileSetAssignmentVersion

	if _, _, err := h.Jobs.Create(t.Context(), *j, d, f.fence, nil); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("ordinary job at the file set version = %v, want invalid", err)
	}
}

func testDispatchVersionConflict(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationPlan, "")
	j.Spec.Location = job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""}
	j.Spec.LocationSource = ""
	const (
		manifestBytes, tarBytes         = 60, 1024
		maxManifest, maxTar             = 100, 2048
		maxContent, maxFile, maxEntries = 800, 500, 5
	)
	files := &job.FileSet{
		Digest: suiteDigest, ManifestSize: manifestBytes, TarSize: tarBytes,
		Limits: job.FileSetLimits{
			Manifest: maxManifest, Tar: maxTar, Content: maxContent, File: maxFile, Entries: maxEntries,
		},
	}

	spec, err := j.Spec.WithRunInputs(files, nil)
	if err != nil {
		t.Fatal(err)
	}

	j.Spec = spec
	d := dispatchOf(j)
	if _, _, err = h.Durable.Start(t.Context(), *d); err != nil {
		t.Fatal(err)
	}

	if _, _, err = h.Jobs.Create(t.Context(), *j, d, f.fence, nil); !errors.Is(err, durable.ErrKeyConflict) {
		t.Fatalf("create with an older operation = %v, want a key conflict", err)
	}

	if _, err = h.Jobs.Get(t.Context(), j.ID); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("job after conflict = %v, want no job", err)
	}
}

func testCreateUnitBusy(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	runApplyPhase(t, h, f)

	j := newJob(f.unit, job.OperationRefresh, "")

	_, _, err := h.Jobs.Create(t.Context(), *j, dispatchOf(j), f.fence, nil)
	if !errors.Is(err, job.ErrUnitBusy) {
		t.Fatalf("Create with a change dispatch on a busy unit = %v, want ErrUnitBusy", err)
	}

	if _, err := h.Jobs.Get(t.Context(), j.ID); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("Get after a failed Create = %v, want ErrNotFound", err)
	}
}

// testCreateInvalidEntryStoresNothing proves that a create whose audit entry
// carries an agent block and is not valid is refused by the check before the
// transaction: it stores no job and no entry. The rollback of a failed append
// is in testCreateAuditAppendFailsRollsBack.
func testCreateInvalidEntryStoresNothing(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	origin, err := audit.NewOrigin(audit.OriginArgs{
		Run: "run-1", Session: "session-1", Tool: "", ArgsDigest: "", BreakGlass: false,
		SecretStage: "", DelegationID: "",
	})
	if err != nil {
		t.Fatalf("NewOrigin = %v", err)
	}

	bad := entry(f.unit, job.ActionUnitRunApply)
	bad.Origin = origin
	bad.Subject = ""

	before, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries = %v", err)
	}

	j := newJob(f.unit, job.OperationRefresh, "")

	_, _, err = h.Jobs.Create(t.Context(), *j, nil, f.fence, []audit.Entry{bad})
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("Create with an invalid block entry = %v, want audit.ErrInvalidEntry", err)
	}

	if _, err = h.Jobs.Get(t.Context(), j.ID); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("Get after a failed Create = %v, want ErrNotFound", err)
	}

	after, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil || len(after) != len(before) {
		t.Fatalf("audit entries after a failed Create = %d, %v; want %d", len(after), err, len(before))
	}
}

// testCreateAuditAppendFailsRollsBack proves that a create whose audit entry
// carries an agent block and is valid, but whose append fails inside the
// transaction after the write of the job, stores no job and no entry.
func testCreateAuditAppendFailsRollsBack(t *testing.T, h Harness) {
	t.Helper()

	if h.FailAudit == nil {
		t.Skip("the harness cannot make the audit append fail")
	}

	f := setUp(t, h)

	origin, err := audit.NewOrigin(audit.OriginArgs{
		Run: "run-1", Session: "session-1", Tool: "", ArgsDigest: "", BreakGlass: false,
		SecretStage: "", DelegationID: "",
	})
	if err != nil {
		t.Fatalf("NewOrigin = %v", err)
	}

	withBlock := entry(f.unit, job.ActionUnitRunApply)
	withBlock.Origin = origin

	before, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries = %v", err)
	}

	h.FailAudit(t)

	j := newJob(f.unit, job.OperationRefresh, "")

	if _, _, err = h.Jobs.Create(t.Context(), *j, nil, f.fence, []audit.Entry{withBlock}); err == nil {
		t.Fatal("Create with a failing audit append = nil, want an error")
	}

	if _, err = h.Jobs.Get(t.Context(), j.ID); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("Get after a failed Create = %v, want ErrNotFound", err)
	}

	after, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil || len(after) != len(before) {
		t.Fatalf("audit entries after a failed Create = %d, %v; want %d", len(after), err, len(before))
	}
}

func testCreateFrozen(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	freeze(t, h, f)

	j := newJob(f.unit, job.OperationRefresh, "")

	_, _, err := h.Jobs.Create(t.Context(), *j, dispatchOf(j), f.fence, nil)
	if !errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Create with a change dispatch in a freeze = %v, want ErrFrozen", err)
	}

	plan := newJob(f.unit, job.OperationPlan, "")
	if got := create(t, h, f, plan, dispatchOf(plan)); got.State != job.StateDispatched {
		t.Fatalf("Create with a plan dispatch in a freeze = %s, want dispatched", got.State)
	}
}

func testCreateLimit(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	for range job.MaxOpenPerUnit {
		create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	}

	_, _, err := h.Jobs.Create(t.Context(), *newJob(f.unit, job.OperationPlan, ""), nil, f.fence, nil)
	assertLimit(t, err, job.OpenLimitUnit, job.MaxOpenPerUnit)
}

func assertLimit(t *testing.T, err error, want string, most int) {
	t.Helper()

	full, ok := errors.AsType[*job.LimitError](err)
	if !ok || !errors.Is(err, job.ErrLimit) {
		t.Fatalf("Create above %d open jobs = %v, want a LimitError that wraps ErrLimit", most, err)
	}

	if full.Limit() != want || full.Max() != most {
		t.Fatalf("Create above %d open jobs names the limit %s of %d, want %s", most, full.Limit(), full.Max(), want)
	}
}

// testUnitLimitStates proves that the limit of a unit counts a job if and only
// if job.State.Terminal is false for its state. It loops over job.States, so
// that a store cannot miss a new state.
func testUnitLimitStates(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	for range job.MaxOpenPerUnit {
		create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	}

	checkLimitStates(t, h, f)
}

// testNamespaceLimitStates is testUnitLimitStates for the limit of a namespace.
// The new job goes to a unit with no other job, so that only the limit of the
// namespace can refuse it.
func testNamespaceLimitStates(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	var full fixture

	for i := range job.MaxOpenPerNamespace {
		if i%job.MaxOpenPerUnit == 0 {
			unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", fmt.Sprintf("network-%d", i))
			if err != nil {
				t.Fatalf("CreateUnit = %v", err)
			}

			full = fixture{fence: f.fence, unit: unit}
		}

		create(t, h, full, newJob(full.unit, job.OperationPlan, ""), nil)
	}

	checkLimitStates(t, h, f)
}

// checkLimitStates puts all jobs of the namespace of f in each state in turn
// and creates one job more on the unit of f. The namespace or the unit must be
// at its limit when all of its jobs are open. A job that a create stores takes
// the next state with the other jobs, so the limit stays reached.
func checkLimitStates(t *testing.T, h Harness, f fixture) {
	t.Helper()

	for _, state := range job.States() {
		if err := h.Domain.SetJobStates(t.Context(), f.fence.Namespace, state); err != nil {
			t.Fatalf("SetJobStates(%s) = %v", state, err)
		}

		var want error
		if !state.Terminal() {
			want = job.ErrLimit
		}

		_, _, err := h.Jobs.Create(t.Context(), *newJob(f.unit, job.OperationPlan, ""), nil, f.fence, nil)
		if !errors.Is(err, want) {
			t.Errorf("Create at the limit of jobs in the state %s = %v, want %v", state, err, want)
		}
	}
}

func testStaleFence(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	stored := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)

	if _, err := h.Domain.BumpFence(t.Context(), f.fence); err != nil {
		t.Fatalf("BumpFence = %v", err)
	}

	if _, err := h.Jobs.Apply(t.Context(), change(&stored, job.EventCancel), f.fence, nil); !errors.Is(err,
		namespace.ErrFenced) {
		t.Fatalf("Apply with a stale fence = %v, want ErrFenced", err)
	}

	assertState(t, h, stored.ID, job.StateQueued)

	_, _, err := h.Jobs.Create(t.Context(), *newJob(f.unit, job.OperationPlan, ""), nil, f.fence, nil)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("Create with a stale fence = %v, want ErrFenced", err)
	}
}

func testList(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	older := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	newer := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	apply(t, h, f, change(&newer, job.EventCancel))

	all, err := h.Jobs.List(t.Context(), job.Filter{
		Namespace: f.fence.Namespace, UnitID: "", States: nil, Limit: 0, After: "",
		StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
	})
	if err != nil || len(all.Jobs) != 2 || all.Jobs[0].ID != newer.ID || all.Jobs[1].ID != older.ID {
		t.Fatalf("List = %v, %v; want %s then %s", ids(all.Jobs), err, newer.ID, older.ID)
	}

	queued, err := h.Jobs.List(t.Context(), job.Filter{
		Namespace: f.fence.Namespace, UnitID: f.unit.UnitID(), States: []job.State{job.StateQueued}, Limit: 0,
		After:              "",
		StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
	})
	if err != nil || !slices.Equal(ids(queued.Jobs), []job.ID{older.ID}) {
		t.Fatalf("List(queued) = %v, %v; want %s", ids(queued.Jobs), err, older.ID)
	}
}

// denyStartCases returns the cases of Store.DenyStart.
func denyStartCases() []suiteCase {
	return []suiteCase{
		{"a denied start appends its entry and nothing else", testDenyStart},
		{"a denied start with a stale fence is ErrFenced and stores nothing", testDenyStartStaleFence},
		{"a hostile denied start entry is ErrInvalid and stores nothing", testDenyStartHostile},
	}
}

// deniedEntry returns a valid entry of a refused start on the unit of f.
func deniedEntry(f fixture) audit.Entry {
	e := entry(f.unit, job.ActionUnitRunPlan)
	e.Outcome = audit.OutcomeDenied
	e.Reason = "the namespace is frozen"

	return e
}

// denyStart calls DenyStart of h.Jobs. Every store adapter implements
// job.StartDenier, so the case fails for an adapter that does not.
func denyStart(t *testing.T, h Harness, fence namespace.Fence, e audit.Entry) error {
	t.Helper()

	d, ok := h.Jobs.(job.StartDenier)
	if !ok {
		t.Fatalf("the job store %T is no job.StartDenier", h.Jobs)
	}

	return d.DenyStart(t.Context(), fence, e)
}

// auditCount returns the number of audit entries of the namespace of f.
func auditCount(t *testing.T, h Harness, f fixture) int {
	t.Helper()

	entries, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries = %v", err)
	}

	return len(entries)
}

func testDenyStart(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	before := auditCount(t, h, f)

	if err := denyStart(t, h, f.fence, deniedEntry(f)); err != nil {
		t.Fatalf("DenyStart = %v", err)
	}

	entries, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil || len(entries) != before+1 {
		t.Fatalf("AuditEntries = %d, %v; want %d", len(entries), err, before+1)
	}

	last := entries[len(entries)-1]
	if last.Outcome != audit.OutcomeDenied || last.Action != string(job.ActionUnitRunPlan) ||
		last.Reason != "the namespace is frozen" {
		t.Fatalf("last entry = %s %s %q; want the denied start", last.Outcome, last.Action, last.Reason)
	}

	listed, err := h.Jobs.List(t.Context(), job.Filter{
		Namespace: f.fence.Namespace, UnitID: "", States: nil, Limit: 0, After: "",
		StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
	})
	if err != nil || len(listed.Jobs) != 0 {
		t.Fatalf("List after DenyStart = %d jobs, %v; want no job", len(listed.Jobs), err)
	}
}

func testDenyStartStaleFence(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	if _, err := h.Domain.BumpFence(t.Context(), f.fence); err != nil {
		t.Fatalf("BumpFence = %v", err)
	}

	before := auditCount(t, h, f)

	if err := denyStart(t, h, f.fence, deniedEntry(f)); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("DenyStart with a stale fence = %v, want ErrFenced", err)
	}

	if after := auditCount(t, h, f); after != before {
		t.Fatalf("AuditEntries after a stale fence = %d, want %d", after, before)
	}
}

// rightToLeftOverride is a hidden rune that turns the text after it around.
const rightToLeftOverride rune = 0x202e

func testDenyStartHostile(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	other := namespace.Name(string(f.fence.Namespace) + "-other")

	cases := map[string]func(e *audit.Entry){
		"outcome success":     func(e *audit.Entry) { e.Outcome = audit.OutcomeSuccess },
		"outcome failure":     func(e *audit.Entry) { e.Outcome = audit.OutcomeFailure },
		"no outcome":          func(e *audit.Entry) { e.Outcome = "" },
		"no action":           func(e *audit.Entry) { e.Action = "" },
		"no subject":          func(e *audit.Entry) { e.Subject = "" },
		"unknown kind":        func(e *audit.Entry) { e.Kind = "' OR '1'='1" },
		"another namespace":   func(e *audit.Entry) { e.Namespace = other },
		"hidden rune in text": func(e *audit.Entry) { e.Object += string(rightToLeftOverride) },
	}

	for name, mutate := range cases {
		e := deniedEntry(f)
		mutate(&e)

		before := auditCount(t, h, f)

		if err := denyStart(t, h, f.fence, e); !errors.Is(err, job.ErrInvalid) {
			t.Fatalf("DenyStart with %s = %v, want ErrInvalid", name, err)
		}

		if after := auditCount(t, h, f); after != before {
			t.Fatalf("AuditEntries after DenyStart with %s = %d, want %d", name, after, before)
		}
	}
}

// freezeCases returns the cases of the freeze methods of the store.
func freezeCases() []suiteCase {
	return []suiteCase{
		{"freezes list, end once, and validate", testFreezes},
		{"a second freeze of a namespace with an active freeze is ErrFreezeActive", testFreezeSecondCreate},
		{"SQL text as a freeze namespace or ID matches no row", testFreezeSQLText},
		{"a freeze page cuts the list and the cursor continues it", testFreezePaging},
		{"a hostile freeze page is ErrInvalid", testFreezePageHostile},
	}
}

// firstFreezes returns the first page of the largest size.
func firstFreezes(t *testing.T, h Harness, ns namespace.Name, since time.Time) ([]job.Freeze, error) {
	t.Helper()

	return h.Freezes.ListFreezes(t.Context(), ns, since, job.FreezePage{
		After: job.FreezeCursor{StartsAt: time.Time{}, ID: ""}, Limit: job.MaxFreezePage,
	})
}

// The paging case reads five freezes in pages of pagingSize: two full pages
// and a last page of one.
const (
	pagingSize  = 2
	pagingPages = 3
)

// testFreezePaging makes five ended freezes, two of them with one start time,
// and reads them in pages of two. The pages hold no gap and no duplicate, each
// page but the last is full, and the last page is short.
func testFreezePaging(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	created := endedFreezes(t, h, f)

	all, err := firstFreezes(t, h, f.fence.Namespace, time.Time{})
	if err != nil || len(all) != created {
		t.Fatalf("ListFreezes = %d freezes, %v; want %d", len(all), err, created)
	}

	checkFreezeOrder(t, all)

	if got := readFreezePages(t, h, f); !slices.Equal(got, ids2(all)) {
		t.Fatalf("pages = %v, want the whole list %v with no gap and no duplicate", got, ids2(all))
	}

	// A cursor after the last freeze gives an empty page.
	end, err := h.Freezes.ListFreezes(t.Context(), f.fence.Namespace, time.Time{},
		job.FreezePage{After: job.CursorAfter(&all[len(all)-1]), Limit: pagingSize})
	if err != nil || len(end) != 0 {
		t.Fatalf("ListFreezes after the last freeze = %v, %v; want an empty page", end, err)
	}
}

// endedFreezes makes five ended freezes of f, two of them with one start
// time, and returns their number.
func endedFreezes(t *testing.T, h Harness, f fixture) int {
	t.Helper()

	e := entry(f.unit, job.ActionNamespaceManageFreezes)
	base := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	offsets := []time.Duration{0, time.Minute, time.Minute, 2 * time.Minute, 3 * time.Minute}

	for i, offset := range offsets {
		fr := newFreeze(f)
		fr.StartsAt = base.Add(offset)

		if err := h.Freezes.CreateFreeze(t.Context(), fr, f.fence, e); err != nil {
			t.Fatalf("CreateFreeze %d = %v", i, err)
		}

		if err := h.Freezes.EndFreeze(t.Context(), fr.ID, "bo", f.fence, e); err != nil {
			t.Fatalf("EndFreeze %d = %v", i, err)
		}
	}

	return len(offsets)
}

// checkFreezeOrder fails when all is not in the order of the start, then the
// ID.
func checkFreezeOrder(t *testing.T, all []job.Freeze) {
	t.Helper()

	for i := 1; i < len(all); i++ {
		a, b := all[i-1], all[i]
		if cmpFreeze(&a, &b) >= 0 {
			t.Fatalf("ListFreezes order: %s then %s; want the start, then the ID", a.ID, b.ID)
		}
	}
}

// cmpFreeze compares a and b by the start in milliseconds, then by the ID.
func cmpFreeze(a, b *job.Freeze) int {
	return cmp.Or(cmp.Compare(a.StartsAt.UnixMilli(), b.StartsAt.UnixMilli()), cmp.Compare(a.ID, b.ID))
}

// readFreezePages reads the freezes of f in pages of pagingSize and returns
// their IDs. It fails unless the pages are two full pages and a last page of
// one.
func readFreezePages(t *testing.T, h Harness, f fixture) []string {
	t.Helper()

	got := make([]string, 0, pagingSize*pagingPages)
	page := job.FreezePage{After: job.FreezeCursor{StartsAt: time.Time{}, ID: ""}, Limit: pagingSize}

	for n := 1; n <= pagingPages; n++ {
		part, err := h.Freezes.ListFreezes(t.Context(), f.fence.Namespace, time.Time{}, page)
		if err != nil {
			t.Fatalf("ListFreezes page %d = %v", n, err)
		}

		wantLen := pagingSize
		if n == pagingPages {
			wantLen = 1
		}

		if len(part) != wantLen {
			t.Fatalf("page %d holds %d freezes; want two full pages and a last page of one", n, len(part))
		}

		got = append(got, ids2(part)...)
		page.After = job.CursorAfter(&part[len(part)-1])
	}

	return got
}

func ids2(fs []job.Freeze) []string {
	out := make([]string, len(fs))
	for i := range fs {
		out[i] = fs[i].ID
	}

	return out
}

// testFreezePageHostile sends a limit and a cursor that the port refuses.
// Remove the check of the page and a limit of 0 or below reads no freeze or
// every freeze, and a huge limit reads every freeze.
func testFreezePageHostile(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	freeze(t, h, f)

	start := time.Now().Add(-time.Hour)
	none := job.FreezeCursor{StartsAt: time.Time{}, ID: ""}

	pages := map[string]job.FreezePage{
		"limit 0":              {After: none, Limit: 0},
		"limit -1":             {After: none, Limit: -1},
		"limit min int":        {After: none, Limit: math.MinInt},
		"limit above the max":  {After: none, Limit: job.MaxFreezePage + 1},
		"limit max int":        {After: none, Limit: math.MaxInt},
		"cursor with no start": {After: job.FreezeCursor{StartsAt: time.Time{}, ID: "frz-x"}, Limit: 1},
		"cursor with no ID":    {After: job.FreezeCursor{StartsAt: start, ID: ""}, Limit: 1},
	}

	for name, page := range pages {
		listed, err := h.Freezes.ListFreezes(t.Context(), f.fence.Namespace, time.Time{}, page)
		if !errors.Is(err, job.ErrInvalid) || len(listed) != 0 {
			t.Fatalf("ListFreezes with %s = %v, %v; want ErrInvalid and no freeze", name, listed, err)
		}
	}
}

func testFreezes(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	e := entry(f.unit, job.ActionNamespaceManageFreezes)
	fr := newFreeze(f)
	fr.StartsAt = time.Now()

	bad := fr
	bad.Reason = ""

	if err := h.Freezes.CreateFreeze(t.Context(), bad, f.fence, e); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("CreateFreeze with no reason = %v, want ErrInvalid", err)
	}

	if err := h.Freezes.CreateFreeze(t.Context(), fr, f.fence, e); err != nil {
		t.Fatalf("CreateFreeze = %v", err)
	}

	listed, err := firstFreezes(t, h, f.fence.Namespace, time.Now().Add(-time.Hour))
	if err != nil || len(listed) != 1 || listed[0].ID != fr.ID {
		t.Fatalf("ListFreezes = %v, %v; want %s", listed, err, fr.ID)
	}

	if err := h.Freezes.EndFreeze(t.Context(), fr.ID, "bo", f.fence, e); err != nil {
		t.Fatalf("EndFreeze = %v", err)
	}

	if err := h.Freezes.EndFreeze(t.Context(), fr.ID, "bo", f.fence, e); !errors.Is(err, job.ErrFinished) {
		t.Fatalf("second EndFreeze = %v, want ErrFinished", err)
	}

	if err := h.Freezes.EndFreeze(t.Context(), "frz-unknown", "bo", f.fence, e); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("EndFreeze of an unknown ID = %v, want ErrNotFound", err)
	}
}

// testFreezeSQLText sends SQL text as the namespace and as the freeze ID to the
// freeze methods of the store. The store binds each value as a placeholder, so
// the text matches no row and changes no row. This case stays even though the
// HTTP adapter refuses such a name: it checks the store alone.
func testFreezeSQLText(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := freeze(t, h, f)
	e := entry(f.unit, job.ActionNamespaceManageFreezes)

	hostile := namespace.Name(string(f.fence.Namespace) + "' OR '1'='1")
	hostileFence := namespace.Fence{Namespace: hostile, FailoverVersion: f.fence.FailoverVersion}

	listed, err := firstFreezes(t, h, hostile, time.Time{})
	if err == nil && len(listed) != 0 {
		t.Fatalf("ListFreezes with SQL text = %v, want no freeze", listed)
	}

	fr := newFreeze(f)
	fr.Namespace = hostile

	if h.Freezes.CreateFreeze(t.Context(), fr, hostileFence, e) == nil {
		t.Fatal("CreateFreeze with SQL text as the namespace = nil, want an error")
	}

	if h.Freezes.EndFreeze(t.Context(), "frz-1' OR '1'='1", "bo", f.fence, e) == nil {
		t.Fatal("EndFreeze with SQL text as the ID = nil, want an error")
	}

	if h.Freezes.EndFreeze(t.Context(), first.ID, "bo", hostileFence, e) == nil {
		t.Fatal("EndFreeze with SQL text in the fence = nil, want an error")
	}

	listed, err = firstFreezes(t, h, f.fence.Namespace, time.Time{})
	if err != nil || len(listed) != 1 || listed[0].ID != first.ID || !listed[0].EndsAt.IsZero() {
		t.Fatalf("ListFreezes after the SQL text = %v, %v; want only the active %s", listed, err, first.ID)
	}
}

func testFreezeSecondCreate(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := freeze(t, h, f)

	second := newFreeze(f)

	// Layer: the application check of CreateFreeze. The unique index of the
	// open freezes refuses a second open freeze too, but it names the refused
	// freeze. The refusal names the active freeze, so it comes from the check:
	// remove the check and the error names second.ID instead of first.ID.
	err := h.Freezes.CreateFreeze(t.Context(), second, f.fence, entry(f.unit, job.ActionNamespaceManageFreezes))
	if !errors.Is(err, job.ErrFreezeActive) {
		t.Fatalf("second CreateFreeze = %v, want ErrFreezeActive", err)
	}

	if err == nil || !strings.Contains(err.Error(), first.ID) {
		t.Fatalf("second CreateFreeze = %v, want the active freeze %s", err, first.ID)
	}

	listed, err := firstFreezes(t, h, f.fence.Namespace, time.Now().Add(-time.Hour))
	if err != nil || len(listed) != 1 || listed[0].ID != first.ID {
		t.Fatalf("ListFreezes after the refused create = %v, %v; want only %s", listed, err, first.ID)
	}
}
