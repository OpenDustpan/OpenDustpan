package jobtest

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
)

// testCreateRefProtected proves that Create keeps the RefProtected flag of
// the spec, and that a body with no flag reads back as false.
func testCreateRefProtected(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	j := newJob(f.unit, job.OperationPlan, "")
	j.Spec.RefProtected = true

	stored, created, err := h.Jobs.Create(t.Context(), *j, nil, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if err != nil || !created {
		t.Fatalf("Create = created %v, error %v; want a new job", created, err)
	}

	if !stored.Spec.RefProtected {
		t.Error("RefProtected = false, want true: the store keeps the flag")
	}

	got, err := h.Jobs.Get(t.Context(), stored.ID)
	if err != nil {
		t.Fatalf("Get = %v, want no error", err)
	}

	if !got.Spec.RefProtected {
		t.Error("RefProtected = false after Get, want true")
	}

	// A body with no flag reads as false.
	j2 := newJob(f.unit, job.OperationPlan, "key-2")

	stored2, created2, err := h.Jobs.Create(t.Context(), *j2, nil, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if err != nil || !created2 {
		t.Fatalf("Create = created %v, error %v; want a new job", created2, err)
	}

	if stored2.Spec.RefProtected {
		t.Error("RefProtected = true, want false: an absent flag reads as false")
	}
}
