package dustpan_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestServerGivesARefusedPhaseToAnotherRunner proves that the server gives its
// claimer the reader of the other runners: the runner that refused a phase gets no
// work, and the other runner of the pool gets the phase.
//
// Removal test: remove the call of wireOtherRunners.
func TestServerGivesARefusedPhaseToAnotherRunner(t *testing.T) {
	t.Parallel()

	s := newJobTokenServer(t)
	pool := s.createPool(t)
	first, other := s.join(t, pool), s.joinAs(t, pool, "builder-2")

	s.createCollection(t)
	s.putState(t, "network", `{"version":4,"serial":1,"lineage":"l0","outputs":{},"resources":[]}`)
	s.newJobStarter(t)
	s.dispatchJob(t, pool, s.unitObject(t, "network"))

	operation := s.pollOnce(t, first)
	if operation == "" {
		t.Fatal("the first poll gives no work, want the phase of the job")
	}

	path := strings.NewReplacer("{operation}", operation).Replace(protocol.PathClaimRelease)

	status, body := s.call(t, first, path,
		protocol.ReleaseRequest{Reason: "image-pull-failed", ExitCode: nil, Refusal: ""})
	if status != http.StatusNoContent && status != http.StatusOK {
		t.Fatalf("release = %d %s, want 204", status, body)
	}

	if again := s.pollOnce(t, first); again != "" {
		t.Fatalf("poll of the runner that refused = %s, want no work", again)
	}

	if got := s.pollOnce(t, other); got != operation {
		t.Fatalf("poll of the other runner = %q, want %s", got, operation)
	}
}

// pollOnce asks for work one time as r, and returns the operation or "" for no work.
func (s *jobTokenServer) pollOnce(t *testing.T, r jobTokenRunner) string {
	t.Helper()

	status, body := s.call(t, r, protocol.PathPoll, protocol.PollRequest{
		Wait: protocol.FromStd(100 * time.Millisecond), AssignmentVersion: runner.AssignmentVersion,
	})
	if status == http.StatusNoContent {
		return ""
	}

	if status != http.StatusOK {
		t.Fatalf("poll = %d %s, want 200 or 204", status, body)
	}

	var work protocol.Work

	decodeJSON(t, string(body), &work)

	return work.Operation
}
