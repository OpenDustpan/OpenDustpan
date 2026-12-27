package runnerapi_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// lostJobs is a job reader whose store does not answer while down is true.
type lostJobs struct {
	runnerapi.JobReader

	down *atomic.Bool
}

// Get implements runnerapi.JobReader.
func (l lostJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	if l.down.Load() {
		return job.Job{}, namespace.ErrUnavailable
	}

	return l.JobReader.Get(ctx, id)
}

// lostEndedSessions is a session store that cannot read an ended session while down
// is true.
type lostEndedSessions struct {
	runner.SessionStore

	down *atomic.Bool
}

// EndedSession implements runner.SessionStore.
func (l lostEndedSessions) EndedSession(ctx context.Context, id string) (runner.EndedSession, error) {
	if l.down.Load() {
		return runner.EndedSession{}, namespace.ErrUnavailable
	}

	return l.SessionStore.EndedSession(ctx, id)
}

// CheckHandoffToken passes the check to the wrapped store.
func (l lostEndedSessions) CheckHandoffToken(
	ctx context.Context, sum string, kind runner.SessionKind, now time.Time,
) error {
	return forwardHandoffCheck(ctx, l.SessionStore, sum, kind, now)
}

// TestLateReportWhileTheStoreIsLost sends a finish after a restore and after the end of
// the lease. While the store does not answer, the answer is 503, so the runner sends
// the report again. The second send gets the refusal of the restore, and the audit
// log keeps the result.
//
// Guards under test: the checks of namespace.ErrUnavailable in provenSession, in
// lateReport and in refuseLookup.
func TestLateReportWhileTheStoreIsLost(t *testing.T) {
	t.Parallel()

	for _, tc := range lateCases() {
		if !tc.lapsed {
			continue
		}

		for _, read := range []string{"ended session", "job"} {
			t.Run(tc.name+"/"+read, func(t *testing.T) {
				t.Parallel()

				sendLateReportToALostStore(t, tc, read)
			})
		}
	}
}

func sendLateReportToALostStore(t *testing.T, tc lateCase, read string) {
	t.Helper()

	var sessionsDown, jobsDown atomic.Bool

	jobs := &restoredJobs{JobReader: nil, mode: atomic.Pointer[string]{}}
	s, log := newAuditedSessionEnvWith(t, wiringBackends()[0], func(cfg *runnerapi.Config) {
		jobs.JobReader = cfg.Jobs
		cfg.Jobs = lostJobs{JobReader: jobs, down: &jobsDown}
		cfg.Handoffs = lostEndedSessions{SessionStore: cfg.Handoffs, down: &sessionsDown}
	})
	l := s.launch()

	jobs.restore(tc.mode)
	s.lapse(s.work.Operation)

	finish := protocol.Finish{Succeeded: true, Message: ""}

	sessionsDown.Store(read == "ended session")
	jobsDown.Store(read == "job")

	status, body := l.do(l.post(protocol.PathSessionFinish, finish))

	var got protocol.Error

	decode(t, body, &got)

	if status != http.StatusServiceUnavailable || got.Code != protocol.ErrorUnavailable {
		t.Fatalf("answer = %d %s, want 503 %s", status, body, protocol.ErrorUnavailable)
	}

	if entries := log.entriesOf("runner.finish.refused"); len(entries) != 0 {
		t.Fatalf("entries during the outage = %+v, want none", entries)
	}

	refused := log.entriesOf("runner.session.refused")
	if len(refused) != 1 || refused[0].Reason != "session check refused: reason session-store" {
		t.Fatalf("entries of the session during the outage = %+v, want one with the reason session-store", refused)
	}

	sessionsDown.Store(false)
	jobsDown.Store(false)

	status, body = l.do(l.post(protocol.PathSessionFinish, finish))
	checkLateAnswer(t, s, tc, status, body)
	checkLateEntry(t, log.entriesOf("runner.finish.refused"), "succeeded true;")
}
