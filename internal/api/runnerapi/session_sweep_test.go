package runnerapi_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// sweepEnd returns the call of the step end of the step init with the mode
// and the sweep failure.
func sweepEnd(l *launcher, mode protocol.CleanupMode, failure protocol.SweepFailure) lcall {
	return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
		ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
		CleanupMode: mode, SweepFailure: failure, RunAs: nil,
		HelperDenials: nil, GitRefusals: nil,
	})
}

// sweepFailures returns the audit entries of the failed sweeps.
func (a *testAudit) sweepFailures() []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	var out []audit.Entry

	for i := range a.entries {
		if a.entries[i].Action == "runner.step.sweep-failed" {
			out = append(out, a.entries[i])
		}
	}

	return out
}

// TestStepEndRefusesAnUnknownCleanupMode sends a mode that no launcher sends.
// The server answers 400 invalid, stores no end and writes the denial entry.
//
// Removal test: remove the allowlist in checkStepEnd, and each row stores the
// end and answers 204.
func TestStepEndRefusesAnUnknownCleanupMode(t *testing.T) {
	t.Parallel()

	for _, mode := range []protocol.CleanupMode{
		"", "PID1", "cgroup", "pid1 ", "process_group", protocol.CleanupMode(strings.Repeat("a", 4096)),
	} {
		for _, b := range wiringBackends() {
			t.Run(b.name+"/"+strings.ToValidUTF8(string(mode[:min(len(mode), 12)]), "?"), func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, nil)
				l := s.launch()

				l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
				l.expect(t, "end", sweepEnd(l, mode, protocol.SweepFailureNone), http.StatusBadRequest,
					protocol.ErrorInvalid)

				if _, ended := s.jobs.endedCode(); ended {
					t.Fatal("the recorder stored the end of a refused report")
				}

				checkEndRefusal(t, s, log, "invalid")
			})
		}
	}
}

// TestStepEndRefusesAnUnknownSweepFailure sends a reason that no launcher
// sends, with a good mode.
func TestStepEndRefusesAnUnknownSweepFailure(t *testing.T) {
	t.Parallel()

	for _, failure := range []protocol.SweepFailure{
		"ok", "Survivor", "survivor ", "cap", protocol.SweepFailure(strings.Repeat("a", 4096)),
	} {
		for _, b := range wiringBackends() {
			t.Run(b.name+"/"+string(failure[:min(len(failure), 12)]), func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, nil)
				l := s.launch()

				l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
				l.expect(t, "end", sweepEnd(l, protocol.CleanupPID1, failure), http.StatusBadRequest,
					protocol.ErrorInvalid)

				if _, ended := s.jobs.endedCode(); ended {
					t.Fatal("the recorder stored the end of a refused report")
				}

				checkEndRefusal(t, s, log, "invalid")

				if got := log.sweepFailures(); len(got) != 0 {
					t.Fatalf("sweep failure entries = %+v, want none for a refused value", got)
				}
			})
		}
	}
}

// TestStepEndAuditsTheSweepFailure sends each reason of a failed sweep. The
// server writes one entry with the action runner.step.sweep-failed, the
// outcome failure, the job and a reason that names the value and the step. A
// step end with no sweep failure writes none.
//
// Removal test: remove the write of the entry, and no entry is stored.
func TestStepEndAuditsTheSweepFailure(t *testing.T) {
	t.Parallel()

	failures := []protocol.SweepFailure{
		protocol.SweepFailureSubreaper, protocol.SweepFailureSurvivor, protocol.SweepFailureCapRounds,
		protocol.SweepFailureCapTime, protocol.SweepFailureProc, protocol.SweepFailureHelper,
	}

	for _, b := range wiringBackends() {
		for _, failure := range failures {
			t.Run(b.name+"/"+string(failure), func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, nil)
				l := s.launch()

				l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
				l.expect(t, "end", sweepEnd(l, protocol.CleanupSubreaper, failure), http.StatusNoContent, "")

				entries := log.sweepFailures()
				if len(entries) != 1 {
					t.Fatalf("sweep failure entries = %+v, want 1", entries)
				}

				e := entries[0]
				if e.Outcome != audit.OutcomeFailure || e.JobID != s.work.Job || e.Namespace != "acme" ||
					!strings.Contains(e.Reason, "reason "+string(failure)+";") ||
					!strings.Contains(e.Reason, "job "+s.work.Job+";") ||
					!strings.Contains(e.Reason, "step init") ||
					!strings.Contains(e.Reason, "claim "+s.work.Operation+" ") {
					t.Fatalf("entry = %+v, want a failure with the reason %s, the job and the step", e, failure)
				}
			})
		}

		t.Run(b.name+"/no failure", func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
			l.expect(t, "end", sweepEnd(l, protocol.CleanupPID1, protocol.SweepFailureNone), http.StatusNoContent, "")

			if got := log.sweepFailures(); len(got) != 0 {
				t.Fatalf("sweep failure entries = %+v, want none", got)
			}
		})
	}
}

// failingSweepAudit fails the append of the entry of a failed sweep, while
// fail is set. Every other entry goes to the test audit.
type failingSweepAudit struct {
	*testAudit

	fail atomic.Bool
}

func (a *failingSweepAudit) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if e.Action == "runner.step.sweep-failed" && a.fail.Load() {
		return audit.Entry{}, context.DeadlineExceeded
	}

	return a.testAudit.Append(ctx, fence, e)
}

// TestStepEndAuditWriteFailureAnswers503 makes the audit store fail the entry
// of a failed sweep. The answer is 503, and the retry of the end, with the
// store back, answers 204 and writes the entry.
//
// Removal test: let the handler ignore the failed write, and the first answer
// is 204 with no entry.
func TestStepEndAuditWriteFailureAnswers503(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			failing := &failingSweepAudit{testAudit: nil, fail: atomic.Bool{}}
			failing.fail.Store(true)

			s, log := newAuditedSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
				base, ok := cfg.Audit.(*testAudit)
				if !ok {
					t.Error("the handler has no test audit log")
				}

				failing.testAudit = base
				cfg.Audit = failing
			})
			l := s.launch()

			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
			l.expect(t, "end with the audit down", sweepEnd(l, protocol.CleanupPID1, protocol.SweepFailureSurvivor),
				http.StatusServiceUnavailable, protocol.ErrorUnavailable)

			if got := log.sweepFailures(); len(got) != 0 {
				t.Fatalf("sweep failure entries = %+v, want none while the store fails", got)
			}

			failing.fail.Store(false)

			l.expect(t, "retry", sweepEnd(l, protocol.CleanupPID1, protocol.SweepFailureSurvivor),
				http.StatusNoContent, "")

			if got := log.sweepFailures(); len(got) != 1 {
				t.Fatalf("sweep failure entries after the retry = %+v, want 1", got)
			}
		})
	}
}
