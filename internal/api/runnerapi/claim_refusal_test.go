package runnerapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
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
		{"image pull failed", protocol.ReleaseRequest{Reason: "image-pull-failed", ExitCode: nil, Refusal: ""}, ""},
		{
			"sandbox start failed",
			protocol.ReleaseRequest{Reason: "sandbox-start-failed", ExitCode: nil, Refusal: ""},
			"",
		},
		{"work refused", protocol.ReleaseRequest{Reason: "work-refused", ExitCode: nil, Refusal: ""}, ""},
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

			if got := re.rc.releaseReasons(); len(got) != 1 || string(got[0]) != tc.req.Reason {
				t.Fatalf("release reasons = %v, want [%s]", got, tc.req.Reason)
			}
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
		{
			"failed image pull with an exit code",
			protocol.ReleaseRequest{Reason: "image-pull-failed", ExitCode: new(67), Refusal: ""},
		},
		{
			"failed sandbox with a refusal code",
			protocol.ReleaseRequest{Reason: "sandbox-start-failed", ExitCode: nil, Refusal: "volume"},
		},
		{
			"refused work with a refusal code",
			protocol.ReleaseRequest{Reason: "work-refused", ExitCode: nil, Refusal: "volume"},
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

// TestReleaseClaimRecordsAnotherReason proves that a reason that is not one of
// the two refusals releases the claim as a give-back, writes no claim-refused
// entry, and writes one claim-released entry that holds the reason.
func TestReleaseClaimRecordsAnotherReason(t *testing.T) {
	t.Parallel()

	for _, reason := range []string{"image pull failed", "Launcher-Exit", "", "Größe überschritten"} {
		t.Run(strconv.Quote(reason), func(t *testing.T) {
			t.Parallel()

			re := newRefusalEnv(t)

			status, body := re.release(protocol.ReleaseRequest{Reason: reason, ExitCode: nil, Refusal: ""})
			if status != http.StatusNoContent {
				t.Fatalf("release = %d %s, want 204", status, body)
			}

			re.checkGiveBackRecorded(t, reason)
		})
	}
}

// TestReleaseClaimFailsWhenTheReleasedEntryFails proves that a release whose
// claim-released entry cannot be appended answers an error, and that the
// release stays: the claim is not given back twice and not taken again.
func TestReleaseClaimFailsWhenTheReleasedEntryFails(t *testing.T) {
	t.Parallel()

	re := newRefusalEnv(t)
	re.aud.setFail(true)

	status, body := re.release(protocol.ReleaseRequest{Reason: "image pull failed", ExitCode: nil, Refusal: ""})
	if status < http.StatusInternalServerError {
		t.Fatalf("release = %d %s, want an error answer", status, body)
	}

	if got := re.rc.releaseReasons(); len(got) != 1 || got[0] != job.ReleaseGiveBack {
		t.Fatalf("release reasons = %v, want [give-back]: the release stays", got)
	}

	if n := len(claimReleasedEntries(re.aud.testAudit)); n != 0 {
		t.Fatalf("claim-released entries = %d, want 0", n)
	}
}

// checkGiveBackRecorded checks that the release was a give-back with no
// claim-refused entry, and that one claim-released entry holds the reason.
func (re *refusalEnv) checkGiveBackRecorded(t *testing.T, reason string) {
	t.Helper()

	if n := len(claimRefusedEntries(re.aud.testAudit)); n != 0 {
		t.Fatalf("claim-refused entries = %d, want 0", n)
	}

	if got := re.rc.releaseReasons(); len(got) != 1 || got[0] != job.ReleaseGiveBack {
		t.Fatalf("release reasons = %v, want [give-back]", got)
	}

	entries := claimReleasedEntries(re.aud.testAudit)
	if len(entries) != 1 {
		t.Fatalf("claim-released entries = %d, want 1", len(entries))
	}

	e := &entries[0]
	op, _ := refusalChange(e, "operation")
	got, _ := refusalChange(e, "reason")

	if e.Outcome != audit.OutcomeSuccess || e.Subject != re.runner.id || e.Reason != reason ||
		got != reason || op != re.work.Operation {
		t.Fatalf("entry = %+v, want success by the runner with the reason %q and the operation", e, reason)
	}
}

// TestReleaseClaimRefusesAHostileReason proves the boundary layer: a reason
// with CR, LF, another rune that is not printable or more than the limit gets
// 400 invalid, releases nothing, writes no claim-released entry, and writes
// one refusal entry that holds no byte of the reason.
func TestReleaseClaimRefusesAHostileReason(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, reason string }{
		{"CR LF", "step-user-refused\r\nx"},
		{"LF with a fake log line", "canceled\nlevel=ERROR msg=hostile-reason"},
		{"tab", "hostile\treason"},
		{"escape", "hostile-reason\x1b[31m"},
		{"right-to-left override", "hostile-reason\u202e"},
		{"over the limit", "hostile-reason" + strings.Repeat("a", runner.MaxReleaseReasonBytes)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			re := newRefusalEnv(t)

			reason, err := json.Marshal(tc.reason)
			if err != nil {
				t.Fatalf("encode reason: %v", err)
			}

			status, body := re.runner.call(opPath(re.work.Operation, "release"),
				json.RawMessage(`{"reason":`+string(reason)+`}`))
			re.checkReasonRefused(t, status, body)
		})
	}
}

// checkReasonRefused checks that a release with a hostile reason got 400
// invalid, released nothing, wrote no claim-released entry, and wrote one
// refusal entry. Neither the answer nor the entry holds the reason.
func (re *refusalEnv) checkReasonRefused(t *testing.T, status int, body []byte) {
	t.Helper()

	if status != http.StatusBadRequest || errorCode(t, body) != protocol.ErrorInvalid {
		t.Fatalf("release = %d %s, want 400 invalid", status, body)
	}

	if strings.Contains(string(body), "hostile-reason") {
		t.Fatalf("answer %s holds the reason", body)
	}

	if n := re.rc.released.Load(); n != 0 {
		t.Fatalf("the claimer released %d phases, want 0", n)
	}

	if n := len(claimReleasedEntries(re.aud.testAudit)); n != 0 {
		t.Fatalf("claim-released entries = %d, want 0", n)
	}

	denials := re.aud.entriesOf("runner.claim.release.refused")
	if len(denials) != 1 || denials[0].Outcome != audit.OutcomeDenied ||
		strings.Contains(fmt.Sprint(denials[0]), "hostile-reason") {
		t.Fatalf("refusal entries = %+v, want one denied entry with no byte of the reason", denials)
	}
}

// claimReleasedEntries returns the claim-released entries of a.
func claimReleasedEntries(a *testAudit) []audit.Entry {
	var out []audit.Entry

	all := a.entriesOf(string(job.ActionRunnerClaim))
	for i := range all {
		if v, ok := refusalChange(&all[i], "event"); ok && v == string(runner.EventClaimReleased) {
			out = append(out, all[i])
		}
	}

	return out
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

// TestRecordClaimReleaseCleansTheReason proves the record layer alone: a
// reason that no boundary check refused reaches the entry with no CR, LF or
// other rune that is not printable, and with no more than the limit.
func TestRecordClaimReleaseCleansTheReason(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, reason, want string }{
		{"CR LF", "canceled\r\nlevel=ERROR msg=fake", "canceledlevel=ERROR msg=fake"},
		{"escape and override", "a\x1b[31m\u202eb", "a[31mb"},
		{"invalid UTF-8", "a\xffb", "ab"},
		{
			"over the limit", strings.Repeat("a", runner.MaxReleaseReasonBytes+10),
			strings.Repeat("a", runner.MaxReleaseReasonBytes),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			re := newRefusalEnv(t)

			rn, err := re.e.store.runners.Runner(t.Context(), re.runner.id)
			if err != nil {
				t.Fatalf("read runner: %v", err)
			}

			err = runnerapi.RecordClaimRelease(t.Context(), re.e.handler, &rn, re.work.Operation, tc.reason)
			if err != nil {
				t.Fatalf("record: %v", err)
			}

			entries := claimReleasedEntries(re.aud.testAudit)
			if len(entries) != 1 {
				t.Fatalf("claim-released entries = %d, want 1", len(entries))
			}

			got, _ := refusalChange(&entries[0], "reason")
			if got != tc.want || entries[0].Reason != tc.want {
				t.Fatalf("recorded reason = %q and %q, want %q", got, entries[0].Reason, tc.want)
			}
		})
	}
}
