package runnerapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// restoredJobs is a job reader that a restore can change: it ends the job, or
// it removes it.
type restoredJobs struct {
	runnerapi.JobReader

	mode atomic.Pointer[string]
}

const (
	restoreEnds    = "ends"
	restoreRemoves = "removes"
)

// Get implements runnerapi.JobReader.
func (f *restoredJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	j, err := f.JobReader.Get(ctx, id)

	mode := f.mode.Load()
	if err != nil || mode == nil {
		return j, err
	}

	if *mode == restoreRemoves {
		return job.Job{}, job.ErrNotFound
	}

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		return job.Job{}, err
	}

	j.Spec.Unit, j.Spec.Operation, j.Spec.Executor = unit, job.OperationApply, job.ExecutorRunner
	j.Spec.Steps = []job.Step{testStep("init", job.PhasePlan, false), testStep("plan", job.PhasePlan, false)}
	j.State = job.StateFailed
	j.Restored = &job.RestoreMark{Restore: "rst-1", At: time.UnixMilli(1), State: job.StateRunning, Live: nil}

	return j, nil
}

func (f *restoredJobs) restore(mode string) { f.mode.Store(&mode) }

// lateCase is one late report after a restore.
type lateCase struct {
	name   string
	mode   string
	lapsed bool
	text   string
	reason string
}

func lateCases() []lateCase {
	ended := "a restore ended this job: stop the work and start a new job"
	removed := "a restore removed this job: stop the work and examine the resources of the unit"

	return []lateCase{
		{"job ended, live lease", restoreEnds, false, ended, "restored"},
		{"job ended, lease passed", restoreEnds, true, ended, "restored"},
		{"job removed, live lease", restoreRemoves, false, removed, "job-gone"},
		{"job removed, lease passed", restoreRemoves, true, removed, "job-gone"},
	}
}

// restoredSession opens a session and then applies the restore of tc.
func restoredSession(t *testing.T, b backend, tc lateCase) (*sessionEnv, *launcher, *testAudit) {
	t.Helper()

	return markedSession(t, b, tc, newLateMarks())
}

// lateMarks counts the marks of late reports that the session store keeps. It
// can also stop the clock of the handler.
type lateMarks struct {
	runner.SessionStore

	kept atomic.Int64
	// stopped is the time that the clock of the handler shows, or nil when the
	// clock runs.
	stopped atomic.Pointer[time.Time]
}

// newLateMarks returns a counter with no store. markedSession sets it.
func newLateMarks() *lateMarks {
	return &lateMarks{SessionStore: nil, kept: atomic.Int64{}, stopped: atomic.Pointer[time.Time]{}}
}

func (m *lateMarks) UseNonce(ctx context.Context, subject, nonce string, expires time.Time) error {
	if strings.HasPrefix(nonce, "late:") {
		m.kept.Add(1)
	}

	return m.SessionStore.UseNonce(ctx, subject, nonce, expires)
}

// CheckHandoffToken passes the check to the wrapped store.
func (m *lateMarks) CheckHandoffToken(
	ctx context.Context,
	sum string,
	kind runner.SessionKind,
	now time.Time,
) error {
	return forwardHandoffCheck(ctx, m.SessionStore, sum, kind, now)
}

// check fails the test when the store keeps another number of marks than want.
func (m *lateMarks) check(t *testing.T, of string, want int64) {
	t.Helper()

	if got := m.kept.Load(); got != want {
		t.Fatalf("marks of %s = %d, want %d", of, got, want)
	}
}

// markedSession is restoredSession with marks as the counter of the marks.
func markedSession(t *testing.T, b backend, tc lateCase, marks *lateMarks) (*sessionEnv, *launcher, *testAudit) {
	t.Helper()

	jobs := &restoredJobs{JobReader: nil, mode: atomic.Pointer[string]{}}
	s, log := newAuditedSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
		jobs.JobReader = cfg.Jobs
		cfg.Jobs = jobs
		marks.SessionStore = cfg.Handoffs
		cfg.Handoffs = marks

		now := cfg.Now
		cfg.Now = func() time.Time {
			if at := marks.stopped.Load(); at != nil {
				return *at
			}

			return now()
		}
	})
	l := s.launch()

	jobs.restore(tc.mode)

	if tc.lapsed {
		s.lapse(s.work.Operation)
	}

	return s, l, log
}

// TestLateReportOfAnUnknownStepKeepsNoMark proves that a runner cannot add rows
// to the store with step names that it makes up. The step that the job has
// keeps one mark.
func TestLateReportOfAnUnknownStepKeepsNoMark(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range lateCases() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				marks := newLateMarks()
				s, l, _ := markedSession(t, b, tc, marks)

				for _, step := range []string{"made-up-1", "made-up-2"} {
					status, body := l.do(l.post(stepPath(protocol.PathSessionStepEnd, step), lateStepEnd()))
					checkLateAnswer(t, s, tc, status, body)
				}

				marks.check(t, "unknown steps", 0)

				l.do(l.post(stepPath(protocol.PathSessionStepEnd, "init"), lateStepEnd()))

				want := int64(0)
				if tc.mode == restoreEnds {
					want = 1
				}

				marks.check(t, "the step init", want)
			})
		}
	}
}

// TestLateReportsHaveTheRateOfTheSession proves that the rate of a session also
// limits its reports after the lease of its claim passed.
func TestLateReportsHaveTheRateOfTheSession(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range lateCases() {
			if !tc.lapsed {
				continue
			}

			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				sendLateReportsOverTheRate(t, b, tc)
			})
		}
	}
}

// sendLateReportsOverTheRate sends one late report more than the rate of the session
// allows, and checks the last answer and its log line.
func sendLateReportsOverTheRate(t *testing.T, b backend, tc lateCase) {
	t.Helper()

	const tries = 60

	marks := newLateMarks()
	s, l, _ := markedSession(t, b, tc, marks)

	// The limit is for each second, so a slow machine must not reach the
	// next one.
	at := s.clock.now()
	marks.stopped.Store(&at)

	status, body := l.do(
		l.post(
			protocol.PathSessionFinish,
			protocol.Finish{Succeeded: false, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil},
		),
	)
	checkLateAnswer(t, s, tc, status, body)

	for range tries {
		status, body = l.do(
			l.post(
				protocol.PathSessionFinish,
				protocol.Finish{
					Succeeded:     false,
					Message:       "",
					ResourcesLeft: nil,
					LeaseLost:     false,
					UnstoredState: nil,
				},
			),
		)
	}

	if status != http.StatusTooManyRequests {
		t.Fatalf("report %d = %d %s, want 429", tries+1, status, body)
	}

	if levels := refusedLevels(s.logs.String()); len(levels) != tries+1 || levels[tries] != "WARN" {
		t.Errorf("levels of the refusals = %v, want WARN for the refusal of the rate", levels)
	}
}

// lateStepEnd is the report of a step that ended with the exit code 7.
func lateStepEnd() protocol.StepEnd {
	return protocol.StepEnd{
		ExitCode: 7, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
		CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
		HelperDenials: nil, GitRefusals: nil,
	}
}

// secretMessage is the message of a finish. No audit entry may hold it.
const secretMessage = "apply printed a value"

// TestLateReportAfterARestore proves that a runner that still works on a job
// that a restore ended or removed gets a refusal that names the restore, that
// nothing reaches the recorder or the claimer, and that the audit entry keeps
// the reported result and no text of the runner.
func TestLateReportAfterARestore(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range lateCases() {
			t.Run(b.name+"/"+tc.name+"/step end", func(t *testing.T) {
				t.Parallel()

				s, l, log := restoredSession(t, b, tc)

				status, body := l.do(l.post(stepPath(protocol.PathSessionStepEnd, "init"), lateStepEnd()))
				checkLateAnswer(t, s, tc, status, body)
				checkEndRefusal(t, s, log, tc.reason)
				checkLateEntry(t, log.endRefusals(), "exit code 7;")
			})

			t.Run(b.name+"/"+tc.name+"/finish", func(t *testing.T) {
				t.Parallel()

				s, l, log := restoredSession(t, b, tc)

				status, body := l.do(l.post(
					protocol.PathSessionFinish,
					protocol.Finish{
						Succeeded:     true,
						Message:       secretMessage,
						ResourcesLeft: nil,
						LeaseLost:     false,
						UnstoredState: nil,
					},
				))
				checkLateAnswer(t, s, tc, status, body)

				entries := log.entriesOf("runner.finish.refused")
				checkLateEntry(t, entries, "succeeded true;")
				checkEndRefusalJob(t, s, &entries[0])

				if !strings.Contains(entries[0].Reason, "reason "+tc.reason+";") {
					t.Fatalf("entry = %+v, want the reason %s", entries[0], tc.reason)
				}
			})
		}
	}
}

// TestLateReportTwiceKeepsOneEntry proves that a second send of the same late
// report writes no second entry, and that the reports of two steps in one
// minute both keep their exit code.
func TestLateReportTwiceKeepsOneEntry(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range lateCases() {
			if tc.mode != restoreEnds {
				continue
			}

			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				sendLateReportsTwice(t, b, tc)
			})
		}
	}
}

func sendLateReportsTwice(t *testing.T, b backend, tc lateCase) {
	t.Helper()

	s, l, log := restoredSession(t, b, tc)

	for _, step := range []string{"init", "init", "plan"} {
		status, body := l.do(l.post(stepPath(protocol.PathSessionStepEnd, step), lateStepEnd()))
		checkLateAnswer(t, s, tc, status, body)
	}

	for range 2 {
		status, body := l.do(
			l.post(
				protocol.PathSessionFinish,
				protocol.Finish{
					Succeeded:     false,
					Message:       "",
					ResourcesLeft: nil,
					LeaseLost:     false,
					UnstoredState: nil,
				},
			),
		)
		checkLateAnswer(t, s, tc, status, body)
	}

	ends := log.endRefusals()
	if len(ends) != 2 || !strings.Contains(ends[0].Reason, "step init;") ||
		!strings.Contains(ends[1].Reason, "step plan;") {
		t.Fatalf("entries of the steps = %+v, want one for init and one for plan", ends)
	}

	if got := log.entriesOf("runner.finish.refused"); len(got) != 1 {
		t.Fatalf("entries of the finish = %+v, want 1", got)
	}
}

// checkLateAnswer checks that the answer is claim-lost with the text of the
// restore, and that the request reached no store of the job.
func checkLateAnswer(t *testing.T, s *sessionEnv, tc lateCase, status int, body []byte) {
	t.Helper()

	var got protocol.Error

	decode(t, body, &got)

	if status != http.StatusConflict || got.Code != protocol.ErrorClaimLost || got.Message != tc.text {
		t.Fatalf("answer = %d %s, want 409 claim-lost with the text %q", status, body, tc.text)
	}

	if calls := s.jobs.called(); len(calls) != 0 || s.claimer.finished.Load() != 0 {
		t.Fatalf("recorder calls = %v, finishes = %d, want none", calls, s.claimer.finished.Load())
	}
}

// checkLateEntry checks that entries holds one denial with the result and with
// no text of the runner.
func checkLateEntry(t *testing.T, entries []audit.Entry, result string) {
	t.Helper()

	if len(entries) != 1 {
		t.Fatalf("entries = %+v, want 1", entries)
	}

	e := entries[0]
	if e.Outcome != audit.OutcomeDenied || !strings.Contains(e.Reason, result) ||
		!strings.Contains(e.Reason, "stored no state") || strings.Contains(e.Reason, secretMessage) {
		t.Fatalf("entry = %+v, want a denial with %q, the fate of the state and no message", e, result)
	}
}

// TestRestoredJobGetsNoMoreTime proves that a session of a job that a restore
// ended or removed cannot renew its claim.
func TestRestoredJobGetsNoMoreTime(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range lateCases() {
			if tc.lapsed {
				continue
			}

			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s, l, _ := restoredSession(t, b, tc)
				before := s.opState().Claim.ExpiresAt

				status, body := l.do(l.post(protocol.PathSessionRenew, nil))
				checkLateAnswer(t, s, tc, status, body)

				if after := s.opState().Claim.ExpiresAt; !after.Equal(before) {
					t.Fatalf("lease end = %v, want %v", after, before)
				}
			})
		}
	}
}

// TestForgedLateReportKeepsNoResult proves that a late report whose proof does
// not verify writes no entry with a result.
func TestForgedLateReportKeepsNoResult(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			_, l, log := restoredSession(t, b, lateCases()[1])
			_, other := newKeyPair(t)

			c := l.post(
				protocol.PathSessionFinish,
				protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil},
			)
			c.key = other

			if status, body := l.do(c); status < http.StatusBadRequest {
				t.Fatalf("answer = %d %s, want a refusal", status, body)
			}

			if entries := log.entriesOf("runner.finish.refused"); len(entries) != 0 {
				t.Fatalf("entries = %+v, want none", entries)
			}
		})
	}
}

// TestLateStepEndWithNoExitCode proves that a late step end with no exit code
// writes no entry of a late report: the entry would name the exit code 0.
func TestLateStepEndWithNoExitCode(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range lateCases() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				lateEndWithNoExitCode(t, b, tc)
			})
		}
	}
}

// lateEndWithNoExitCode sends one step end with no exit code after a restore.
func lateEndWithNoExitCode(t *testing.T, b backend, tc lateCase) {
	t.Helper()

	s, l, log := restoredSession(t, b, tc)

	var body map[string]any
	if err := json.Unmarshal(encodeBody(s.t, lateStepEnd()), &body); err != nil {
		t.Fatalf("decode the step end: %v", err)
	}

	delete(body, "exitCode")

	status, answer := l.do(l.post(stepPath(protocol.PathSessionStepEnd, "init"), body))
	if status < http.StatusBadRequest {
		t.Fatalf("answer = %d %s, want a refusal", status, answer)
	}

	refusals := log.endRefusals()
	for i := range refusals {
		if strings.Contains(refusals[i].Reason, "exit code") {
			t.Fatalf("entry = %q, want none with an exit code", refusals[i].Reason)
		}
	}
}

// TestRestoredJobGetsNoClaim proves the layer of the claims route alone: the job
// token still passes and the job names a base that exists, and the server
// stores no claim for a job that a restore ended or removed.
func TestRestoredJobGetsNoClaim(t *testing.T) {
	t.Parallel()

	for _, tc := range lateCases() {
		if tc.lapsed {
			continue
		}

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			jobs := &restoredJobs{JobReader: nil, mode: atomic.Pointer[string]{}}
			log := newTestAudit()
			w := newClaimWorldWith(t, allowAllAuthorizer{},
				func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b },
				func(cfg *runnerapi.Config) {
					jobs.JobReader = cfg.Jobs
					cfg.Jobs = jobs
					cfg.Audit = log
				})

			jobs.restore(tc.mode)

			status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
				registerBody(w, "job-1", "aws_instance.a"))

			if got := decodeClaimError(t, raw); status != http.StatusConflict || got.Message != tc.text {
				t.Fatalf("claim = %d %s, want 409 with %q", status, raw, tc.text)
			}

			claims, err := w.store.ListClaims(t.Context(), workspace.ID(w.wsID))
			if err != nil || len(claims) != 0 {
				t.Fatalf("claims = %+v, %v; want none", claims, err)
			}

			entries := log.entriesOf(string(identity.ActionUnitClaimRegister))
			if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied ||
				!strings.Contains(entries[0].Reason, "reason "+tc.reason+"; job job-1") {
				t.Fatalf("entries = %+v, want one denial with the reason %s", entries, tc.reason)
			}
		})
	}
}
