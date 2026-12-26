package tfe_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/jobclaim"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type claimStore struct {
	jobtoken.Store

	match  jobtoken.Match
	reads  int
	from   int
	change func(*jobtoken.Match) error
}

func (s *claimStore) GetByDigest(_ context.Context, d jobtoken.Digest) (jobtoken.Match, error) {
	s.reads++
	m := s.match
	m.Token.Digest = d
	if s.reads >= s.from && s.change != nil {
		err := s.change(&m)
		return m, err
	}
	return m, nil
}

type claimJobs struct {
	job.Store

	consumer job.Job
}

func (s *claimJobs) Get(context.Context, job.ID) (job.Job, error) {
	return s.consumer, nil
}

type claimLookups struct {
	olderStateWorkspaces
	selectiveAuthorizer

	grants, current, rules int
}

func (s *claimLookups) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	s.grants++
	return nil
}

func (s *claimLookups) Current(ctx context.Context, id workspace.ID) (workspace.StateVersion, error) {
	s.current++
	return s.olderStateWorkspaces.Current(ctx, id)
}

type claimRules struct {
	outputRules

	lookups *claimLookups
}

func (s claimRules) Find(ctx context.Context, p, c outputshare.Placement) ([]outputshare.Rule, error) {
	s.lookups.rules++
	return s.outputRules.Find(ctx, p, c)
}

func claimConsumer(t *testing.T, now time.Time) (*claimJobs, *claimStore) {
	t.Helper()
	unit, err := identity.UnitObject("pulumi", "acme", "project/dev")
	if err != nil {
		t.Fatal(err)
	}
	jobs := new(claimJobs)
	j := &jobs.consumer
	j.ID, j.StartedBy, j.StartedByID = "job-1", "tester", "prn-tester"
	j.State, j.Source = job.StateRunning, job.SourceTrigger
	j.Trigger = &job.TriggerRef{ID: "trg-1", Saver: "old-saver"}
	j.Spec.Unit, j.Spec.Operation = unit.WithUnitID("stk-1"), job.OperationPlan
	j.Phases = make([]job.Phase, 1)
	j.Phases[0].Kind, j.Phases[0].Operation = job.PhasePlan, "op-1"
	store := new(claimStore)
	token, claim := &store.match.Token, &store.match.Claim
	token.JobID, token.StarterID, token.Namespace, token.Unit = j.ID, j.StartedByID, "acme", j.Spec.Unit
	token.ClaimOperation, token.ClaimToken = "op-1", 1
	token.CreatedAt, token.ExpiresAt = now.Add(-time.Minute), now.Add(time.Hour)
	claim.OperationState, claim.OperationClaimToken, claim.LeaseEndsAt = durable.StateRunning, 1, now.Add(time.Minute)
	claim.JobID, claim.JobState, claim.JobOperation = j.ID, j.State, token.ClaimOperation
	claim.JobUnitID, claim.JobStarterID = j.Spec.Unit.UnitID(), j.StartedByID
	claim.StarterRecordID, claim.StarterEnabled = j.StartedByID, true
	claim.Starter.Subject, claim.Starter.Kind = j.StartedBy, identity.KindPerson
	return jobs, store
}

func claimChecker(
	t *testing.T, jobs *claimJobs, lookups *claimLookups,
	entries *testAudit, now func() time.Time,
) (*outputsharesvc.Checker, *bytes.Buffer) {
	t.Helper()
	logs := new(bytes.Buffer)
	base := outputRules{Store: nil, shares: nil, missing: false}
	rules := claimRules{outputRules: base, lookups: lookups}
	reads, err := outputsharesvc.NewJobReads(jobs, outputUnits{Reader: nil}, new(collection.Service), rules, nil)
	if err != nil {
		t.Fatal(err)
	}
	checker, err := outputsharesvc.NewChecker(outputsharesvc.CheckerConfig{
		JobReads: reads, Authorizer: lookups, Namespaces: newTestNamespaces(t), Audit: entries, Now: now,
		Logger: slog.New(slog.NewTextHandler(logs, nil)),
		States: stubStates{workspaces: lookups, encrypted: ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	return checker, logs
}

const (
	callerRefusal = "read of outputs denied by the check caller for job job-1 on unit (invalid) of namespace acme"
	outageRefusal = callerRefusal + ": the trigger check could not complete"
	lateRefusal   = "read of outputs denied by the check caller for job job-1 on unit ws-test123 of namespace acme"
	startRefusal  = "read of outputs denied by the check grant for stk-1: the job has no valid trigger start"
)

var errClaimDriver = errors.New("driver-canary")

type claimCase struct {
	name   string
	edit   func(*job.Job)
	change func(*jobtoken.Match) error
	reads  int
	reason string
}

func loseClaim(m *jobtoken.Match) error { m.Claim.OperationClaimToken++; return nil }

func TestTriggerClaimAtOutputScope(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return time.UnixMilli(1_790_000_000_000) }
	for _, tc := range []claimCase{
		{"bound", nil, nil, 3, startRefusal},
		{"unbound", nil, nil, 0, callerRefusal},
		{"operation", func(j *job.Job) { j.Phases[0].Operation = "op-2" }, nil, 1, callerRefusal},
		{"invalid phase", func(j *job.Job) { j.Current = -1 }, nil, 1, callerRefusal},
		{"owner", func(j *job.Job) { j.StartedByID = "prn-other" }, nil, 1, callerRefusal},
		{"expired", nil, func(m *jobtoken.Match) error { m.Claim.LeaseEndsAt = now(); return nil }, 2, callerRefusal},
		{"unavailable", nil, func(*jobtoken.Match) error { return errClaimDriver }, 2, outageRefusal},
		{"manual", func(j *job.Job) { j.Source = job.SourceAPI }, nil, 0, startRefusal},
		{"API", func(j *job.Job) { j.Source = job.SourceAPI; j.Trigger = nil }, nil, 0, ""},
	} {
		for _, target := range []string{outputsList, outputsCurrent + "greeting", outputsCurrent + "missing"} {
			if tc.reason == "" && target == outputsCurrent+"missing" {
				continue
			}
			t.Run(tc.name+target, func(t *testing.T) {
				t.Parallel()
				tc.check(t, now, target)
			})
		}
	}
}

func (tc claimCase) check(t *testing.T, now func() time.Time, target string) {
	t.Helper()
	jobs, store := claimConsumer(t, now())
	if tc.edit != nil {
		tc.edit(&jobs.consumer)
	}
	store.change, store.from = tc.change, 2
	req := stateRequest(t, target)
	var auth identity.Authenticator = jobTokenAuthenticator{}
	if tc.reads > 0 {
		secret, err := jobtoken.NewSecret()
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+secret.Reveal())
		auth = jobtoken.NewService(store, now)
	}
	entries, lookups := newTestAudit(), new(claimLookups)
	rec := httptest.NewRecorder()
	checker, logs := claimChecker(t, jobs, lookups, entries, now)
	ports := outputPorts{authz: lookups, checker: checker, auth: auth, ws: lookups, entries: entries}
	outputHandlerOver(t, ports).ServeHTTP(rec, req)
	tc.checkLookups(t, target, store, lookups)
	if got := strings.Contains(logs.String(), "could not complete"); got != (tc.reason == outageRefusal) ||
		strings.Contains(logs.String(), errClaimDriver.Error()) {
		t.Errorf("the log must name an outage only, without driver text: %q", logs.String())
	}
	if tc.reason == "" {
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "greeting") {
			t.Errorf("API output status = %d", rec.Code)
		}
		return
	}
	checkClaimRefusal(t, rec, entries, tc.reason)
}

func (tc claimCase) checkLookups(t *testing.T, target string, store *claimStore, lookups *claimLookups) {
	t.Helper()
	// A single output also passes the scope check of the state version.
	want := tc.reads
	if tc.name == "bound" && target != outputsList {
		want++
	}
	if store.reads != want {
		t.Errorf("claim reads = %d, want %d", store.reads, want)
	}
	early := strings.HasPrefix(tc.reason, callerRefusal)
	if early && (lookups.grants != 0 || lookups.current != 0 || lookups.rules != 0) {
		t.Errorf("grants/current/rules = %d/%d/%d", lookups.grants, lookups.current, lookups.rules)
	}
}

func checkClaimRefusal(t *testing.T, rec *httptest.ResponseRecorder, entries *testAudit, reason string) {
	t.Helper()
	const hidden = `{"errors":[{"status":"404","code":"workspace.not-found","title":"not found","detail":"not found"}]}`
	if rec.Code != http.StatusNotFound || rec.Body.String() != hidden+"\n" {
		t.Errorf("want the hidden 404, got status %d and %d bytes", rec.Code, rec.Body.Len())
	}
	checkClaimAudit(t, entries, reason)
}

func checkClaimAudit(t *testing.T, entries *testAudit, reason string) {
	t.Helper()
	objects := map[string]string{
		callerRefusal: "unit:acme/(invalid)",
		outageRefusal: "unit:acme/(invalid)",
		lateRefusal:   "unit:acme/ws-test123",
		startRefusal:  "opentofu:acme/web",
	}
	if len(entries.entries) != 1 {
		t.Fatalf("entries = %d, want one", len(entries.entries))
	}
	e := entries.entries[0]
	if e.Namespace != "acme" || e.JobID != "job-1" || e.Subject != "tester" ||
		e.Action != string(identity.ActionUnitReadOutputs) || e.Outcome != audit.OutcomeDenied ||
		e.Reason != reason || e.Object != objects[reason] {
		t.Errorf("wrong refusal scope, caller, action, outcome or reason: %q on %q", e.Reason, e.Object)
	}
	checkClaimMetadata(t, &e)
}

func checkClaimMetadata(t *testing.T, e *audit.Entry) {
	t.Helper()
	if e.Version != "" || e.ValuePath != "" || e.ValueCount != nil || len(e.Changes) != 0 ||
		strings.Contains(fmt.Sprint(e), "driver-canary") {
		t.Error("refusal contains success data or driver text")
	}
}

// TestTriggerClaimLostLater loses the claim after the first scope check passed.
// Each later scope check must refuse alone, before it reads a sharing rule.
func TestTriggerClaimLostLater(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return time.UnixMilli(1_790_000_000_000) }
	for _, tc := range []struct {
		name, target string
		from         int
	}{
		{"list", outputsList, 3},
		{"version", outputsCurrent + "greeting", 3},
		{"output", outputsCurrent + "greeting", 4},
		{"absent output", outputsCurrent + "missing", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			jobs, store := claimConsumer(t, now())
			store.change, store.from = loseClaim, tc.from
			secret, err := jobtoken.NewSecret()
			if err != nil {
				t.Fatal(err)
			}
			req := stateRequest(t, tc.target)
			req.Header.Set("Authorization", "Bearer "+secret.Reveal())
			entries, lookups := newTestAudit(), new(claimLookups)
			checker, _ := claimChecker(t, jobs, lookups, entries, now)
			auth := jobtoken.NewService(store, now)
			ports := outputPorts{authz: lookups, checker: checker, auth: auth, ws: lookups, entries: entries}
			rec := httptest.NewRecorder()
			outputHandlerOver(t, ports).ServeHTTP(rec, req)
			if store.reads != tc.from || lookups.rules != 0 {
				t.Errorf("claim reads = %d and rule reads = %d, want %d and 0", store.reads, lookups.rules, tc.from)
			}
			checkClaimRefusal(t, rec, entries, lateRefusal)
		})
	}
}

// TestTriggerClaimCanceled ends the request during the second claim read. A job
// can cancel its own requests, so the refusal is in the audit log and gives no
// warning.
func TestTriggerClaimCanceled(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return time.UnixMilli(1_790_000_000_000) }
	jobs, store := claimConsumer(t, now())
	secret, err := jobtoken.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store.from = 2
	store.change = func(*jobtoken.Match) error {
		cancel()
		return context.Canceled
	}
	req := stateRequest(t, outputsList).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+secret.Reveal())
	entries, lookups := newTestAudit(), new(claimLookups)
	checker, logs := claimChecker(t, jobs, lookups, entries, now)
	auth := jobtoken.NewService(store, now)
	ports := outputPorts{authz: lookups, checker: checker, auth: auth, ws: lookups, entries: entries}
	rec := httptest.NewRecorder()
	outputHandlerOver(t, ports).ServeHTTP(rec, req)
	checkClaimRefusal(t, rec, entries, outageRefusal)
	if store.reads != 2 || logs.Len() != 0 {
		t.Errorf("claim reads = %d, log = %q, want 2 reads and no log", store.reads, logs.String())
	}
}

// A restored job must pass the live job and namespace checks before the
// checker uses the claim, even when the verifier would accept that job.
func TestTriggerClaimAfterLiveScope(t *testing.T) {
	t.Parallel()
	other, err := identity.UnitObject("pulumi", "other", "project/dev")
	if err != nil {
		t.Fatal(err)
	}
	producer, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func(*job.Job)
	}{
		{"namespace", func(j *job.Job) { j.Spec.Unit = other.WithUnitID("stk-1") }},
		{"starter", func(j *job.Job) { j.StartedBy = "other" }},
		{"job", func(j *job.Job) { j.ID = "job-2" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := func() time.Time { return time.UnixMilli(1_790_000_000_000) }
			jobs, _ := claimConsumer(t, now())
			tc.edit(&jobs.consumer)
			entries := newTestAudit()
			checker, _ := claimChecker(t, jobs, new(claimLookups), entries, now)
			ctx, release := jobclaim.Capture(t.Context(), []identity.Action{identity.ActionUnitReadOutputs})
			defer release()
			jobclaim.Bind(ctx, func(context.Context, identity.Principal, *job.Job) error {
				t.Error("claim checked before live scope")
				return nil
			})
			p, authErr := jobTokenAuthenticator{}.AuthenticateToken(ctx, "test-token")
			if authErr != nil {
				t.Fatal(authErr)
			}
			shared, scopeErr := checker.SharedJobRead(ctx, p, producer)
			if shared || !errors.Is(scopeErr, outputshare.ErrUnknownProducer) {
				t.Error("expected a hidden producer")
			}
			checkClaimAudit(t, entries, callerRefusal)
		})
	}
}
