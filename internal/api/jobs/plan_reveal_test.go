package jobs_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

const (
	revealURL  = "/api/dustpan/v1/namespaces/acme/jobs/" + testJob + "/plan/reveal"
	revealBody = `{"plan":"pln-1"}`
)

// revealHolds are the checks of a caller that can read the plain values.
func revealHolds() []string {
	return append(planHolds(), string(identity.ActionUnitReadSecrets)+" opentofu:acme/net")
}

// refusingAudit keeps no entry.
type refusingAudit struct{ audit.Store }

func (refusingAudit) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errStoreText
}

// revealRig is a handler with a stored plan and the entries that it writes.
type revealRig struct {
	*approveRig

	plans *fakePlans
}

func newRevealRig(t *testing.T, freshOn bool, configure func(*jobsapi.Config)) *revealRig {
	t.Helper()

	plans := plansOf(realPlan(t))
	policy := freshstep.PolicyFunc(func(context.Context) bool { return freshOn })

	r := proofRig(t, policy, identity.KindPerson, func(cfg *jobsapi.Config) {
		cfg.Jobs = newFakeJobs(runningJob(t, testJob))
		cfg.Artifacts = plans
		cfg.PlanReaders = []plansummary.PlanReader{tofuplan.SummaryReader{}}
		cfg.PlanRevealers = []plansummary.PlanRevealer{tofuplan.SummaryRevealer{}}
		cfg.Authorizer = newAuthorizer(revealHolds()...)

		if configure != nil {
			configure(cfg)
		}
	})

	return &revealRig{approveRig: r, plans: plans}
}

func reveal(t *testing.T, h http.Handler, body string, headers ...string) (*httptest.ResponseRecorder, planAnswer) {
	t.Helper()

	return revealPage(t, h, "", body, headers...)
}

// revealPage sends a reveal with a query.
func revealPage(
	t *testing.T, h http.Handler, query, body string, headers ...string,
) (*httptest.ResponseRecorder, planAnswer) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, revealURL+query, strings.NewReader(body))
	req.Header.Set("Authorization", "token "+testToken)

	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}

	return sendReveal(t, h, req)
}

func sendReveal(t *testing.T, h http.Handler, req *http.Request) (*httptest.ResponseRecorder, planAnswer) {
	t.Helper()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	var out planAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}

	return rec, out
}

func TestPlanRevealAnswersPlainValuesWithAnEntry(t *testing.T) {
	t.Parallel()

	r := newRevealRig(t, false, nil)

	rec, got := reveal(t, r.h, revealBody)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), planSecret) || !got.Revealed {
		t.Fatalf("reveal = %d %s, want the plain values", rec.Code, rec.Body.String())
	}

	if rec.Header().Get("Cache-Control") != "no-store" || got.PlanBinding.Plan != "pln-1" || got.Tool != "OpenTofu" {
		t.Errorf("header %v, binding %+v, tool %q", rec.Header(), got.PlanBinding, got.Tool)
	}

	checkRevealEntry(t, r.entries.entries)

	// The route of the masked summary stays masked for the same caller.
	masked, _ := getPlan(t, r.h, "")
	if masked.Code != http.StatusOK || strings.Contains(masked.Body.String(), planSecret) ||
		len(r.entries.entries) != 1 {
		t.Errorf("summary = %d, want the masked values and no entry", masked.Code)
	}
}

// checkRevealEntry checks that entries holds one entry, of the reveal of pln-1.
func checkRevealEntry(t *testing.T, entries []audit.Entry) {
	t.Helper()

	if len(entries) != 1 {
		t.Fatalf("wrote %d entries, want 1", len(entries))
	}

	e := entries[0]
	got := []string{
		string(e.Kind), string(e.Outcome), e.Version, e.ValuePath, e.Action, e.Object, e.Subject, e.Namespace.String(),
	}
	want := []string{
		string(audit.KindReveal), string(audit.OutcomeSuccess), "pln-1", "", string(identity.ActionUnitReadSecrets),
		"opentofu:acme/net", "ada", "acme",
	}

	if !slices.Equal(got, want) || !strings.Contains(e.Reason, testJob) {
		t.Errorf("entry = %+v, want the reveal of the plan pln-1", e)
	}

	if err := e.Validate(); err != nil {
		t.Errorf("the audit log refuses the entry: %v", err)
	}
}

func TestPlanRevealWritesAnEntryForEachPage(t *testing.T) {
	t.Parallel()

	r := newRevealRig(t, false, nil)

	_, first := revealPage(t, r.h, "?pageSize=2", revealBody)
	if len(first.Changes) != 2 || first.NextPageToken == "" {
		t.Fatalf("page = %+v, want 2 changes and a token", first)
	}

	rec, second := revealPage(t, r.h, "?pageSize=2&pageToken="+first.NextPageToken, revealBody)
	if rec.Code != http.StatusOK || len(second.Changes) == 0 || second.Changes[0] == first.Changes[0] {
		t.Errorf("second page = %d %+v", rec.Code, second.Changes)
	}

	if len(r.entries.entries) != 2 {
		t.Errorf("wrote %d entries, want 2", len(r.entries.entries))
	}
}

func TestPlanRevealAnswersNoValueWithoutTheEntry(t *testing.T) {
	t.Parallel()

	failures := 0
	r := newRevealRig(t, false, func(cfg *jobsapi.Config) {
		cfg.Audit = refusingAudit{Store: nil}
		cfg.OnAuditFailure = func() { failures++ }
	})

	rec, _ := reveal(t, r.h, revealBody)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), planSecret) ||
		strings.Contains(rec.Body.String(), "terraform_data") || failures != 1 {
		t.Errorf("reveal = %d %s with %d counted failures, want 500, no value and 1", rec.Code, rec.Body.String(),
			failures)
	}
}

func TestPlanRevealNeedsEachAction(t *testing.T) {
	t.Parallel()

	const forbidden = http.StatusForbidden

	for i, want := range []int{http.StatusNotFound, http.StatusNotFound, forbidden, forbidden} {
		r := newRevealRig(t, false, func(cfg *jobsapi.Config) {
			cfg.Authorizer = newAuthorizer(slices.Delete(revealHolds(), i, i+1)...)
		})

		missing, _, _ := strings.Cut(revealHolds()[i], " ")

		rec, _ := reveal(t, r.h, revealBody)
		if rec.Code != want || len(r.plans.opens) != 0 {
			t.Errorf("without %s = %d, opens %q; want %d and no read", missing, rec.Code, r.plans.opens, want)
		}

		if len(r.entries.entries) != 1 || r.entries.entries[0].Outcome != audit.OutcomeDenied ||
			r.entries.entries[0].Action != missing {
			t.Errorf("without %s wrote %+v, want one denial", missing, r.entries.entries)
		}
	}
}

func TestPlanRevealRefusesABadRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, body string
		status     int
		code       string
		headers    []string
	}{
		{"no body", "", http.StatusBadRequest, errcode.RequestBodyInvalid, nil},
		{"another field", `{"plan":"pln-1","reveal":true}`, http.StatusBadRequest, errcode.RequestBodyInvalid, nil},
		{
			"a large body", `{"plan":"` + strings.Repeat("a", 9<<10) + `"}`, http.StatusRequestEntityTooLarge,
			errcode.RequestBodyTooLarge, nil,
		},
		{"two plans", `{"plan":"pln-0","plan":"pln-1"}`, http.StatusBadRequest, errcode.RequestBodyInvalid, nil},
		{"null", `null`, http.StatusBadRequest, errcode.RequestBodyInvalid, nil},
		{"no plan", `{}`, http.StatusUnprocessableEntity, errcode.JobInvalid, nil},
		{"a size in the body", `{"plan":"pln-1","pageSize":2}`, http.StatusBadRequest, errcode.RequestBodyInvalid, nil},
		{"another plan", `{"plan":"pln-0"}`, http.StatusConflict, errcode.JobPlanChanged, nil},
		{"an idempotency key", revealBody, http.StatusBadRequest, "", []string{"Idempotency-Key", "k-1"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRevealRig(t, false, nil)

			rec, got := reveal(t, r.h, tc.body, tc.headers...)
			if rec.Code != tc.status || (tc.code != "" && got.ErrorCode != tc.code) {
				t.Errorf("answer = %d %s, want %d %s", rec.Code, rec.Body.String(), tc.status, tc.code)
			}

			if len(r.plans.opens) != 0 || len(r.entries.entries) != 0 {
				t.Errorf("opened %q and wrote %d entries, want none", r.plans.opens, len(r.entries.entries))
			}
		})
	}
}

func TestPlanRevealRefusesABadPage(t *testing.T) {
	t.Parallel()

	for query, code := range map[string]string{
		"?pageSize=0":           errcode.RequestInvalidQuery,
		"?pageSize=201":         errcode.RequestInvalidQuery,
		"?pageSize=1e2":         errcode.RequestInvalidQuery,
		"?pageSize=1;x":         errcode.RequestInvalidQuery,
		"?pageToken=not-a-page": errcode.RequestPageTokenInvalid,
	} {
		r := newRevealRig(t, false, nil)

		rec, got := revealPage(t, r.h, query, revealBody)
		if rec.Code != http.StatusBadRequest || got.ErrorCode != code || len(r.plans.opens) != 0 ||
			len(r.entries.entries) != 0 {
			t.Errorf("%s = %d %s, opens %q; want 400 %s and no read", query, rec.Code, rec.Body.String(),
				r.plans.opens, code)
		}
	}
}

// TestPlanRevealFreshStep sends a reveal with each kind of sign-in to an
// installation that asks for a fresh step.
func TestPlanRevealFreshStep(t *testing.T) {
	t.Parallel()

	const mfa = sessionauth.SignInPasswordMFA

	tests := []struct {
		proofCase

		allowed bool
	}{
		{proofCase{"MFA", mfa, time.Minute, ""}, true},
		{proofCase{"passkey", sessionauth.SignInPasskey, time.Minute, ""}, true},
		{proofCase{"SSO", sessionauth.SignInSSO, time.Minute, ""}, true},
		{proofCase{"password", sessionauth.SignInPassword, time.Minute, ""}, false},
		{proofCase{"token", mfa, time.Minute, ""}, false},
		{proofCase{"missing", mfa, time.Minute, ""}, false},
		{proofCase{"forged", mfa, time.Minute, ""}, false},
		{proofCase{"stale", mfa, time.Hour, ""}, false},
		{proofCase{"future", mfa, -time.Minute, ""}, false},
		{proofCase{"other owner", mfa, time.Minute, ""}, false},
		{proofCase{"zero window", mfa, 0, ""}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req, v, checker := signedVerdict(t, tc.proofCase, revealURL, revealBody)
			r := newRevealRig(t, true, func(cfg *jobsapi.Config) { cfg.Sessions, cfg.Now = checker, v.Now })

			rec, got := sendReveal(t, r.h, req)
			if tc.allowed {
				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), planSecret) {
					t.Errorf("reveal = %d %s, want the plain values", rec.Code, rec.Body.String())
				}

				return
			}

			if rec.Code != http.StatusForbidden || got.ErrorCode != errcode.MFAFreshStepRequired ||
				len(r.plans.opens) != 0 {
				t.Errorf("reveal = %d %s, opens %q; want 403 and no read", rec.Code, rec.Body.String(), r.plans.opens)
			}

			checkRevealDenial(t, r.entries.entries)
		})
	}
}

// TestPlanRevealWithNoPolicyAsksForAStep builds a handler with no policy.
func TestPlanRevealWithNoPolicyAsksForAStep(t *testing.T) {
	t.Parallel()

	r := newRevealRig(t, false, func(cfg *jobsapi.Config) { cfg.FreshPolicy = nil })

	rec, got := reveal(t, r.h, revealBody)
	if rec.Code != http.StatusForbidden || got.ErrorCode != errcode.MFAFreshStepRequired {
		t.Errorf("reveal = %d %s, want 403", rec.Code, rec.Body.String())
	}
}

func checkRevealDenial(t *testing.T, entries []audit.Entry) {
	t.Helper()

	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Kind != audit.KindReveal ||
		entries[0].Action != string(identity.ActionUnitReadSecrets) ||
		entries[0].Version != "pln-1" || !strings.Contains(entries[0].Reason, testJob) ||
		!strings.HasPrefix(entries[0].Reason, "the reveal of a plan needs a fresh authentication step") {
		t.Errorf("entries = %+v, want one denial of the reveal", entries)
	}
}

// TestPlanRevealIsNotServedWithoutARevealer checks that a server without a
// revealer has only the masked route.
func TestPlanRevealIsNotServedWithoutARevealer(t *testing.T) {
	t.Parallel()

	j := runningJob(t, testJob)

	for _, rt := range planHandler(t, planHolds(), &j, plansOf("")).Routes() {
		if strings.HasSuffix(rt.Path, "/plan/reveal") {
			t.Error("the handler serves a reveal that it cannot answer")
		}
	}
}

// TestPlanRevealUsesTheRevealerOfTheTool gives the handler a revealer of
// another tool.
func TestPlanRevealUsesTheRevealerOfTheTool(t *testing.T) {
	t.Parallel()

	r := newRevealRig(t, false, func(cfg *jobsapi.Config) {
		cfg.PlanRevealers = []plansummary.PlanRevealer{otherRevealer{SummaryRevealer: tofuplan.SummaryRevealer{}}}
	})

	rec, got := reveal(t, r.h, revealBody)
	if rec.Code != http.StatusUnprocessableEntity || got.ErrorCode != errcode.JobPlanUnreadable {
		t.Errorf("reveal = %d %s, want 422", rec.Code, rec.Body.String())
	}
}

type otherRevealer struct{ tofuplan.SummaryRevealer }

func (otherRevealer) Tool() string { return "pulumi" }

// TestPlanRevealLimitsTheWrites holds the answers of slow clients. Each one
// counts in the limit of the open requests until its write ends, and holds no
// read.
func TestPlanRevealLimitsTheWrites(t *testing.T) {
	t.Parallel()

	const limit = 4

	// The clock of the handler is years behind. The network does not use it, so a
	// limit from this clock would end each answer at once.
	now := time.Unix(1_000_000_000, 0)
	r := newRevealRig(t, false, func(cfg *jobsapi.Config) { cfg.Now = func() time.Time { return now } })
	entered, release, done := make(chan struct{}, limit), make(chan struct{}), make(chan struct{})
	writers := make([]*slowWriter, limit)

	for i := range writers {
		writers[i] = &slowWriter{deadlineWriter: newDeadlineWriter(false), entered: entered, release: release}

		go func() {
			req := httptest.NewRequestWithContext(
				t.Context(),
				http.MethodPost,
				revealURL,
				strings.NewReader(revealBody),
			)
			req.Header.Set("Authorization", "token "+testToken)
			r.h.ServeHTTP(writers[i], req)

			done <- struct{}{}
		}()

		<-entered
	}

	rec, got := reveal(t, r.h, revealBody)
	if rec.Code != http.StatusTooManyRequests || got.ErrorCode != errcode.JobLimit {
		t.Errorf("a reveal during %d slow writes = %d %s, want 429", limit, rec.Code, rec.Body.String())
	}

	close(release)

	for range writers {
		<-done
	}

	for i := range writers {
		if got := writers[i].deadlines; len(got) != 2 || !got[0].After(now.AddDate(1, 0, 0)) || !got[1].IsZero() {
			t.Errorf("write deadlines = %v, want one of the real time and then none", got)
		}
	}
}

// TestPlanRevealOfAPhaseThatFailed gives no value of a plan that can be
// incomplete.
func TestPlanRevealOfAPhaseThatFailed(t *testing.T) {
	t.Parallel()

	j := runningJob(t, testJob)
	j.Current, j.State = 0, job.StateFailed

	r := newRevealRig(t, false, func(cfg *jobsapi.Config) { cfg.Jobs = newFakeJobs(j) })

	rec, got := reveal(t, r.h, revealBody)
	if rec.Code != http.StatusNotFound || got.ErrorCode != errcode.JobPlanNotAvailable ||
		len(r.entries.entries) != 0 {
		t.Errorf("reveal = %d %s, want 404 and no entry", rec.Code, rec.Body.String())
	}
}

// onRead calls a function when the handler reads the body.
type onRead func()

func (f onRead) Write(p []byte) (int, error) {
	f()

	return len(p), nil
}

// lateBody returns the body of a reveal that calls f when the handler reads it.
func lateBody(f func()) io.ReadCloser {
	return io.NopCloser(io.TeeReader(strings.NewReader(revealBody), onRead(f)))
}

// TestPlanRevealChecksTheStepAfterTheBody sends a body during which the step of
// the session becomes too old.
func TestPlanRevealChecksTheStepAfterTheBody(t *testing.T) {
	t.Parallel()

	const took = 5 * time.Second

	for age, want := range map[time.Duration]int{
		session.DefaultFreshAuth - took - time.Second: http.StatusOK,
		session.DefaultFreshAuth - time.Second:        http.StatusForbidden,
	} {
		req, v, checker := signedVerdict(t,
			proofCase{"MFA", sessionauth.SignInPasswordMFA, age, ""}, revealURL, revealBody)

		var late atomic.Int64

		r := newRevealRig(t, true, func(cfg *jobsapi.Config) {
			cfg.Sessions = checker
			cfg.Now = func() time.Time { return v.Now().Add(time.Duration(late.Load())) }
		})

		req.Body = lateBody(func() { late.Store(int64(took)) })

		if rec, _ := sendReveal(t, r.h, req); rec.Code != want {
			t.Errorf("reveal with a step %v before the body = %d %s, want %d", age, rec.Code, rec.Body.String(), want)
		}
	}
}

// TestPlanRevealLimitsTheTimeOfTheBody sends bodies that take a time.
func TestPlanRevealLimitsTheTimeOfTheBody(t *testing.T) {
	t.Parallel()

	for took, want := range map[time.Duration]int{
		10 * time.Second: http.StatusOK,
		11 * time.Second: http.StatusBadRequest,
		-time.Second:     http.StatusBadRequest,
	} {
		var late atomic.Int64

		at := time.Unix(1_000_000_000, 0)
		r := newRevealRig(t, false, func(cfg *jobsapi.Config) {
			cfg.Now = func() time.Time { return at.Add(time.Duration(late.Load())) }
		})

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, revealURL, nil)
		req.Header.Set("Authorization", "token "+testToken)
		req.Body = lateBody(func() { late.Store(int64(took)) })

		rec, _ := sendReveal(t, r.h, req)
		if rec.Code != want || (want != http.StatusOK && len(r.plans.opens) != 0) {
			t.Errorf("a body of %v = %d %s, want %d", took, rec.Code, rec.Body.String(), want)
		}
	}
}

// TestPlanRevealChecksTheGrantsAfterTheBody removes each grant while the handler
// reads the body.
func TestPlanRevealChecksTheGrantsAfterTheBody(t *testing.T) {
	t.Parallel()

	for _, grant := range revealHolds() {
		authz := newAuthorizer(revealHolds()...)
		r := newRevealRig(t, false, func(cfg *jobsapi.Config) { cfg.Authorizer = authz })

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, revealURL, nil)
		req.Header.Set("Authorization", "token "+testToken)
		req.Body = lateBody(func() { authz.revoke(grant) })

		rec, _ := sendReveal(t, r.h, req)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound || len(r.plans.opens) != 0 {
			t.Errorf("reveal after the loss of %q = %d %s, want a refusal and no read", grant, rec.Code,
				rec.Body.String())
		}

		if len(r.entries.entries) != 1 || r.entries.entries[0].Outcome != audit.OutcomeDenied {
			t.Errorf("the loss of %q wrote %+v, want one denial", grant, r.entries.entries)
		}
	}
}
