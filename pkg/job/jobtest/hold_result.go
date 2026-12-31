package jobtest

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/job"
)

// runHoldResults checks the evidence of a reported finish separately from
// the reason a hold opened. A restore can open a hold before a refresh ends.
func runHoldResults(t *testing.T, newHarness func(*testing.T) heldHarness) {
	t.Helper()

	const restored = "UPDATE change_holds SET opened_at_ms = started_at_ms, open_code = 'restored'"

	for _, tc := range []struct {
		name    string
		seed    string
		success bool
		lost    bool
		want    string
	}{
		{"lost renewal with success", "", true, true, string(job.StateSucceeded)},
		{"lost renewal with failure", "", false, true, string(job.StateFailed)},
		{"success after restore", restored, true, false, string(job.StateSucceeded)},
		{"failure after restore", restored, false, false, string(job.StateFailed)},
		{"different operation", restored + ", operation_id = 'op-other'", true, false, ""},
		{"different claim", restored + ", claim_token = claim_token + 1", false, false, ""},
		{"first result stands", restored + ", accepted_outcome = 'succeeded'", false, false, string(job.StateSucceeded)},
	} {
		t.Run("accepted change result/"+tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			f := setUp(t, h.Harness)
			j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
			a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
			runSteps(t, h.RecorderHarness, a, 0)
			if tc.seed != "" {
				h.Exec(t, tc.seed)
			}

			finishPhase(t, h.RecorderHarness, a, tc.success, tc.lost)
			reader, ok := h.Jobs.(changehold.JobReader)
			if !ok {
				t.Fatal("the job store cannot read the opening")
			}

			got, err := reader.JobChangeHold(t.Context(), j.Spec.Unit.UnitID(), string(j.ID))
			if err != nil || got.OpenedAt.IsZero() || got.AcceptedOutcome != tc.want {
				t.Errorf("open hold = %+v, %v, want accepted result %q", got, err, tc.want)
			}
		})
	}
}
