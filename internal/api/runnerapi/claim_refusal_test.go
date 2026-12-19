package runnerapi_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// refusalClaimer is a claimer that counts the refusals of a phase as the
// durable claimer does, and that can fail a release. It reads the job state
// for the handler.
type refusalClaimer struct {
	*opsClaimer

	mu         sync.Mutex
	releaseErr error
	refusals   map[job.ID]int
	failed     map[job.ID]bool
	// auditedBefore is the number of releases that the claimer had seen when
	// the handler appended each entry.
	releasesSeen int
}

func (c *refusalClaimer) Release(ctx context.Context, p job.PhaseClaim, reason job.ReleaseReason) error {
	c.mu.Lock()
	err := c.releaseErr
	c.mu.Unlock()

	if err != nil {
		return err
	}

	if relErr := c.opsClaimer.Release(ctx, p, reason); relErr != nil {
		return relErr
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.releasesSeen++

	if reason.Counts() {
		c.refusals[p.Job]++
		if c.refusals[p.Job] >= job.MaxRefusals {
			c.failed[p.Job] = true
		}
	}

	return nil
}

func (c *refusalClaimer) Get(_ context.Context, id job.ID) (job.Job, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var j job.Job

	j.ID = id
	j.State = job.StateRunning

	if c.failed[id] {
		j.State = job.StateFailed
	}

	return j, nil
}

func (c *refusalClaimer) setReleaseErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.releaseErr = err
}

func (c *refusalClaimer) seen() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.releasesSeen
}

var errRefusalAppend = errors.New("the audit store is down")

// refusalAudit is an audit store that records how many releases the claimer had
// done at each append, and that can fail.
type refusalAudit struct {
	*testAudit

	claimer *refusalClaimer
	mu      sync.Mutex
	fail    bool
	seenAt  []int
}

func (a *refusalAudit) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	failing := a.fail
	a.seenAt = append(a.seenAt, a.claimer.seen())
	a.mu.Unlock()

	if failing {
		return audit.Entry{}, errRefusalAppend
	}

	return a.testAudit.Append(ctx, fence, e)
}

func (a *refusalAudit) setFail(fail bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.fail = fail
}

// claimRefusedEntries returns the entries of the event claim-refused.
func claimRefusedEntries(a *testAudit) []audit.Entry {
	var out []audit.Entry

	all := a.entriesOf(string(job.ActionRunnerClaim))
	for i := range all {
		if v, ok := refusalChange(&all[i], "event"); ok && v == string(runner.EventClaimRefused) {
			out = append(out, all[i])
		}
	}

	return out
}

func refusalChange(e *audit.Entry, key string) (string, bool) {
	for i := range e.Changes {
		if e.Changes[i].Key == key {
			return e.Changes[i].New, true
		}
	}

	return "", false
}

// refusalEnv serves a handler with a refusal claimer and an audit store, and
// joins one runner that holds a claim.
type refusalEnv struct {
	e       *env
	rc      *refusalClaimer
	aud     *refusalAudit
	runner  *fakeRunner
	pool    string
	work    *protocol.Work
	timeout time.Duration
}

func newRefusalEnv(t *testing.T) *refusalEnv {
	t.Helper()

	re := &refusalEnv{
		e: nil, rc: nil, runner: nil, pool: "", work: nil, timeout: 2 * time.Second,
		aud: &refusalAudit{testAudit: newTestAudit(), claimer: nil, mu: sync.Mutex{}, fail: false, seenAt: nil},
	}

	re.e = newEnvServing(t, openSQLite, func(s stores, opts *serveOptions) {
		re.rc = &refusalClaimer{
			opsClaimer: &opsClaimer{ops: s.operations, released: atomic.Int64{}, mu: sync.Mutex{}, reasons: nil},
			mu:         sync.Mutex{}, releaseErr: nil, refusals: map[job.ID]int{}, failed: map[job.ID]bool{},
			releasesSeen: 0,
		}
		re.aud.claimer = re.rc
		opts.claimer = re.rc
		opts.jobs = re.rc
		opts.mutate = func(cfg *runnerapi.Config) { cfg.Audit = re.aud }
	})

	re.pool = re.e.createPool()
	re.runner = re.e.newRunner("builder-1")

	if status, body := re.runner.join(re.pool, re.e.joinToken(re.pool)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}

	re.e.startOperation(re.pool)
	re.claim(t)

	return re
}

// claim polls for the claim of the operation.
func (re *refusalEnv) claim(t *testing.T) {
	t.Helper()

	re.work = re.runner.poll(re.timeout)
	if re.work == nil {
		t.Fatal("poll = 204, want work")
	}
}

func (re *refusalEnv) release(body any) (int, []byte) {
	re.e.t.Helper()

	return re.runner.call(opPath(re.work.Operation, "release"), body)
}

// TestReleaseClaimAuditsARefusal proves that a release with a refusal reason
// releases the claim first, then writes one entry with the outcome denied, and
// that the allowlist of reasons and exit codes refuses the rest.
func TestReleaseClaimAuditsARefusal(t *testing.T) {
	t.Parallel()

	recorded := []struct {
		name string
		req  protocol.ReleaseRequest
		exit string
	}{
		{"step user refused", protocol.ReleaseRequest{Reason: "step-user-refused", ExitCode: nil, Refusal: ""}, ""},
		{"launcher exit 64", protocol.ReleaseRequest{Reason: "launcher-exit", ExitCode: new(64), Refusal: ""}, "64"},
		{"launcher exit 65", protocol.ReleaseRequest{Reason: "launcher-exit", ExitCode: new(65), Refusal: ""}, "65"},
		{"launcher exit 66", protocol.ReleaseRequest{Reason: "launcher-exit", ExitCode: new(66), Refusal: ""}, "66"},
		{"launcher exit 67", protocol.ReleaseRequest{Reason: "launcher-exit", ExitCode: new(67), Refusal: ""}, "67"},
	}

	for _, tc := range recorded {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			re := newRefusalEnv(t)

			if status, body := re.release(tc.req); status != http.StatusNoContent {
				t.Fatalf("release = %d %s, want 204", status, body)
			}

			entries := claimRefusedEntries(re.aud.testAudit)
			if len(entries) != 1 {
				t.Fatalf("entries = %d, want 1", len(entries))
			}

			checkRefusalEntry(t, re, &entries[0], tc.req.Reason, tc.exit)
		})
	}
}

// checkRefusalEntry checks the entry of a released refusal: the outcome, the
// subject, the changes, and that the append came after the release.
func checkRefusalEntry(t *testing.T, re *refusalEnv, e *audit.Entry, reason, exit string) {
	t.Helper()

	if e.Outcome != audit.OutcomeDenied || e.Subject != re.runner.id {
		t.Fatalf("entry outcome = %s, subject %q; want denied with a runner subject", e.Outcome, e.Subject)
	}

	if got, _ := refusalChange(e, "reason"); got != reason {
		t.Fatalf("change reason = %q, want %q", got, reason)
	}

	if got, ok := refusalChange(e, "exitCode"); got != exit || ok != (exit != "") {
		t.Fatalf("change exitCode = %q (%t), want %q", got, ok, exit)
	}

	if got, _ := refusalChange(e, "release"); got != "released" {
		t.Fatalf("change release = %q, want released", got)
	}

	// The release comes first: the claimer had released once when the handler
	// appended the entry.
	if len(re.aud.seenAt) != 1 || re.aud.seenAt[0] != 1 {
		t.Fatalf("releases seen at the append = %v, want [1]: the entry follows the release", re.aud.seenAt)
	}

	if got := re.rc.releaseReasons(); len(got) != 1 {
		t.Fatalf("release reasons = %v, want one", got)
	}
}

// TestReleaseClaimRefusesHostileRequests proves that the allowlist refuses an
// exit code or a reason that is not allowed: 400 invalid, no release, no entry.
func TestReleaseClaimRefusesHostileRequests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  any
	}{
		{"launcher exit 0", protocol.ReleaseRequest{Reason: "launcher-exit", ExitCode: new(0), Refusal: ""}},
		{"launcher exit 1", protocol.ReleaseRequest{Reason: "launcher-exit", ExitCode: new(1), Refusal: ""}},
		{"launcher exit 68", protocol.ReleaseRequest{Reason: "launcher-exit", ExitCode: new(68), Refusal: ""}},
		{"launcher exit negative", protocol.ReleaseRequest{Reason: "launcher-exit", ExitCode: new(-67), Refusal: ""}},
		{
			"launcher exit above 255",
			protocol.ReleaseRequest{Reason: "launcher-exit", ExitCode: new(256 + 67), Refusal: ""},
		},
		{"launcher exit with none", protocol.ReleaseRequest{Reason: "launcher-exit", ExitCode: nil, Refusal: ""}},
		{
			"refusal with an exit code",
			protocol.ReleaseRequest{Reason: "step-user-refused", ExitCode: new(67), Refusal: ""},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			re := newRefusalEnv(t)

			status, body := re.release(tc.req)
			if status != http.StatusBadRequest {
				t.Fatalf("release = %d %s, want 400", status, body)
			}

			if n := len(claimRefusedEntries(re.aud.testAudit)); n != 0 {
				t.Fatalf("entries = %d, want 0", n)
			}

			if n := re.rc.released.Load(); n != 0 {
				t.Fatalf("the claimer released %d phases, want 0", n)
			}
		})
	}
}

// TestReleaseClaimKeepsAnotherReasonPlain proves that a reason that is not one
// of the two releases the claim and writes no entry, also with CR and LF.
func TestReleaseClaimKeepsAnotherReasonPlain(t *testing.T) {
	t.Parallel()

	for _, reason := range []string{"image pull failed", "step-user-refused\r\nx", "Launcher-Exit"} {
		t.Run(strconv.Quote(reason), func(t *testing.T) {
			t.Parallel()

			re := newRefusalEnv(t)

			status, body := re.release(protocol.ReleaseRequest{Reason: reason, ExitCode: nil, Refusal: ""})
			if status != http.StatusNoContent {
				t.Fatalf("release = %d %s, want 204", status, body)
			}

			if n := len(claimRefusedEntries(re.aud.testAudit)); n != 0 {
				t.Fatalf("entries = %d, want 0", n)
			}

			if got := re.rc.releaseReasons(); len(got) != 1 || got[0] != job.ReleaseGiveBack {
				t.Fatalf("release reasons = %v, want [give-back]", got)
			}
		})
	}
}

// TestReleaseClaimAuditsAFailedRelease proves that a release that fails writes
// an entry with the result failed and answers with an error, and that an audit
// store that fails leaves the release in place and answers with an error.
func TestReleaseClaimAuditsAFailedRelease(t *testing.T) {
	t.Parallel()

	req := protocol.ReleaseRequest{Reason: "step-user-refused", ExitCode: nil, Refusal: ""}

	t.Run("release fails", func(t *testing.T) {
		t.Parallel()

		re := newRefusalEnv(t)
		re.rc.setReleaseErr(errRefusalAppend)

		if status, body := re.release(req); status < http.StatusInternalServerError {
			t.Fatalf("release = %d %s, want an error answer", status, body)
		}

		entries := claimRefusedEntries(re.aud.testAudit)
		if len(entries) != 1 {
			t.Fatalf("entries = %d, want 1", len(entries))
		}

		if got, _ := refusalChange(&entries[0], "release"); got != "failed" {
			t.Fatalf("change release = %q, want failed", got)
		}
	})

	t.Run("audit fails", func(t *testing.T) {
		t.Parallel()

		re := newRefusalEnv(t)
		re.aud.setFail(true)

		if status, body := re.release(req); status < http.StatusInternalServerError {
			t.Fatalf("release = %d %s, want an error answer", status, body)
		}

		if got := re.rc.releaseReasons(); len(got) != 1 || got[0] != job.ReleaseStepUserRefused {
			t.Fatalf("release reasons = %v, want [step-user-refused]: the release stays", got)
		}
	})
}

// TestReleaseClaimFailsThePhaseAfterThreeRefusals proves that the entry of the
// third refusal names the failed phase, and that the first two name a release.
func TestReleaseClaimFailsThePhaseAfterThreeRefusals(t *testing.T) {
	t.Parallel()

	re := newRefusalEnv(t)
	req := protocol.ReleaseRequest{Reason: "step-user-refused", ExitCode: nil, Refusal: ""}

	for n := 1; n <= job.MaxRefusals; n++ {
		if n > 1 {
			re.claim(t)
		}

		if status, body := re.release(req); status != http.StatusNoContent {
			t.Fatalf("release %d = %d %s, want 204", n, status, body)
		}
	}

	entries := claimRefusedEntries(re.aud.testAudit)
	if len(entries) != job.MaxRefusals {
		t.Fatalf("entries = %d, want %d", len(entries), job.MaxRefusals)
	}

	want := []string{"released", "released", "phase-failed"}
	for i := range entries {
		if got, _ := refusalChange(&entries[i], "release"); got != want[i] {
			t.Fatalf("entry %d release = %q, want %q", i+1, got, want[i])
		}
	}
}
