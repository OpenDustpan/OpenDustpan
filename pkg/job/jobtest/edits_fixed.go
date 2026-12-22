package jobtest

import (
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// testEditsNeverChange sends write-back jobs through their events and reads the
// edits after each one. A Change has no field for the edits. An approval belongs
// to its job, so it covers the edits that the person saw.
func testEditsNeverChange(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	want := newWriteBack(f.unit, job.DeliveryReviewRequest).Spec.Edits

	check := func(step string, id job.ID) {
		if got := jobOf(t, h, id).Spec.Edits; !reflect.DeepEqual(got, want) {
			t.Errorf("edits after %s = %+v, want %+v", step, got, want)
		}
	}

	delivered := deliver(t, h, f, f.unit, job.DeliveryReviewRequest)
	check("the delivery", delivered.ID)

	apply(t, h, f, change(&delivered, job.EventCancel))
	check("the cancel", delivered.ID)

	failed := claimedWriteBack(t, h, f, f.unit, job.DeliveryReviewRequest)
	check("the claim", failed.ID)

	apply(t, h, f, change(&failed, job.EventPhaseFailed))
	check("the failed phase", failed.ID)
}
