package runnerapi_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/launcher/helper"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// gitRefusalEnd returns the call of the step end of the step init with the
// refused git requests of the launcher.
func gitRefusalEnd(l *launcher, refusals []protocol.GitRefusal) lcall {
	return gitRefusalEndOf(l, "init", refusals)
}

// gitRefusalEndOf is gitRefusalEnd for the step named step.
func gitRefusalEndOf(l *launcher, step string, refusals []protocol.GitRefusal) lcall {
	return l.post(stepPath(protocol.PathSessionStepEnd, step), protocol.StepEnd{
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
		text := fmt.Sprint(err)

		if !errors.Is(err, runner.ErrInvalid) || !strings.Contains(text, tc.want) {
			t.Errorf("%s: check = %v, want ErrInvalid with %q", name, err, tc.want)

			continue
		}

		if strings.Contains(text, "canary") {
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

// failingGitRefusalAudit fails two appends while fail is set: the entry of a
// refused git request with the reason git-no-path, and each entry in the
// installation scope. Every other entry goes to the test audit.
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

func (a *failingGitRefusalAudit) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if a.fail.Load() {
		return audit.Entry{}, context.DeadlineExceeded
	}

	return a.testAudit.AppendServer(ctx, e)
}

// newFailingGitRefusalEnv returns an environment whose audit store fails as
// failingGitRefusalAudit says. A nil limiter means the limiter of the handler.
func newFailingGitRefusalEnv(
	t *testing.T, limiter *denylimit.Limiter,
) (*sessionEnv, *testAudit, *failingGitRefusalAudit) {
	t.Helper()

	failing := &failingGitRefusalAudit{testAudit: nil, fail: atomic.Bool{}}
	failing.fail.Store(true)

	s, log := newAuditedSessionEnvWith(t, wiringBackends()[0], func(cfg *runnerapi.Config) {
		base, ok := cfg.Audit.(*testAudit)
		if !ok {
			t.Error("the handler has no test audit log")
		}

		failing.testAudit = base
		cfg.Audit = failing

		if limiter != nil {
			cfg.DenialLimiter = limiter
		}
	})

	return s, log, failing
}

// TestStepEndGitRefusalAuditFails proves that no refusal is lost when the audit
// store fails: the step end answers 503, and the retry writes each entry. In the
// second row the store takes the first entry and fails the second one. The
// retry then writes the first entry again, and no refusal has no entry.
//
// Removal test: ignore the error of the append, or keep the write of the
// limiter, and the entry is missing after the retry.
func TestStepEndGitRefusalAuditFails(t *testing.T) {
	t.Parallel()

	noPath := protocol.GitRefusal{Reason: protocol.GitRefusedNoPath, Repository: "", Count: 1}

	for name, tc := range map[string]struct {
		refusals      []protocol.GitRefusal
		before, after []protocol.GitRefusedReason
	}{
		"the only entry": {
			[]protocol.GitRefusal{noPath}, nil, []protocol.GitRefusedReason{protocol.GitRefusedNoPath},
		},
		"the second entry": {
			[]protocol.GitRefusal{otherRepository("acme/other"), noPath},
			[]protocol.GitRefusedReason{protocol.GitRefusedRepository},
			[]protocol.GitRefusedReason{
				protocol.GitRefusedRepository, protocol.GitRefusedRepository, protocol.GitRefusedNoPath,
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s, log, failing := newFailingGitRefusalEnv(t, nil)
			l := s.launch()

			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
			l.expect(t, "end with the audit down", gitRefusalEnd(l, tc.refusals),
				http.StatusServiceUnavailable, protocol.ErrorUnavailable)

			if got := reasonsOf(log.gitRefusalEntries()); !slices.Equal(got, tc.before) {
				t.Fatalf("entries while the store fails = %v, want %v", got, tc.before)
			}

			failing.fail.Store(false)

			l.expect(t, "retry", gitRefusalEnd(l, tc.refusals), http.StatusNoContent, "")

			got := log.gitRefusalEntries()
			if !slices.Equal(reasonsOf(got), tc.after) {
				t.Fatalf("entries after the retry = %v, want %v", reasonsOf(got), tc.after)
			}

			if !holdsChange(got[len(got)-1], "suppressed", "1") {
				t.Fatalf("last entry = %+v, want the count of the failed report", got[len(got)-1])
			}
		})
	}
}

// reasonsOf returns the reasons of entries, in order.
func reasonsOf(entries []audit.Entry) []protocol.GitRefusedReason {
	out := make([]protocol.GitRefusedReason, 0, len(entries))

	for i := range entries {
		out = append(out, protocol.GitRefusedReason(entries[i].Reason))
	}

	return out
}

// TestStepEndGitRefusalOverflowFails proves that the count of a full limiter is
// not lost when its entry fails: the refusals have their entry already, so the
// end answers 204, and the limiter keeps the count.
//
// Removal test: remove the Hold after a failed entry, and the limiter has no
// count.
func TestStepEndGitRefusalOverflowFails(t *testing.T) {
	t.Parallel()

	limiter := fullLimiter()
	s, log, _ := newFailingGitRefusalEnv(t, limiter)
	l := s.launch()

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")

	noPath := protocol.GitRefusal{Reason: protocol.GitRefusedNoPath, Repository: "", Count: 1}
	l.expect(t, "end whose entry fails", gitRefusalEnd(l, []protocol.GitRefusal{noPath}),
		http.StatusServiceUnavailable, protocol.ErrorUnavailable)
	l.expect(t, "end whose count fails", gitRefusalEnd(l, []protocol.GitRefusal{otherRepository("acme/other")}),
		http.StatusNoContent, "")

	if got := log.gitRefusalEntries(); len(got) != 1 {
		t.Fatalf("entries = %+v, want one", got)
	}

	if got := limiter.Drain(); len(got) != 1 || !got[0].Overflow || got[0].Suppressed != 1 {
		t.Fatalf("counts in the limiter = %+v, want the one of the failed report", got)
	}
}

// TestFailedFlushKeepsTheCounts proves that the counts of other keys stay in the
// limiter when the audit store does not take their entries.
//
// Removal test: remove the Hold after a failed entry, and the limiter has no
// count.
func TestFailedFlushKeepsTheCounts(t *testing.T) {
	t.Parallel()

	clock := newFakeClock()
	limiter := denylimit.New(limiterConfig(0, clock.Now))

	for _, principal := range []string{"one", "two"} {
		for range 3 {
			limiter.Allow(denylimit.Key{Principal: principal, Action: "other:action", Kind: "k", Scope: "s"})
		}
	}

	s, _, _ := newFailingGitRefusalEnv(t, limiter)
	l := s.launch()

	clock.Advance(2 * denylimit.DefaultWindow)

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	l.expect(t, "end", gitRefusalEnd(l, []protocol.GitRefusal{otherRepository("acme/other")}),
		http.StatusNoContent, "")

	kept := map[string]int{}

	for _, p := range limiter.Drain() {
		kept[p.Key.Principal] += p.Suppressed
	}

	if kept["one"] != 2 || kept["two"] != 2 {
		t.Fatalf("kept counts = %v, want 2 for one and 2 for two", kept)
	}
}

// TestStepEndGitRefusalKeys proves the key of the limiter: two steps of one
// session, and the same step of two sessions, each get their entry in the same
// minute.
//
// Removal test: replace the step or the session of the key with a constant, and
// the second entry is missing.
func TestStepEndGitRefusalKeys(t *testing.T) {
	t.Parallel()

	refusals := []protocol.GitRefusal{otherRepository("acme/other")}

	t.Run("two steps", func(t *testing.T) {
		t.Parallel()

		s, log := newAuditedSessionEnv(t, wiringBackends()[0], nil)
		l := s.launch()

		for _, step := range []string{"init", "plan"} {
			l.expect(t, "begin "+step, l.post(stepPath(protocol.PathSessionStepBegin, step), nil), 204, "")
			l.expect(t, "end "+step, gitRefusalEndOf(l, step, refusals), http.StatusNoContent, "")
		}

		got := log.gitRefusalEntries()
		if len(got) != 2 || !holdsChange(got[0], "step", "init") || !holdsChange(got[1], "step", "plan") {
			t.Fatalf("entries = %+v, want one for each step", got)
		}
	})

	t.Run("two sessions", func(t *testing.T) {
		t.Parallel()

		// Two environments share the limiter, as the sessions of one server do.
		limiter := denylimit.New(limiterConfig(0, nil))

		for _, name := range []string{"first", "second"} {
			s, log := newAuditedSessionEnv(t, wiringBackends()[0], limiter)
			l := s.launch()

			l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
			l.expect(t, "end", gitRefusalEnd(l, refusals), http.StatusNoContent, "")

			if got := log.gitRefusalEntries(); len(got) != 1 || got[0].Subject != l.id {
				t.Fatalf("entries of the %s session = %+v, want one of its own", name, got)
			}
		}
	})
}

// stepNamespace has one namespace, with the name of a step.
type stepNamespace struct{}

func (stepNamespace) Get(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	var none namespace.Namespace

	if name != "init" {
		return none, namespace.ErrNotFound
	}

	none.Name = name

	return none, nil
}

// TestStepEndGitRefusalCountStaysOutOfOtherNamespaces proves that the recorder
// of another API, which shares the limiter, writes the held count of a step in
// the installation log, also when a namespace has the name of the step.
//
// Removal test: put the step in the Scope of the key, and the count lands in
// the log of the namespace init.
func TestStepEndGitRefusalCountStaysOutOfOtherNamespaces(t *testing.T) {
	t.Parallel()

	limiter := denylimit.New(limiterConfig(0, nil))
	s, log := newAuditedSessionEnv(t, wiringBackends()[0], limiter)
	l := s.launch()

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")

	for range 3 {
		l.expect(t, "end", gitRefusalEnd(l, manyGitRefusals(1)), http.StatusNoContent, "")
	}

	recorder, err := refusal.New(nil, log, stepNamespace{}, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}

	recorder.WithLimiter(limiter).Flush(t.Context())

	var counts []audit.Entry

	for _, e := range log.serverEntries() {
		if strings.HasPrefix(e.Reason, "2 further refusals") {
			counts = append(counts, e)
		}
	}

	if len(counts) != 1 || counts[0].Namespace != audit.ServerScope || counts[0].Subject != l.id ||
		!strings.HasSuffix(counts[0].Object, ":init") {
		t.Fatalf("counts = %+v, want one in the installation log that names the session and the step", counts)
	}
}

// TestStepEndGitRefusalFlushesTheLimiter proves that a step end with refusals
// writes the counts that the limiter holds for other keys whose window ended.
//
// The entry names the job of the other key, with no hidden character.
//
// Removal tests: remove the flush, and the count of the other key has no entry.
// Copy the job with no change, and the entry has a line break.
func TestStepEndGitRefusalFlushesTheLimiter(t *testing.T) {
	t.Parallel()

	clock := newFakeClock()
	limiter := denylimit.New(limiterConfig(0, clock.Now))
	other := denylimit.Key{Principal: "other", Action: "other:action", Kind: "k", Scope: "s"}.
		ForJob("job\n77")

	for range 3 {
		limiter.Allow(other)
	}

	s, log := newAuditedSessionEnv(t, wiringBackends()[0], limiter)
	l := s.launch()

	clock.Advance(2 * denylimit.DefaultWindow)

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	l.expect(t, "end", gitRefusalEnd(l, manyGitRefusals(1)), http.StatusNoContent, "")

	for _, e := range log.serverEntries() {
		if e.Action == "other:action" && e.Subject == "other" && strings.HasPrefix(e.Reason, "2 further refusals") {
			if want := `job\u000a77`; e.JobID != want {
				t.Errorf("job of the entry = %q, want %q", e.JobID, want)
			}

			return
		}
	}

	t.Fatalf("entries = %+v, want the count 2 of the other key", log.serverEntries())
}

// abortingAudit ends the request after each append of a refused git request, and
// fails an append whose context is done, as a store does.
type abortingAudit struct {
	*testAudit

	t *testing.T
}

func (a abortingAudit) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, fmt.Errorf("append of the test: %w", err)
	}

	if e.Action == "source:fetch" {
		defer endRequest(ctx, a.t)
	}

	return a.testAudit.Append(ctx, fence, e)
}

func (a abortingAudit) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, fmt.Errorf("append of the test: %w", err)
	}

	return a.testAudit.AppendServer(ctx, e)
}

// TestStepEndGitRefusalAbortedRequest proves that a launcher cannot get around
// the limiter with requests that it aborts. The request ends after the first
// append. Each entry of the end is still written, one time, and the counts that
// the limiter holds for other keys are written too. More aborted ends in the
// same minute write nothing, and the next window reports their number.
//
// Removal test: append with the context of the request, and the end answers 503
// with a part of its entries.
func TestStepEndGitRefusalAbortedRequest(t *testing.T) {
	t.Parallel()

	const repeats = 4

	clock := newFakeClock()
	limiter := denylimit.New(limiterConfig(0, clock.Now))

	for range 3 {
		limiter.Allow(denylimit.Key{Principal: "other", Action: "other:action", Kind: "k", Scope: "s"})
	}

	s, log := newAuditedSessionEnvWith(t, wiringBackends()[0], func(cfg *runnerapi.Config) {
		base, ok := cfg.Audit.(*testAudit)
		if !ok {
			t.Error("the handler has no test audit log")
		}

		cfg.Audit = abortingAudit{testAudit: base, t: t}
		cfg.DenialLimiter = limiter
	})
	l := s.launch()
	refusals := manyGitRefusals(3)

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")

	clock.Advance(2 * denylimit.DefaultWindow)

	for range 1 + repeats {
		l.expect(t, "aborted end", gitRefusalEnd(l, refusals), http.StatusNoContent, "")
	}

	got := log.gitRefusalEntries()
	if len(got) != len(refusals) {
		t.Fatalf("aborted ends wrote %d entries, want %d", len(got), len(refusals))
	}

	for i, g := range refusals {
		checkGitRefusalEntry(t, s, l, &got[i], g)
	}

	flushed := slices.ContainsFunc(log.serverEntries(), func(e audit.Entry) bool { return e.Action == "other:action" })
	if !flushed {
		t.Fatal("the count of the other key has no entry")
	}

	clock.Advance(2 * denylimit.DefaultWindow)
	l.expect(t, "end in the next window", gitRefusalEnd(l, refusals), http.StatusNoContent, "")

	got = log.gitRefusalEntries()
	if len(got) != 2*len(refusals) || !holdsChange(got[len(got)-1], "suppressed", strconv.Itoa(repeats)) {
		t.Fatalf("entries after the next window = %+v, want the count %d of the held ends", got, repeats)
	}
}

// TestGitRefusalChangesHostileText sends hostile text straight to the step that
// writes the repository and the connection in an entry, as if each check before
// it failed. The entry holds no hidden character and at most the limit of a
// repository.
//
// Removal test: remove the cleaning of the repository or of the connection, and
// the rows of that field fail.
func TestGitRefusalChangesHostileText(t *testing.T) {
	t.Parallel()

	for name, text := range map[string]string{
		"CR": "acme/a\rb", "LF": "acme/a\nb", "NUL": "acme/a\x00b", "ESC": "acme/a\x1b[2Jb", "DEL": "acme/a\x7fb",
		"C1": "acme/a\u0085b", "bidi override": "acme/a\u202eb", "bidi isolate": "acme/a\u2066b",
		"line separator": "acme/a\u2028b", "too long": "acme/" + strings.Repeat("a", protocol.MaxGitRepository),
	} {
		for field, changes := range map[string][]audit.Change{
			"repository": runnerapi.GitRefusalChangesOf(text, "github"),
			"connection": runnerapi.GitRefusalChangesOf("acme/other", text),
		} {
			i := slices.IndexFunc(changes, func(c audit.Change) bool { return c.Key == field })
			if i < 0 {
				t.Fatalf("%s: the entry has no %s", name, field)
			}

			got := changes[i].New
			if strings.ContainsFunc(got, ident.IsHiddenRune) || len(got) > protocol.MaxGitRepository ||
				!strings.HasPrefix(got, "acme/a") {
				t.Errorf("%s: the %s of the entry = %.60q with %d bytes, want clean text", name, field, got, len(got))
			}
		}
	}
}

// TestStepEndLongestGitRepositories proves that the server and the launcher have
// one limit, and that the entry holds a value of that length: two repositories
// that differ in the last byte only give two different entries.
//
// Removal test: use a lower limit in the entry or in the check, and the entries
// are equal or the end is refused.
func TestStepEndLongestGitRepositories(t *testing.T) {
	t.Parallel()

	long := "acme/" + strings.Repeat("a", helper.MaxRepository-len("acme/x"))
	refusals := []protocol.GitRefusal{otherRepository(long + "x"), otherRepository(long + "y")}

	for _, g := range refusals {
		if repo, ok := helper.RepositoryOf(g.Repository); !ok || repo != g.Repository {
			t.Fatalf("the launcher refuses a repository of %d bytes", len(g.Repository))
		}
	}

	s, log := newAuditedSessionEnv(t, wiringBackends()[0], nil)
	l := s.launch()

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	l.expect(t, "end", gitRefusalEnd(l, refusals), http.StatusNoContent, "")

	got := log.gitRefusalEntries()
	if len(got) != 2 || !holdsChange(got[0], "repository", long+"x") || !holdsChange(got[1], "repository", long+"y") {
		t.Fatalf("the server wrote %d entries, want one with the full text of each repository", len(got))
	}
}

// TestStepEndGitRefusalAfterModeChange proves that the server keeps the report
// of a step whose pool left the mode forge while the step ran, and that the
// entry names the connection of the job.
//
// Removal test: refuse a report for a pool in another mode, and the end fails.
// Leave the connection out of the entry, and the check of the entry fails.
func TestStepEndGitRefusalAfterModeChange(t *testing.T) {
	t.Parallel()

	var tc gitCase

	tc.mode, tc.setMode = runner.GitCredentialsNone, true

	s := newGitEnv(t, &tc, func(cfg *runnerapi.Config) { cfg.Recorder = newSessionJobs() })

	s.l.expect(t, "begin", s.l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	s.l.expect(t, "end", gitRefusalEnd(s.l, manyGitRefusals(1)), http.StatusNoContent, "")

	got := s.audit.gitRefusalEntries()
	if len(got) != 1 || !holdsChange(got[0], "connection", "github") {
		t.Fatalf("entries = %+v, want one that names the connection github", got)
	}
}

// limiterConfig returns the default bounds of a limiter with at most maxKeys
// keys and the clock now. Zero and nil mean the defaults.
func limiterConfig(maxKeys int, now func() time.Time) denylimit.Config {
	return denylimit.Config{Window: 0, MaxKeys: maxKeys, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: now}
}

// fullLimiter returns a limiter whose table has no room for another key.
func fullLimiter() *denylimit.Limiter {
	limiter := denylimit.New(limiterConfig(1, nil))
	limiter.Allow(denylimit.Key{Principal: "other", Action: "a", Kind: "k", Scope: "s"})

	return limiter
}

// TestStepEndGitRefusalsFullLimiter proves that a full table of the limiter
// does not remove the entries: the first end writes its entries. The limiter
// held nothing back, so there is no entry with a count.
func TestStepEndGitRefusalsFullLimiter(t *testing.T) {
	t.Parallel()

	s, log := newAuditedSessionEnv(t, wiringBackends()[0], fullLimiter())
	l := s.launch()

	l.expect(t, "begin", l.post(stepPath(protocol.PathSessionStepBegin, "init"), nil), 204, "")
	l.expect(t, "end", gitRefusalEnd(l, manyGitRefusals(2)), http.StatusNoContent, "")

	if got := log.gitRefusalEntries(); len(got) != 2 {
		t.Fatalf("entries = %+v, want 2", got)
	}

	if got := log.suppressedEntries(); len(got) != 0 {
		t.Fatalf("entries with the count of the limiter = %+v, want none", got)
	}
}

// suppressedEntries returns the entries with the count of a full limiter.
func (a *testAudit) suppressedEntries() []audit.Entry {
	return slices.DeleteFunc(a.serverEntries(), func(e audit.Entry) bool { return e.Action != "denials:suppressed" })
}

// serverEntries returns a copy of the entries.
func (a *testAudit) serverEntries() []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	return append([]audit.Entry(nil), a.entries...)
}
