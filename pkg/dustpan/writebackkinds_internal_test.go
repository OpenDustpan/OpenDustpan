package dustpan

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestWriteBackRunnerClaimsEachFollowUp proves that the server runs each operation that
// the job store starts after a delivery, a close or an end.
func TestWriteBackRunnerClaimsEachFollowUp(t *testing.T) {
	t.Parallel()

	w := newWriteBackWorld(t, func(*Server) {})

	for _, want := range []durable.Kind{job.KindAbandon, job.KindReviewWatch, job.KindVerify} {
		if !slices.ContainsFunc(w.srv.writeBackKinds(), func(k durable.KindSpec) bool { return k.Kind == want }) {
			t.Errorf("no loop of the server claims the kind %s", want)
		}
	}
}
