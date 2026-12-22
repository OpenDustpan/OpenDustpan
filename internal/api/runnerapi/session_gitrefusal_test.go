package runnerapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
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

// gitRefusalEnd returns the call of the step end of the step init with the
// refused git requests of the launcher.
func gitRefusalEnd(l *launcher, refusals []protocol.GitRefusal) lcall {
	return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
		ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
		CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
		HelperDenials: nil, GitRefusals: refusals,
	})
}

// otherRepository returns one refusal of a request for repo.
func otherRepository(repo string) protocol.GitRefusal {
	return protocol.GitRefusal{Reason: protocol.GitRefusedRepository, Repository: repo, Count: 1}
}

// gitRefusalEntries returns the audit entries of the refused git requests.
func (a *testAudit) gitRefusalEntries() []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	var out []audit.Entry

	for i := range a.entries {
		if a.entries[i].Action == "source:fetch" {
			out = append(out, a.entries[i])
		}
	}

	return out
}

// manyGitRefusals returns n refusals of different repositories.
func manyGitRefusals(n int) []protocol.GitRefusal {
	out := make([]protocol.GitRefusal, 0, n)
	for i := range n {
		out = append(out, otherRepository(fmt.Sprintf("acme/other-%d", i)))
	}

	return out
}

// hostileGitRefusals returns the lists that the server refuses, with a part of
// the error text of the check that refuses each.
func hostileGitRefusals() map[string]struct {
	list []protocol.GitRefusal
	want string
} {
	type row = struct {
		list []protocol.GitRefusal
		want string
	}

	const (
		badRepo   = "is not a repository path"
		badReason = "reason is not valid"
		badCount  = "count is 1 to"
	)

	one := func(reason protocol.GitRefusedReason, repo string, count int64) []protocol.GitRefusal {
		return []protocol.GitRefusal{{Reason: reason, Repository: repo, Count: count}}
	}

	rows := map[string]row{
		"too many entries":       {manyGitRefusals(protocol.MaxGitRefusals + 1), "at most 16"},
		"an unknown reason":      {one("other", "", 1), badReason},
		"an empty reason":        {one("", "", 1), badReason},
		"a reason with LF":       {one("git-no-path\n", "", 1), badReason},
		"a reason of the server": {one("git-token-refused", "", 1), badReason},
		"a repository with another reason": {
			one(protocol.GitRefusedNoPath, "acme/other", 1), "only the git refusal reason git-other-repository",
		},
		"a count of zero":         {one(protocol.GitRefusedNoPath, "", 0), badCount},
		"a negative count":        {one(protocol.GitRefusedNoPath, "", -1), badCount},
		"a count above the limit": {one(protocol.GitRefusedNoPath, "", protocol.MaxGitRefusalCount+1), badCount},
		"one refusal twice": {
			[]protocol.GitRefusal{otherRepository("acme/other"), otherRepository("ACME/Other")}, "listed twice",
		},
	}

	for name, repo := range map[string]string{
		"no repository": "", "no owner": "canary", "a parent part": "canary/../x", "a line break": "canary/x\nx",
		"an escape": "canary/\x1b[2J", "a percent sign": "canary%2Fx", "an address": "https://evil.test/canary/x",
		"a repository that is not ASCII": "canary/\u0456", "a repository that is too long": "canary/" + strings.Repeat("a", 1024),
		"a user name": "canary@evil/x",
	} {
		rows[name] = row{[]protocol.GitRefusal{otherRepository(repo)}, badRepo}
	}

	return rows
}

// TestCheckGitRefusals sends each hostile list straight to the check of the
// refused git requests of a step end. The error is ErrInvalid, names the check,
// and holds no text of the list.
//
// Removal test: remove one check of checkGitRefusals, and its rows give no
// error or the error of another check.
func TestCheckGitRefusals(t *testing.T) {
	t.Parallel()

	for name, tc := range hostileGitRefusals() {
		err := runnerapi.RunGitRefusalsCheck(tc.list)
		if !errors.Is(err, runner.ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: check = %v, want ErrInvalid with %q", name, err, tc.want)

			continue
		}

		if strings.Contains(err.Error(), "canary") {
			t.Errorf("%s: the error %q holds the text of the launcher", name, err)
		}
	}

	valid := append(manyGitRefusals(protocol.MaxGitRefusals-3),
		protocol.GitRefusal{Reason: protocol.GitRefusedNoPath, Repository: "", Count: 1},
		protocol.GitRefusal{Reason: protocol.GitRefusedPath, Repository: "", Count: protocol.MaxGitRefusalCount},
		protocol.GitRefusal{Reason: protocol.GitRefusedMore, Repository: "", Count: 7})
	for name, list := range map[string][]protocol.GitRefusal{"none": nil, "the most entries": valid} {
		if err := runnerapi.RunGitRefusalsCheck(list); err != nil {
			t.Errorf("%s: check = %v, want no error", name, err)
		}
	}
}

// TestStepEndHostileGitRefusals sends each hostile list to the route. The step
// end is refused with 400 and one entry of the refused end, and no entry of a
// git request is written.
//
// Removal test: remove the call of checkGitRefusals, and the step end stores.
func TestStepEndHostileGitRefusals(t *testing.T) {
	t.Parallel()

	b := wiringBackends()[0]

	for name, tc := range hostileGitRefusals() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
			l.expect(t, "end with hostile git refusals", gitRefusalEnd(l, tc.list),
				http.StatusBadRequest, protocol.ErrorInvalid)

			if code, ok := s.jobs.endedCode(); ok {
				t.Fatalf("stored exit code = %d, want the step end refused", code)
			}

			checkEndRefusal(t, s, log, "invalid")

			if got := log.gitRefusalEntries(); len(got) != 0 {
				t.Fatalf("entries of git requests = %+v, want none", got)
			}
		})
	}
}

// TestStepEndGitRefusalEntries proves the denied audit entry of each refused
// git request: the outcome denied, the action source:fetch, and the session,
// the namespace, the job, the unit and the step of the claim. The repository,
// the reason and the count come from the launcher. A repeat of the same end
// writes no more entries, so a launcher cannot fill the log.
//
// Removal test: remove the call of recordStepGitRefusals, and no entry is
// written. Remove the limiter, and the repeat writes the entries again.
func TestStepEndGitRefusalEntries(t *testing.T) {
	t.Parallel()

	refusals := []protocol.GitRefusal{
		{Reason: protocol.GitRefusedRepository, Repository: "acme/other", Count: 3},
		{Reason: protocol.GitRefusedNoPath, Repository: "", Count: 1},
		{Reason: protocol.GitRefusedPath, Repository: "", Count: 2},
	}

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")

			for range 3 {
				l.expect(t, "end with git refusals", gitRefusalEnd(l, refusals), http.StatusNoContent, "")
			}

			got := log.gitRefusalEntries()
			if len(got) != len(refusals) {
				t.Fatalf("entries = %+v, want one for each of the %d refusals", got, len(refusals))
			}

			for i, g := range refusals {
				checkGitRefusalEntry(t, s, l, &got[i], g)
			}
		})
	}
}

// checkGitRefusalEntry checks the entry e of the refusal g.
func checkGitRefusalEntry(t *testing.T, s *sessionEnv, l *launcher, e *audit.Entry, g protocol.GitRefusal) {
	t.Helper()

	if e.Outcome != audit.OutcomeDenied || e.Kind != audit.KindSecurity || e.Subject != l.id ||
		e.Namespace != "acme" || e.JobID != s.work.Job || e.Object != "opentofu:acme/network" ||
		e.Reason != string(g.Reason) {
		t.Errorf("entry = %+v, want a denial with the session, the job and the unit of the claim", *e)
	}

	for key, want := range map[string]string{
		"event": "git-request-refused", "step": "init", "reason": string(g.Reason), "count": strconv.FormatInt(g.Count, 10),
	} {
		if !holdsChange(*e, key, want) {
			t.Errorf("the entry names no %s %q: %+v", key, want, e.Changes)
		}
	}

	if repo, ok := changeValue(*e, "repository"); repo != g.Repository || ok != (g.Repository != "") {
		t.Errorf("the entry names the repository %q, want %q", repo, g.Repository)
	}
}

// failingGitRefusalAudit fails the append of the second entry of a git request
// while fail is set. Every other entry goes to the test audit.
type failingGitRefusalAudit struct {
	*testAudit

	fail atomic.Bool
}

func (a *failingGitRefusalAudit) Append(
	ctx context.Context, fence namespace.Fence, e audit.Entry,
) (audit.Entry, error) {
	if a.fail.Load() && e.Action == "source:fetch" && e.Reason == string(protocol.GitRefusedNoPath) {
		return audit.Entry{}, context.DeadlineExceeded
	}

	return a.testAudit.Append(ctx, fence, e)
}

// TestStepEndGitRefusalAuditFails proves that a refusal is not lost when the
// audit store fails: the step end answers 503, and the retry writes each entry.
//
// Removal test: ignore the error of the append, or keep the write of the
// limiter, and the entry is missing after the retry.
func TestStepEndGitRefusalAuditFails(t *testing.T) {
	t.Parallel()

	failing := &failingGitRefusalAudit{testAudit: nil, fail: atomic.Bool{}}
	failing.fail.Store(true)

	s, log := newAuditedSessionEnvWith(t, wiringBackends()[0], func(cfg *runnerapi.Config) {
		base, ok := cfg.Audit.(*testAudit)
		if !ok {
			t.Error("the handler has no test audit log")
		}

		failing.testAudit = base
		cfg.Audit = failing
	})
	l := s.launch()

	refusals := []protocol.GitRefusal{{Reason: protocol.GitRefusedNoPath, Repository: "", Count: 1}}

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	l.expect(t, "end with the audit down", gitRefusalEnd(l, refusals),
		http.StatusServiceUnavailable, protocol.ErrorUnavailable)

	if got := log.gitRefusalEntries(); len(got) != 0 {
		t.Fatalf("entries = %+v, want none while the store fails", got)
	}

	failing.fail.Store(false)

	l.expect(t, "retry", gitRefusalEnd(l, refusals), http.StatusNoContent, "")

	got := log.gitRefusalEntries()
	if len(got) != 1 || !holdsChange(got[0], "suppressed", "1") {
		t.Fatalf("entries after the retry = %+v, want one that counts the failed report", got)
	}
}

// TestStepEndGitRefusalsFullLimiter proves that a full table of the limiter
// does not remove the entries: the first end writes its entries and the count
// of the limiter.
func TestStepEndGitRefusalsFullLimiter(t *testing.T) {
	t.Parallel()

	limiter := denylimit.New(denylimit.Config{Window: 0, MaxKeys: 1, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: nil})
	limiter.Allow(denylimit.Key{Principal: "other", Action: "a", Kind: "k", Scope: "s"})

	s, log := newAuditedSessionEnv(t, wiringBackends()[0], limiter)
	l := s.launch()

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	l.expect(t, "end", gitRefusalEnd(l, manyGitRefusals(2)), http.StatusNoContent, "")

	if got := log.gitRefusalEntries(); len(got) != 2 {
		t.Fatalf("entries = %+v, want 2", got)
	}

	var counts int

	for _, e := range log.serverEntries() {
		if e.Action == "denials:suppressed" {
			counts++
		}
	}

	if counts != 1 {
		t.Fatalf("entries with the count of the limiter = %d, want 1", counts)
	}
}

// serverEntries returns a copy of the entries.
func (a *testAudit) serverEntries() []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	return append([]audit.Entry(nil), a.entries...)
}
