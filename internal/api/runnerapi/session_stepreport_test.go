package runnerapi_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// stepReport is a report of a step end that writes one audit entry.
type stepReport struct {
	action  string
	sweep   protocol.SweepFailure
	denials []protocol.HelperDenial
	git     []protocol.GitRefusal
}

// stepReports returns the reports of a step end that share the limit of
// recordStepReport and have one entry each.
func stepReports() map[string]stepReport {
	return map[string]stepReport{
		"a failed sweep": {"runner.step.sweep-failed", protocol.SweepFailureSurvivor, nil, nil},
		"helper denials": {
			"runner.helper.denied", protocol.SweepFailureNone,
			[]protocol.HelperDenial{{Reason: protocol.HelperDeniedReasons()[0], Count: 2}},
			nil,
		},
	}
}

// end returns a call that ends the step with the report.
func (rep *stepReport) end(l *launcher, step string) lcall {
	return l.post(stepPath(protocol.PathSessionStepEnd, step), protocol.StepEnd{
		ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
		CleanupMode: protocol.CleanupProcessGroup, SweepFailure: rep.sweep, RunAs: nil,
		HelperDenials: rep.denials, GitRefusals: rep.git,
	})
}

// stepReportAudit ends the request after each append of the action, and fails
// an append whose context is done, as a store does. While fail is set, it takes
// no entry of the action and no entry of the installation scope.
type stepReportAudit struct {
	*testAudit

	t      *testing.T
	action string
	fail   *atomic.Bool
}

func (a stepReportAudit) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, fmt.Errorf("append of the test: %w", err)
	}

	if e.Action != a.action {
		return a.testAudit.Append(ctx, fence, e)
	}

	if a.fail.Load() {
		return audit.Entry{}, context.DeadlineExceeded
	}

	defer endRequest(ctx, a.t)

	return a.testAudit.Append(ctx, fence, e)
}

func (a stepReportAudit) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, fmt.Errorf("append of the test: %w", err)
	}

	if a.fail.Load() {
		return audit.Entry{}, context.DeadlineExceeded
	}

	return a.testAudit.AppendServer(ctx, e)
}

// newStepReportEnv returns an environment with a started step init, whose audit
// store is a stepReportAudit for the action.
func newStepReportEnv(
	t *testing.T, action string, limiter *denylimit.Limiter,
) (*launcher, *testAudit, *atomic.Bool) {
	t.Helper()

	fail := new(atomic.Bool)

	s, log := newAuditedSessionEnvWith(t, wiringBackends()[0], func(cfg *runnerapi.Config) {
		base, ok := cfg.Audit.(*testAudit)
		if !ok {
			t.Error("the handler has no test audit log")
		}

		cfg.Audit = stepReportAudit{testAudit: base, t: t, action: action, fail: fail}
		cfg.DenialLimiter = limiter
	})
	l := s.launch()
	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), http.StatusNoContent, "")

	return l, log, fail
}

// TestRepeatedStepEndWritesOneEntry proves that a launcher cannot fill the audit
// log with the same step end, also when it aborts each request after the
// append. The next window has one more entry, with the count of the ends
// that wrote nothing.
//
// Removal test: append with no limiter, and each end writes an entry.
func TestRepeatedStepEndWritesOneEntry(t *testing.T) {
	t.Parallel()

	const repeats = 4

	for name, rep := range stepReports() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			clock := newFakeClock()
			l, log, _ := newStepReportEnv(t, rep.action, denylimit.New(limiterConfig(0, clock.Now)))

			for range 1 + repeats {
				l.expect(t, "end", rep.end(l, "init"), http.StatusNoContent, "")
			}

			got := log.entriesOf(rep.action)
			if len(got) != 1 || strings.Contains(got[0].Reason, "further reports") {
				t.Fatalf("entries = %+v, want one with no count", got)
			}

			clock.Advance(2 * denylimit.DefaultWindow)
			l.expect(t, "end in the next window", rep.end(l, "init"), http.StatusNoContent, "")

			got = log.entriesOf(rep.action)
			if want := fmt.Sprintf("; %d further reports since the last entry", repeats); len(got) != 2 ||
				!strings.HasSuffix(got[1].Reason, want) {
				t.Fatalf("entries = %+v, want a second one that ends with %q", got, want)
			}
		})
	}
}

// TestHeldStepReportsNameTheJob proves that the entry for the ends that wrote nothing
// names the job of the session, when the launcher does not send that end again.
//
// Removal tests: make the key with no job, or drop the job in handoffPendingEntry.
func TestHeldStepReportsNameTheJob(t *testing.T) {
	t.Parallel()

	reps := stepReports()
	reps["git refusals"] = stepReport{
		"source:fetch", protocol.SweepFailureNone, nil, []protocol.GitRefusal{otherRepository("acme/other")},
	}

	for name, rep := range reps {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			clock := newFakeClock()
			l, log, _ := newStepReportEnv(t, rep.action, denylimit.New(limiterConfig(0, clock.Now)))

			for range 3 {
				l.expect(t, "end", rep.end(l, "init"), http.StatusNoContent, "")
			}

			clock.Advance(2 * denylimit.DefaultWindow)
			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "plan"), nil), http.StatusNoContent, "")
			l.expect(t, "end of another step", rep.end(l, "plan"), http.StatusNoContent, "")

			var held []audit.Entry

			for _, e := range log.entriesOf(rep.action) {
				if e.Namespace == audit.ServerScope {
					held = append(held, e)
				}
			}

			if len(held) != 1 || !strings.HasPrefix(held[0].Reason, "2 further refusals") ||
				!strings.HasSuffix(held[0].Object, ":init") {
				t.Fatalf("entries for the held ends = %+v, want one for 2 ends of the step init", held)
			}

			if held[0].JobID == "" || held[0].JobID != l.e.work.Job {
				t.Errorf("job of the entry = %q, want %q", held[0].JobID, l.e.work.Job)
			}
		})
	}
}

// TestStepEndReportKeys proves that two steps of one session, and two reports
// of one step, do not use up the entry of each other.
//
// Removal test: replace the step or the action of the key with a constant, and an
// entry is missing.
func TestStepEndReportKeys(t *testing.T) {
	t.Parallel()

	s, log := newAuditedSessionEnv(t, wiringBackends()[0], nil)
	l := s.launch()
	reps := stepReports()
	both := stepReport{
		action:  "",
		sweep:   reps["a failed sweep"].sweep,
		denials: reps["helper denials"].denials,
		git:     nil,
	}

	for _, step := range []string{"init", "plan"} {
		l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, step), nil), http.StatusNoContent, "")
		l.expect(t, "end", both.end(l, step), http.StatusNoContent, "")
	}

	for name, rep := range reps {
		got := log.entriesOf(rep.action)
		if len(got) != 2 || !strings.HasSuffix(got[0].Reason, "step init") ||
			!strings.HasSuffix(got[1].Reason, "step plan") {
			t.Errorf("%s: entries = %+v, want one for each step", name, got)
		}
	}
}

// reportCounts returns, for each entry, whether it has a count of earlier reports.
func reportCounts(entries []audit.Entry) []bool {
	counts := make([]bool, 0, len(entries))
	for i := range entries {
		counts = append(counts, strings.Contains(entries[i].Reason, "further reports"))
	}

	return counts
}

// TestStepEndReportAuditFails proves that a report is not lost when the audit
// store fails: the end answers 503, and the retry in the same minute writes the
// entry. The rows use a limiter with room and a full one, whose count needs an
// entry of its own.
//
// Removal test: keep the write of the limiter after a failed append, and the
// retry writes nothing.
func TestStepEndReportAuditFails(t *testing.T) {
	t.Parallel()

	for name, rep := range stepReports() {
		for room, limiter := range map[string]func() *denylimit.Limiter{
			"room":    func() *denylimit.Limiter { return denylimit.New(limiterConfig(0, newFakeClock().Now)) },
			"no room": fullLimiter,
		} {
			t.Run(name+", "+room, func(t *testing.T) {
				t.Parallel()

				l, log, fail := newStepReportEnv(t, rep.action, limiter())

				fail.Store(true)
				l.expect(t, "end with the audit down", rep.end(l, "init"),
					http.StatusServiceUnavailable, protocol.ErrorUnavailable)

				if got := log.entriesOf(rep.action); len(got) != 0 {
					t.Fatalf("entries while the store fails = %+v, want none", got)
				}

				fail.Store(false)
				l.expect(t, "retry", rep.end(l, "init"), http.StatusNoContent, "")

				// The count of a full limiter is the count of other keys too, so only a
				// limiter with room puts a count in the entry of the report.
				if got := reportCounts(log.entriesOf(rep.action)); !slices.Equal(got, []bool{room == "room"}) {
					t.Fatalf(
						"counts in the entries after the retry = %v, want one entry, and a count only with room",
						got,
					)
				}

				if got := len(log.suppressedEntries()); got != map[string]int{"room": 0, "no room": 1}[room] {
					t.Fatalf("entries with the count of the limiter = %d, want one only for a full table", got)
				}
			})
		}
	}
}

// reportDown fails each append of the action and takes every other entry.
type reportDown struct {
	*testAudit

	action string
}

func (a reportDown) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if e.Action == a.action {
		return audit.Entry{}, context.DeadlineExceeded
	}

	return a.testAudit.Append(ctx, fence, e)
}

// TestFailedReportsWriteNoCounts proves that a report that cannot be written
// does not fill the installation log: with a full limiter, each retry answers
// 503 and writes no entry with a count.
//
// Removal test: write the count before the report, and each retry writes one.
func TestFailedReportsWriteNoCounts(t *testing.T) {
	t.Parallel()

	for name, rep := range stepReports() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnvWith(t, wiringBackends()[0], func(cfg *runnerapi.Config) {
				base, ok := cfg.Audit.(*testAudit)
				if !ok {
					t.Error("the handler has no test audit log")
				}

				cfg.Audit = reportDown{testAudit: base, action: rep.action}
				cfg.DenialLimiter = fullLimiter()
			})
			l := s.launch()
			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), http.StatusNoContent, "")

			for range 5 {
				l.expect(t, "end", rep.end(l, "init"), http.StatusServiceUnavailable, protocol.ErrorUnavailable)
			}

			if got := log.suppressedEntries(); len(got) != 0 {
				t.Fatalf("entries with a count = %+v, want none", got)
			}
		})
	}
}

// TestAnonymousFloodLeavesRoomForReports proves that a client with no
// credential and many addresses cannot fill the table of the limiter, with one
// network or with many: the first failed sweep of a session still has its entry.
//
// Removal test: call Allow for these clients, and the entry is missing.
func TestAnonymousFloodLeavesRoomForReports(t *testing.T) {
	t.Parallel()

	const maxKeys = 32

	for name, address := range map[string]string{
		"addresses of one network": "[2001:db8::%x]:4000",
		"many networks":            "[2001:db8:%x::1]:4000",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			limiter := denylimit.New(limiterConfig(maxKeys, newFakeClock().Now))
			s, log := newAuditedSessionEnv(t, wiringBackends()[0], limiter)
			l := s.launch()
			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), http.StatusNoContent, "")

			setAddress := actAs(t, s, "192.0.2.1:4000")

			for i := range maxKeys + 2 {
				setAddress(fmt.Sprintf(address, i+1))
				s.sendExchange(s.newExchange(runner.HandoffTokenPrefix + "unknown-token-of-the-flood-test"))
			}

			if got := limiter.Len(); got == 0 || got > maxKeys/4 {
				t.Fatalf("keys after the flood = %d, want 1 to %d", got, maxKeys/4)
			}

			setAddress("192.0.2.1:4000")

			rep := stepReports()["a failed sweep"]
			l.expect(t, "end", rep.end(l, "init"), http.StatusNoContent, "")

			if got := log.entriesOf(rep.action); len(got) != 1 {
				t.Fatalf("entries of the failed sweep = %+v, want one", got)
			}
		})
	}
}
