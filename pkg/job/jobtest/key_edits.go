package jobtest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// hashEdits is the request hash of the first start of the cases.
const hashEdits = "hash-edits"

// firstBase is the base commit of the first start.
const firstBase = "1111111111111111111111111111111111111111"

// keyedEdits returns a write-back job of unit with the key start-edits.
func keyedEdits(unit identity.Object) *job.Job {
	j := newWriteBack(unit, job.DeliveryReviewRequest)
	j.IdempotencyKey, j.RequestHash = "start-edits", hashEdits
	j.Spec.Location.Revision = firstBase

	return j
}

// testKeyOfEditsReplays proves that a retry gives the first job when the server
// resolved another base commit and another delivery since then.
func testKeyOfEditsReplays(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := create(t, h, f, keyedEdits(f.unit), nil)

	retry := keyedEdits(f.unit)
	retry.Spec.Location.Revision, retry.Spec.Delivery = commitDef, job.DeliveryDirectPush

	got, created, err := h.Jobs.Create(t.Context(), *retry, nil, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitWriteBack)})
	if err != nil || created || got.ID != first.ID {
		t.Fatalf("Create = %s, created %v, error %v; want the first job %s", got.ID, created, err, first.ID)
	}

	if got.Spec.Location.Revision != firstBase || got.Spec.Delivery != job.DeliveryReviewRequest {
		t.Fatalf("the retry changed the job: %s, %s", got.Spec.Location.Revision, got.Spec.Delivery)
	}
}

func testKeyOfEditsConflicts(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	create(t, h, f, keyedEdits(f.unit), nil)

	other, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "database")
	if err != nil {
		t.Fatalf("CreateUnit: %v", err)
	}

	anotherHash := keyedEdits(f.unit)
	anotherHash.RequestHash = "hash-other"
	anotherHash.Spec.Location.Revision = commitDef

	noHash := keyedEdits(f.unit)
	noHash.RequestHash = ""
	noHash.Spec.Location.Revision = commitDef

	noEdits := newJob(f.unit, job.OperationPlan, "start-edits")
	noEdits.RequestHash = hashEdits

	for name, j := range map[string]*job.Job{
		"another request": anotherHash, "no hash": noHash, "another unit": keyedEdits(other), "no edits": noEdits,
	} {
		_, _, err = h.Jobs.Create(t.Context(), *j, nil, f.fence,
			[]audit.Entry{entry(j.Spec.Unit, job.ActionUnitWriteBack)})
		if !errors.Is(err, job.ErrKeyConflict) {
			t.Errorf("%s: Create = %v, want ErrKeyConflict", name, err)
		}
	}
}

func testKeyOfEditsOtherStarter(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := keyedEdits(f.unit)
	first.StartedByID = oldStarterID
	create(t, h, f, first, nil)

	next := keyedEdits(f.unit)
	next.StartedByID = newStarterID

	replayed, created, err := h.Jobs.Create(t.Context(), *next, nil, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitWriteBack)})
	if !errors.Is(err, job.ErrKeyConflict) || created || replayed.ID != "" {
		t.Fatalf("Create with another starter = %s, created %v, error %v; want ErrKeyConflict and no job",
			replayed.ID, created, err)
	}
}

func testJobOfKey(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := create(t, h, f, keyedEdits(f.unit), nil)
	create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)

	got, found, err := h.Jobs.JobOfKey(t.Context(), "acme", "start-edits")
	if err != nil || !found || got.ID != first.ID || got.RequestHash != hashEdits {
		t.Fatalf("JobOfKey = %s, %v, %v; want the job %s", got.ID, found, err, first.ID)
	}

	if _, err = h.Domain.CreateNamespace(t.Context(), recheckOther); err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	for name, tt := range map[string]struct {
		ns  namespace.Name
		key string
	}{
		"another key": {"acme", "start-other"}, "no key": {"acme", ""}, "another namespace": {recheckOther, "start-edits"},
	} {
		if got, found, err = h.Jobs.JobOfKey(t.Context(), tt.ns, tt.key); err != nil || found {
			t.Errorf("%s: JobOfKey = %s, %v, %v; want no job", name, got.ID, found, err)
		}
	}
}

func testJobOfExpiredKey(t *testing.T, h Harness) {
	t.Helper()

	requireAgeJob(t, h)
	f := setUp(t, h)
	first := create(t, h, f, keyedEdits(f.unit), nil)

	h.AgeJob(t, first.ID, idempotency.MinRetention+time.Millisecond)

	if got, found, err := h.Jobs.JobOfKey(t.Context(), "acme", "start-edits"); err != nil || found {
		t.Fatalf("JobOfKey past the retention = %s, %v, %v; want no job", got.ID, found, err)
	}
}
