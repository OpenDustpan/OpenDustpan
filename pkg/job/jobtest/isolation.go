package jobtest

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// testForeignNamespace gives a caller the fence of another namespace and
// proves that it reaches no job of the first one: each write refuses with a
// not-found or invalid error, never with a change, and the job stays as it
// was. A job record that names another namespace than the fence, and an audit
// entry of another namespace, are refused too.
func testForeignNamespace(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	stored := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)

	other, err := h.Domain.CreateNamespace(t.Context(), "beta")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	otherUnit, err := h.Domain.CreateUnit(t.Context(), other, "opentofu", "network")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	_, err = h.Jobs.Apply(t.Context(), change(&stored, job.EventCancel), other, nil)
	wantError(t, "Apply with the fence of another namespace", err, job.ErrNotFound)

	err = h.Jobs.SetVerification(t.Context(), stored.ID, verifiedBy(job.RuleContent), other, nil)
	wantError(t, "SetVerification with the fence of another namespace", err, job.ErrNotFound)

	gone := job.Cleanup{State: job.CleanupAbsent, Reason: "", At: time.Time{}}
	err = h.Jobs.SetCleanup(t.Context(), stored.ID, gone, other, nil)
	wantError(t, "SetCleanup with the fence of another namespace", err, job.ErrNotFound)

	_, _, err = h.Jobs.Create(t.Context(), *newJob(f.unit, job.OperationPlan, ""), nil, other, nil)
	wantError(t, "Create of a job of another namespace", err, job.ErrInvalid)

	foreign := []audit.Entry{entry(otherUnit, job.ActionJobRead)}
	_, err = h.Jobs.Apply(t.Context(), change(&stored, job.EventCancel), f.fence, foreign)
	wantError(t, "Apply with an audit entry of another namespace", err, audit.ErrInvalidEntry)

	assertState(t, h, stored.ID, job.StateQueued)
}

// testUnitIDOfOtherNamespace proves that a job whose unit reference names the
// fence namespace, but carries a unit ID that belongs to another namespace or
// to no live unit, is refused: no job, and no audit entry in either namespace.
func testUnitIDOfOtherNamespace(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	other, err := h.Domain.CreateNamespace(t.Context(), "beta")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	otherUnit, err := h.Domain.CreateUnit(t.Context(), other, "opentofu", "network")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	// The last row names the namespace beta with the unit ID of a unit of acme,
	// and the fence of acme. The unit check passes for it, so only the
	// namespace check of the store refuses it. Its error text names beta, as
	// the caller wrote it, so the text check skips it.
	rows := []*struct {
		name      string
		unit      identity.Object
		checkText bool
	}{
		{"a unit ID of a unit of another namespace", f.unit.WithUnitID(otherUnit.UnitID()), true},
		{"a unit ID that names no live unit", f.unit.WithUnitID("unit-no-such-unit"), true},
		{"a reference of another namespace", otherUnit.WithUnitID(f.unit.UnitID()), false},
	}

	for _, row := range rows {
		before := auditCounts(t, h, f.fence.Namespace, other.Namespace)

		refused := newJob(row.unit, job.OperationPlan, "")

		_, created, err := h.Jobs.Create(t.Context(), *refused, nil, f.fence,
			[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
		wantError(t, "Create with "+row.name, err, job.ErrInvalid)

		if created {
			t.Fatalf("Create with %s stored a job", row.name)
		}

		if row.checkText {
			assertTextHolds(t, row.name, err, other.Namespace.String(), otherUnit.UnitID(), string(refused.ID))
		}

		assertNothingStored(t, h, row.name, f.fence.Namespace, other.Namespace)

		if after := auditCounts(t, h, f.fence.Namespace, other.Namespace); after != before {
			t.Fatalf("audit entries after %s = %v, want %v", row.name, after, before)
		}
	}
}

// assertTextHolds fails the test unless the text of err holds none of the
// strings in leaks. The refusal text is fixed: it holds no name of the
// namespace that owns the unit, no unit ID of another namespace and no job ID.
func assertTextHolds(t *testing.T, name string, err error, leaks ...string) {
	t.Helper()

	for _, leak := range leaks {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("Create with %s = %q, want no %q in the text", name, err, leak)
		}
	}
}

// assertNothingStored fails the test when the namespaces a and b hold a job, or
// when the durable store holds an operation, after the refused case name.
func assertNothingStored(t *testing.T, h Harness, name string, a, b namespace.Name) {
	t.Helper()

	for _, ns := range []namespace.Name{a, b} {
		all, err := h.Jobs.List(t.Context(), job.Filter{
			Namespace: ns, UnitID: "", States: nil, Limit: 0, After: "",
			StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
		})
		if err != nil || len(all.Jobs) != 0 {
			t.Fatalf("List of %s after %s = %d jobs, %v; want none", ns, name, len(all.Jobs), err)
		}
	}

	// The durable store has no namespace filter: a zero filter lists the
	// operations of both namespaces.
	ops, err := h.Durable.List(t.Context(), durable.Filter{Kind: "", States: nil, Limit: 0})
	if err != nil || len(ops) != 0 {
		t.Fatalf("operations after %s = %d, %v; want none in either namespace", name, len(ops), err)
	}
}

// auditCounts returns the number of audit entries of the namespaces a and b.
func auditCounts(t *testing.T, h Harness, a, b namespace.Name) [2]int {
	t.Helper()

	var out [2]int

	for i, ns := range []namespace.Name{a, b} {
		entries, err := h.Domain.AuditEntries(t.Context(), ns)
		if err != nil {
			t.Fatalf("AuditEntries(%s) = %v", ns, err)
		}

		out[i] = len(entries)
	}

	return out
}

// wantError fails t unless err wraps want.
func wantError(t *testing.T, what string, err, want error) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Fatalf("%s = %v, want %v", what, err, want)
	}
}

// testParallelCreatesOneKey races several creates with one idempotency key
// and one spec. Exactly one stores a job, and every create answers that job.
func testParallelCreatesOneKey(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	template := newJob(f.unit, job.OperationPlan, "start-race")
	results := make([]job.Job, racers)
	created := make([]bool, racers)

	errs := race(func(i int) error {
		j := *template
		j.ID = job.ID(fmt.Sprintf("%s-%d", template.ID, i))

		var err error

		results[i], created[i], err = h.Jobs.Create(t.Context(), j, nil, f.fence,
			[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})

		return err
	})

	if wins, other := count(errs, job.ErrKeyConflict); wins != racers || other != nil {
		t.Fatalf("creates by %d racers = %d without error, other error %v; want all to answer the one job", racers,
			wins, other)
	}

	news := 0

	for i := range racers {
		if created[i] {
			news++
		}

		if results[i].ID != results[0].ID {
			t.Fatalf("create %d answered %s, create 0 answered %s; want one job", i, results[i].ID, results[0].ID)
		}
	}

	if news != 1 {
		t.Fatalf("%d creates stored a job, want 1", news)
	}

	all, err := h.Jobs.List(t.Context(), job.Filter{
		Namespace: f.fence.Namespace, UnitID: "", States: nil, Limit: 0, After: "",
		StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
	})
	if err != nil || len(all.Jobs) != 1 {
		t.Fatalf("List = %d jobs, %v; want 1", len(all.Jobs), err)
	}
}
