package runnerapi_test

import (
	"errors"
	"maps"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// endPlanStep records the begin and the end of the step "plan" of the session
// s in the job store, under its claim.
func endPlanStep(t *testing.T, s *sessionEnv, claim durable.Claim) {
	t.Helper()

	records, ok := s.store.jobs.(job.RecordStore)
	if !ok {
		t.Fatal("the job store holds no step records")
	}

	ns, err := s.store.namespaces.GetNamespace(t.Context(), s.fence.Namespace)
	if err != nil {
		t.Fatalf("read the namespace: %v", err)
	}

	pc := job.PhaseClaim{Job: job.ID(s.work.Job), Phase: 0, Claim: claim, Fence: ns.Fence()}

	err = errors.Join(records.BeginStep(t.Context(), pc, "plan"),
		records.EndStep(t.Context(), pc, "plan", job.StepEndRecord{Exit: 0, Closing: nil, CleanupMode: "", RunAs: nil}))
	if err != nil {
		t.Fatalf("record the step: %v", err)
	}
}

// TestFinishNeedsTheStepRecords proves that the session layer refuses a success
// that the step records do not support, before it asks the claimer, and that the
// refusal is in the audit log. The claimer of the test accepts each finish, so the
// handler stops the call alone.
//
// Removal test: remove the check of CheckSuccess in finishPhase, or the call of
// recordUnprovenFinish.
func TestFinishNeedsTheStepRecords(t *testing.T) {
	t.Parallel()

	const code = 3

	for name, tc := range map[string]struct {
		ended map[string]int
		// token is the claim token of the records. The live claim has the token 1.
		token int64
	}{
		"no record":                 {map[string]int{}, 1},
		"a step is not":             {map[string]int{"init": 0}, 1},
		"a failed step":             {map[string]int{"init": 0, "plan": code}, 1},
		"the records of old claims": {map[string]int{"init": 0, "plan": 0}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnvWith(t, backends()[0], func(*runnerapi.Config) {})
			l := s.launch()

			s.jobs.mu.Lock()
			maps.Copy(s.jobs.ended, tc.ended)
			s.jobs.recordToken = tc.token
			s.jobs.mu.Unlock()

			l.expect(
				t,
				"finish",
				l.post(
					protocol.PathSessionFinish,
					protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false},
				),
				http.StatusBadRequest,
				protocol.ErrorInvalid,
			)

			if n := s.claimer.finished.Load(); n != 0 {
				t.Errorf("the refused finish reached the claimer %d times", n)
			}

			entries := log.entriesOf("runner.finish.refused")
			if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].JobID != s.work.Job ||
				!strings.Contains(entries[0].Reason, "the step records do not support the success") {
				t.Fatalf("audit entries = %+v, want one denied finish of job %s", entries, s.work.Job)
			}

			// A failure needs no step record.
			l.expect(
				t,
				"failed finish",
				l.post(
					protocol.PathSessionFinish,
					protocol.Finish{Succeeded: false, Message: "stopped", ResourcesLeft: nil, LeaseLost: false},
				),
				http.StatusNoContent,
				"",
			)
		})
	}
}
