package jobs_test

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/admit"
	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/apidesc/apidesctest"
	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// packageSources holds every Go file in this package, so TestNoMuxBypass can
// prove that no production file reaches the mux without recording.
//
//go:embed *.go
var packageSources embed.FS

const (
	testToken = "jobs-test-token"
	testJob   = "job-abcdefghijklmnopqrst"
	otherJob  = "job-uvwxyzabcdefghijklmn"
	testUnit  = "unt-abcdefghijklmnopqrst"
)

// errStore is the failure of a store that cannot read. Its text must not
// reach a caller.
var errStore = errors.New("driver: database is locked at /var/lib/secret/path")

// fakeNamespaces answers every namespace except "absent", whose primary installation is the test
// installation.
type fakeNamespaces struct{}

func (fakeNamespaces) CreateNamespace(context.Context, namespace.Namespace) error { return nil }

func (fakeNamespaces) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	if name == "absent" {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.Unix(0, 0),
		Name:                name,
		PrimaryInstallation: "test-region",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}, nil
}

func (fakeNamespaces) ListNamespaces(context.Context) ([]namespace.Namespace, error) { return nil, nil }

func (fakeNamespaces) Ping(context.Context) error { return nil }

// fakeJobs is a job.Store that reads from a map and counts the other calls.
// Every method but Get fails the test of a route that calls it.
type fakeJobs struct {
	// StartStore is nil: no route of the tests calls CreateWithSource.
	job.StartStore

	jobs   map[job.ID]job.Job
	getErr error
	// getDamagedErr is the answer of GetDamaged when it is set.
	getDamagedErr error
	// listed answers List. Nil makes List fail the test of a route that calls it.
	listed func(job.Filter) job.Page
	calls  []string
	mu     sync.Mutex
	// damaged holds the damaged rows, by job ID: Get answers ErrDamaged for them.
	damaged map[job.ID]fakeDamaged
}

type fakeDamaged struct {
	row job.DamagedRow
	ns  namespace.Name
}

func newFakeJobs(jobs ...job.Job) *fakeJobs {
	f := &fakeJobs{
		StartStore:    nil,
		jobs:          map[job.ID]job.Job{},
		getErr:        nil,
		getDamagedErr: nil,
		listed:        nil,
		calls:         nil,
		mu:            sync.Mutex{},
		damaged:       nil,
	}
	for i := range jobs {
		f.jobs[jobs[i].ID] = jobs[i]
	}

	return f
}

var errUnexpected = errors.New("the jobs API called a method that it must not call")

func (f *fakeJobs) Create(context.Context, job.Job, *durable.StartRequest, namespace.Fence, []audit.Entry,
) (job.Job, bool, error) {
	f.note("Create")

	return job.Job{}, false, errUnexpected
}

// JobOfKey finds no job: the routes never call it.
func (f *fakeJobs) JobOfKey(context.Context, namespace.Name, string) (job.Job, bool, error) {
	f.note("JobOfKey")

	var none job.Job

	return none, false, nil
}

func (f *fakeJobs) Get(_ context.Context, id job.ID) (job.Job, error) {
	f.note("Get")

	if f.getErr != nil {
		return job.Job{}, f.getErr
	}

	f.mu.Lock()
	j, ok := f.jobs[id]
	_, damaged := f.damaged[id]
	f.mu.Unlock()

	if damaged {
		return job.Job{}, fmt.Errorf("%w: job %s", job.ErrDamaged, id)
	}

	if !ok {
		return job.Job{}, job.ErrNotFound
	}

	return j, nil
}

func (f *fakeJobs) List(_ context.Context, flt job.Filter) (job.Page, error) {
	f.note("List")

	if f.listed == nil {
		return job.Page{Jobs: nil, Damaged: nil, After: ""}, errUnexpected
	}

	return f.listed(flt), nil
}

func (f *fakeJobs) Apply(context.Context, job.Change, namespace.Fence, []audit.Entry) (job.Job, error) {
	f.note("Apply")

	return job.Job{}, errUnexpected
}

func (f *fakeJobs) SetVerification(context.Context, job.ID, job.VerificationResult, namespace.Fence, []audit.Entry,
) error {
	f.note("SetVerification")

	return errUnexpected
}

func (f *fakeJobs) SetCleanup(context.Context, job.ID, job.Cleanup, namespace.Fence, []audit.Entry) error {
	f.note("SetCleanup")

	return errUnexpected
}

func (f *fakeJobs) Orphans(context.Context, int) ([]job.Orphan, []job.DamagedRow, error) {
	f.note("Orphans")

	return nil, nil, errUnexpected
}

func (f *fakeJobs) GetDamaged(_ context.Context, id job.ID) (job.DamagedRow, namespace.Name, error) {
	f.note("GetDamaged")

	if f.getDamagedErr != nil {
		return job.DamagedRow{ID: "", UnitID: "", Reason: "", State: "", Version: 0}, "", f.getDamagedErr
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	d, ok := f.damaged[id]
	if !ok {
		return job.DamagedRow{ID: "", UnitID: "", Reason: "", State: "", Version: 0}, "", job.ErrNotFound
	}

	return d.row, d.ns, nil
}

func (f *fakeJobs) CancelDamaged(
	context.Context, job.ID, namespace.Fence, []audit.Entry,
) (job.DamagedCancel, error) {
	f.note("CancelDamaged")

	return job.DamagedCancel{}, errUnexpected
}

// set stores j, so a running stream finds the new record at its next read.
func (f *fakeJobs) set(j *job.Job) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.jobs[j.ID] = *j
}

func (f *fakeJobs) note(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, name)
}

func (f *fakeJobs) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.calls)
}

// tokenAuthenticator signs in the principal ada for testToken.
type tokenAuthenticator struct{}

func (tokenAuthenticator) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	if token != testToken {
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	return identity.Principal{
		Subject: "ada", DisplayName: "ada", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}, nil
}

// errNoListing reports a call of ListObjects, which no route of this API makes.
var errNoListing = errors.New("no route lists objects")

// recordingAuthorizer allows the checks that holds names, as "<action> <object>",
// returns fail[key] for checks in fail, and records every check in order.
type recordingAuthorizer struct {
	holds map[string]bool
	fail  map[string]error
	// once holds the checks that pass one time without a hold, and then follow the holds.
	once   map[string]bool
	checks []string
	mu     sync.Mutex
}

func newAuthorizer(holds ...string) *recordingAuthorizer {
	a := &recordingAuthorizer{
		holds: map[string]bool{}, fail: map[string]error{}, once: map[string]bool{}, checks: nil, mu: sync.Mutex{},
	}
	for _, h := range holds {
		a.holds[h] = true
	}

	return a
}

func (a *recordingAuthorizer) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, obj identity.Object,
) error {
	key := string(action) + " " + obj.String()

	a.mu.Lock()
	defer a.mu.Unlock()

	a.checks = append(a.checks, key)

	if a.once[key] {
		delete(a.once, key)

		return nil
	}

	if err := a.fail[key]; err != nil {
		return err
	}

	if !a.holds[key] {
		return fmt.Errorf("%w: %s", identity.ErrDenied, key)
	}

	return nil
}

func (*recordingAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, errNoListing
}

// revoke removes a check from the ones that the authorizer allows.
func (a *recordingAuthorizer) revoke(hold string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	delete(a.holds, hold)
}

func (a *recordingAuthorizer) seen() []string {
	a.mu.Lock()
	defer a.mu.Unlock()

	return slices.Clone(a.checks)
}

func newHandler(t *testing.T, authz identity.Authorizer, jobs job.Store) testHandler {
	t.Helper()

	return newStartHandler(t, authz, jobs, nil, nil)
}

// newStartHandler is newHandler with a job service and an audit store.
func newStartHandler(
	t *testing.T, authz identity.Authorizer, jobs job.Store, starter job.Starter, entries audit.Store,
) testHandler {
	t.Helper()

	return newWorkerHandler(
		t,
		authz,
		handlerDeps{
			jobs:        jobs,
			units:       nil,
			starter:     starter,
			entries:     entries,
			artifacts:   nil,
			planReaders: nil,
			logs:        nil,
			cursors:     nil,
		},
		nil,
	)
}

// handlerDeps are the stores and services behind a test handler.
type handlerDeps struct {
	jobs        job.Store
	units       coreinventory.Reader
	starter     job.Starter
	entries     audit.Store
	artifacts   job.ArtifactReader
	planReaders []plansummary.PlanReader
	logs        *jobsapi.LogOptions
	cursors     secret.Wrapper
}

// newWorkerHandler is newStartHandler with the worker check of the start.
func newWorkerHandler(t *testing.T, authz identity.Authorizer, deps handlerDeps, workers admit.Source) testHandler {
	t.Helper()

	return newLoggedWorkerHandler(t, authz, deps, workers, slog.New(slog.DiscardHandler))
}

// newLoggedWorkerHandler is newWorkerHandler with the logger of the handler,
// so that a test reads what the handler logs.
func newLoggedWorkerHandler(
	t *testing.T, authz identity.Authorizer, deps handlerDeps, workers admit.Source, logger *slog.Logger,
) testHandler {
	t.Helper()

	cfg := handlerConfig(t, authz, deps)
	cfg.Workers, cfg.Logger = workers, logger

	return serveConfig(t, cfg)
}

// handlerConfig returns the configuration of a handler over deps. It logs nothing.
func handlerConfig(t *testing.T, authz identity.Authorizer, deps handlerDeps) jobsapi.Config {
	t.Helper()

	// The handler needs an audit store; a test that reads the entries passes its own.
	entries := deps.entries
	if entries == nil {
		entries = newTestAudit()
	}

	namespaces, err := namespace.NewService(
		namespace.Config{Store: fakeNamespaces{}, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	return jobsapi.Config{
		Idempotency:       nil,
		AddressGate:       nil,
		Edits:             nil,
		Decisions:         nil,
		Principals:        requesterIDs{},
		Namespaces:        namespaces,
		Jobs:              deps.jobs,
		Units:             deps.units,
		Artifacts:         deps.artifacts,
		PlanReaders:       deps.planReaders,
		Logs:              deps.logs,
		Cursors:           deps.cursors,
		Approvers:         gate.ApproverPolicy{Production: false, IsDev: nil},
		Starter:           deps.starter,
		Freezes:           nil,
		Workers:           nil,
		Pools:             nil,
		Runners:           nil,
		Authenticator:     tokenAuthenticator{},
		Authorizer:        authz,
		Audit:             entries,
		OnAuditFailure:    nil,
		DenialLimiter:     nil,
		Sessions:          nil,
		Logger:            slog.New(slog.DiscardHandler),
		Now:               nil,
		FreshPolicy:       nil,
		PlanRevealers:     nil,
		Unstored:          nil,
		UnstoredInstaller: nil,
		LastDurable:       nil,
		StateGuard:        nil,
	}
}

func serveConfig(t *testing.T, cfg jobsapi.Config) testHandler {
	t.Helper()

	handler, err := jobsapi.NewHandler(cfg)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return testHandler{Handler: handler, served: apidesctest.CheckStatus(t, handler)}
}

// testHandler is the handler of the adapter with the check of the success
// statuses on its answers: a test fails when a handler answers a success
// status that the description does not give.
type testHandler struct {
	*jobsapi.Handler

	served http.Handler
}

// ServeHTTP serves with the check.
func (h testHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.served.ServeHTTP(w, r) }

// unitOf returns the unit reference of the workspace net in the namespace ns.
func unitOf(t *testing.T, ns namespace.Name, unitID string) identity.Object {
	t.Helper()

	o, err := identity.UnitObject("opentofu", ns, "net")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	return o.WithUnitID(unitID)
}

// runningJob returns a running runner job of the unit net in acme, with a
// plan phase that holds a plan, a step record with a log, a gate and an
// approval.
func runningJob(t *testing.T, id job.ID) job.Job {
	t.Helper()

	at := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)

	return job.Job{
		ID:          id,
		NamespaceID: "",
		Spec: job.Spec{
			Unit: unitOf(t, "acme", testUnit), Operation: job.OperationApply, Purpose: "", Executor: job.ExecutorRunner,
			Location: job.Location{
				Connection: "", Repository: "acme/infra", Ref: "main", Directory: "net", Revision: "abc123",
			},
			LocationSource: job.LocationSourceRequest,
			Steps: []job.Step{
				{
					Name:             "plan",
					Role:             job.RoleTool,
					Phase:            job.PhasePlan,
					Args:             []string{"tofu", "plan", "-var=token=hunter2"},
					Env:              map[string]string{"TF_LOG": "debug"},
					Dir:              "",
					Timeout:          0,
					AllowFailure:     false,
					ChangesResources: false,
					Outputs:          nil,
				},
			},
			Pool: "pool-1", Profiles: nil, Edits: nil, Delivery: "",
			Defaulted:    nil,
			RefProtected: false,
		},
		State: job.StateRunning,
		Wait:  job.WaitNone, WaitsFor: "",
		Reason:     "",
		Current:    1,
		StartedBy:  "ada",
		Source:     job.SourceSchedule,
		Agent:      "",
		AgentMode:  "",
		BreakGlass: nil,
		Trigger:    nil,
		Delivery:   nil,
		Closed:     nil,
		Intent:     nil, NoPush: nil,
		Cleanup:          nil,
		Verification:     job.VerificationNone,
		VerificationNote: nil,
		IdempotencyKey:   "key-1",
		RequestHash:      "",
		Version:          3,
		CreatedAt:        at,
		UpdatedAt:        at.Add(time.Minute),
		Phases: []job.Phase{
			{
				ProxyLogs: nil,
				Kind:      job.PhasePlan, Operation: "dop-internal-operation", Claims: 1, Executor: "runner-1",
				Steps: []job.StepRecord{{
					Name: "plan", Token: 1, ExitCode: 0, StartedAt: at, FinishedAt: at.Add(time.Second),
					Log: &job.LogRef{
						ID: "jlv-1", ItemKey: "ik-secret", Version: 1, Chunks: 2, SHA256: "", Size: 42,
						CreatedAt: at, ClosedAt: at.Add(time.Second), ExpiresAt: time.Time{}, RedactedAt: time.Time{},
						ReplacedBy: "", Matches: 0,
						Replaces: "",
					},
					Earlier:     nil,
					CleanupMode: job.CleanupPID1,
					RunAs:       nil,
				}},
				StateVersion: "sv-1",
				Plan: &job.PlanRef{
					ID:           "pln-1",
					ItemKey:      "ik-plan-secret",
					StateVersion: "sv-1",
					Parts: []job.PlanPart{
						{
							Kind:       job.OutputPlanDisplay,
							Size:       10,
							SHA256:     "ab",
							Secret:     false,
							StoredSize: 0,
							StoredMD5:  "",
						},
					},
					CreatedAt:  at,
					ExpiresAt:  at.Add(time.Hour),
					RedactedAt: time.Time{},
				},
				Gates: []job.Gate{
					{
						Type:      job.GateApproval,
						Name:      "",
						Approvals: 1,
						Groups:    []string{"ops"},
						GroupIDs:  nil,
						AllowSelf: false,
						Timeout:   0,
						BindPlan:  true,
						FreshAuth: gate.NoFreshAuth(),
						Users:     nil,
						UserIDs:   nil, MachineIDs: nil, HumansOnly: false,
						UnitOwners: false,
						Scope:      gate.Scope{},
					},
				},
				Approvals: nil, StartedAt: at, FinishedAt: at.Add(time.Second),
				Waits:     0,
				HeldToken: 0,
				Refusals: []job.Refusal{
					{
						Runner: "run-1", Reason: job.ReleaseImagePullFailed,
						At:               time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC),
						OthersFirstUntil: time.Date(2026, 12, 22, 12, 2, 0, 0, time.UTC),
					},
					{
						Runner: "run-2", Reason: job.ReleaseLauncherExit,
						At: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC), OthersFirstUntil: time.Time{},
					},
				},
				Decision: nil,
				Earlier: []job.PhaseAttempt{{
					Claims: 2, Steps: 3, Executor: "rnr-old", StateVersion: "sv-0", Plan: "pln-old", Reason: "stale",
					StartedAt: at, FinishedAt: at.Add(time.Second), ReplacedAt: at.Add(time.Minute),
				}},
				ReportedAt: time.Time{},
			},
			{
				ProxyLogs: nil,
				Kind:      job.PhaseApply, Operation: "dop-internal-operation-2", Claims: 0, Executor: "", Steps: nil,
				StateVersion: "", Plan: nil, Gates: nil,
				Approvals: []job.Approval{
					{
						Gate:    job.GateApproval,
						For:     nil,
						Subject: "bo",
						Agent:   "",
						Verdict: job.VerdictApprove,
						Comment: "ok",
						Plan:    nil,
						At:      at,
						Auth:    "",
						AuthAt:  time.Time{}, Credential: identity.CredentialSession, MachineID: "",
					},
				},
				StartedAt: time.Time{}, FinishedAt: time.Time{},
				Refusals:   nil,
				Waits:      0,
				HeldToken:  0,
				Decision:   nil,
				Earlier:    nil,
				ReportedAt: time.Time{},
			},
		},
		StateChangedAt: time.Time{},
		StartedByID:    "prn-1", Restored: nil,
		StartedWith: "",
	}
}

// request is one call of a test: the method, the path, the token and the body.
type request struct {
	method, path, token string
}

func serve(t *testing.T, h http.Handler, r request) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), r.method, r.path, strings.NewReader(""))
	if r.token != "" {
		req.Header.Set("Authorization", "token "+r.token)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

func jobPath(ns, id string) string {
	return "/api/dustpan/v1/namespaces/" + ns + "/jobs/" + id
}

// holdsBoth are the checks of a caller that can read the job testJob.
func holdsBoth() []string {
	return []string{
		string(identity.ActionNamespaceRead) + " acme",
		string(identity.ActionJobRead) + " opentofu:acme/net",
	}
}

// TestRoutesDeclareActions walks every route and fails for a route with no
// scope, no read action or no resolver. It checks both directions: every
// served pattern has a table row, and every table row is served. The API
// serves no write route.
func TestRoutesDeclareActions(t *testing.T) {
	t.Parallel()

	handler := newHandler(t, newAuthorizer(), newFakeJobs())
	byPattern := map[string]jobsapi.Route{}

	for _, route := range handler.Routes() {
		pattern := route.Method + " " + route.Path
		if _, dup := byPattern[pattern]; dup {
			t.Fatalf("duplicate route %q", pattern)
		}

		byPattern[pattern] = route

		checkRoute(t, handler, pattern, &route)
	}

	if len(byPattern) == 0 {
		t.Fatal("the API serves no route")
	}

	for _, pattern := range handler.RegisteredPatterns() {
		if _, ok := byPattern[pattern]; !ok {
			t.Errorf("served route %q has no table row", pattern)
		}
	}
}

// checkRoute fails for a route that declares too little, and proves that the
// route fails closed for a request with no token: it answers 401.
func checkRoute(t *testing.T, handler http.Handler, pattern string, route *jobsapi.Route) {
	t.Helper()

	switch {
	case route.Scope != jobsapi.ScopeAuthorized:
		t.Errorf("route %q is not authorized: this API serves no public route", pattern)
	case !slices.Contains(route.Reads, identity.ActionJobRead) && !slices.Contains(route.Filters, identity.ActionJobRead):
		t.Errorf("route %q declares no job:read action", pattern)
	case route.Resolve == nil || route.Serve == nil:
		t.Errorf("route %q declares no resolver or no handler", pattern)
	case route.Method != http.MethodGet:
		t.Errorf("route %q: this slice serves reads only", pattern)
	default:
	}

	path := strings.NewReplacer("{namespace}", "acme", "{job_id}", testJob).Replace(route.Path)

	rec := serve(t, handler, request{method: route.Method, path: path, token: ""})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("route %q with no token = %d, want 401", pattern, rec.Code)
	}
}

// TestNoMuxBypass proves every served route goes through the recorder: it
// fails if any production file in this package builds a ServeMux or touches
// the inner mux of patternMux outside routes.go.
func TestNoMuxBypass(t *testing.T) {
	t.Parallel()

	entries, err := packageSources.ReadDir(".")
	if err != nil {
		t.Fatalf("read package sources: %v", err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if name == "routes.go" || strings.HasSuffix(name, "_test.go") {
			continue
		}

		content, err := packageSources.ReadFile(name)
		if err != nil {
			t.Fatalf("read file %s: %v", name, err)
		}

		for _, needle := range []string{"NewServeMux", "servemux"} {
			if strings.Contains(string(content), needle) {
				t.Fatalf("file %s reaches the mux without recording (contains %q)", name, needle)
			}
		}
	}
}

// TestRouteEnforcesTheChecks proves the order and the answer of the checks:
// a refused namespace read or job read answers the one 404, and a caller who
// holds both passes.
func TestRouteEnforcesTheChecks(t *testing.T) {
	t.Parallel()

	checks := holdsBoth()

	for held := range len(checks) + 1 {
		t.Run(fmt.Sprintf("holding %d of %d checks", held, len(checks)), func(t *testing.T) {
			t.Parallel()

			authz := newAuthorizer(checks[:held]...)
			rec := serve(t, newHandler(t, authz, newFakeJobs(runningJob(t, testJob))),
				request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

			want := http.StatusNotFound
			if held == len(checks) {
				want = http.StatusOK
			}

			if rec.Code != want {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body.String(), want)
			}

			// The namespace read of the path runs once before the lookup, for the
			// IP allowlist, and once more with the other checks.
			wantChecks := append([]string{checks[0]}, checks[:min(held+1, len(checks))]...)
			if got := authz.seen(); !slices.Equal(got, wantChecks) {
				t.Errorf("checks = %q, want %q, in order", got, wantChecks)
			}

			if want == http.StatusNotFound && !strings.Contains(rec.Body.String(), `"message":"not found"`) {
				t.Errorf("body = %s, want the 404 of an unknown job", rec.Body.String())
			}
		})
	}
}

// TestUnreadableJobAnswersLikeUnknownJob proves a caller cannot tell a job
// that it may not read from a job that does not exist: the status and the
// body are the same.
func TestUnreadableJobAnswersLikeUnknownJob(t *testing.T) {
	t.Parallel()

	handler := newHandler(t, newAuthorizer(string(identity.ActionNamespaceRead)+" acme"),
		newFakeJobs(runningJob(t, testJob)))

	unreadable := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})
	unknown := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", otherJob), token: testToken})

	if unreadable.Code != unknown.Code || unreadable.Body.String() != unknown.Body.String() {
		t.Fatalf("unreadable = %d %s, unknown = %d %s; want the same answer", unreadable.Code,
			unreadable.Body.String(), unknown.Code, unknown.Body.String())
	}
}

// TestUnknownObjectsAnswerAlike proves an unknown namespace, an unknown job,
// a job of another namespace and a malformed job ID answer 404 before any
// check of the caller runs for the job.
func TestUnknownObjectsAnswerAlike(t *testing.T) {
	t.Parallel()

	foreign := runningJob(t, otherJob)
	foreign.Spec.Unit = unitOf(t, "other", testUnit)

	noUnitID := runningJob(t, "job-nounitidnounitidnoun")
	noUnitID.Spec.Unit = unitOf(t, "acme", "")

	authz := newAuthorizer()
	jobs := newFakeJobs(runningJob(t, testJob), foreign, noUnitID)
	handler := newHandler(t, authz, jobs)

	for _, path := range []string{
		jobPath("absent", testJob),
		jobPath("acme", "job-unknownunknownunknow"),
		// The job exists, in another namespace than the path names.
		jobPath("acme", otherJob),
		jobPath("other", testJob),
		// A stored job with no unit ID is no job that a reader may see.
		jobPath("acme", "job-nounitidnounitidnoun"),
		jobPath("BAD%20NAME", testJob),
		jobPath("acme", "not-a-job-id"),
		jobPath("acme", "job-"+strings.Repeat("a", 80)),
		jobPath("acme", "job-with%2Fslash"),
	} {
		rec := serve(t, handler, request{method: http.MethodGet, path: path, token: testToken})
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"message":"not found"`) {
			t.Errorf("GET %s = %d %s, want the 404 of an unknown job", path, rec.Code, rec.Body.String())
		}
	}

	// Only the namespace read of the path may run, for the IP allowlist. No
	// check names a job that does not exist.
	for _, got := range authz.seen() {
		if !strings.HasPrefix(got, "namespace:read ") {
			t.Errorf("check %q ran for a job that does not exist, want the namespace read only", got)
		}
	}
}

// TestWriteMethodsAreNotServed proves a method other than GET answers 405 and
// reaches no store method.
func TestWriteMethodsAreNotServed(t *testing.T) {
	t.Parallel()

	jobs := newFakeJobs(runningJob(t, testJob))
	handler := newHandler(t, newAuthorizer(holdsBoth()...), jobs)

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		rec := serve(t, handler, request{method: method, path: jobPath("acme", testJob), token: testToken})
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s = %d, want 405", method, rec.Code)
		}
	}

	if got := jobs.called(); len(got) != 0 {
		t.Errorf("store calls = %q, want none", got)
	}
}

// TestJobDocument proves the document of a job read: the fields a person
// needs, and none of the fields that a reader must not get.
func TestJobDocument(t *testing.T) {
	t.Parallel()

	handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(runningJob(t, testJob)))
	rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()

	for _, want := range []string{
		`"id":"` + testJob + `"`, `"namespace":"acme"`, `"tool":"OpenTofu"`, `"id":"` + testUnit + `"`,
		`"operation":"apply"`, `"executor":"runner"`, `"state":"running"`, `"current":1`, `"startedBy":"ada"`,
		`"version":3`, `"source":"schedule"`, `"kind":"plan"`, `"kind":"apply"`, `"stateVersion":"sv-1"`, `"poolID":"pool-1"`,
		`"earlierAttempts":[{"claims":2,"steps":3,"executor":"rnr-old","stateVersion":"sv-0","plan":"pln-old","reason":"stale",` +
			`"startedAt":"2026-10-20T09:00:00Z","finishedAt":"2026-10-20T09:00:01Z","replacedAt":"2026-10-20T09:01:00Z"}]`,

		`"repository":"acme/infra"`, `"exitCode":0`, `"cleanupMode":"pid1"`, `"subject":"bo"`, `"verdict":"approve"`,
		`"name":"plan","role":"tool","phase":"plan","changesResources":false`,
		`"refusals":[{"runner":"run-1","reason":"image-pull-failed","at":"2026-12-22T12:00:00Z",` +
			`"othersFirstUntil":"2026-12-22T12:02:00Z"},` +
			`{"runner":"run-2","reason":"launcher-exit","at":"2026-12-22T12:00:00Z"}]`, `"refusals":[]`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}

	// A step answers its name, role and phase only. The server never answers
	// the arguments or the variables of a step, the internal operation of a
	// phase, or the item key of a plan or a log. The profile answers by name.
	for _, hidden := range []string{
		"hunter2", "TF_LOG", "dop-internal-operation", "ik-plan-secret", "ik-secret",
		`"args"`, `"env"`, `"idempotencyKey"`, "key-1",
	} {
		if strings.Contains(body, hidden) {
			t.Errorf("body holds %q: %s", hidden, body)
		}
	}

	if strings.Contains(body, "0001-01-01") {
		t.Errorf("body holds a zero time: %s", body)
	}

	if n := strings.Count(body, `"earlierAttempts"`); n != 1 {
		t.Errorf("body names earlier attempts %d times, want only for the phase that ran again: %s", n, body)
	}
}

// TestJobDocumentShowsTheHolder proves that the document of a waiting job names
// what holds it, and that the member is absent for a job that waits for nothing.
func TestJobDocumentShowsTheHolder(t *testing.T) {
	t.Parallel()

	waiting := runningJob(t, testJob)
	waiting.State, waiting.Wait, waiting.WaitsFor = job.StateQueued, job.WaitUnitBusy, "job-9"

	for want, j := range map[string]job.Job{`"waitsFor":"job-9"`: waiting, "": runningJob(t, testJob)} {
		handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(j))
		rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, want) ||
			want == "" && strings.Contains(body, "waitsFor") {
			t.Errorf("answer = %d %s, want %q", rec.Code, body, want)
		}
	}
}

// TestJobDocumentShowsTheDefaultedValues proves that a job document names the
// values that the request did not give, and leaves the member out when the
// request gave all of them.
func TestJobDocumentShowsTheDefaultedValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		list   []string
		want   []string
		absent []string
	}{
		{"none", nil, nil, []string{`"defaulted"`}},
		{"the pool", []string{"pool"}, []string{`"defaulted":["pool"]`}, nil},
		{"both", []string{"pool", "location"}, []string{`"defaulted":["pool","location"]`}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			j := runningJob(t, testJob)
			j.Spec.Defaulted = tt.list

			checkDocument(t, &j, tt.want, tt.absent)
		})
	}
}

// checkDocument reads the document of j and checks which texts it holds.
func checkDocument(t *testing.T, j *job.Job, want, absent []string) {
	t.Helper()

	handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(*j))
	rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})
	body := rec.Body.String()

	for _, text := range want {
		if !strings.Contains(body, text) {
			t.Errorf("body lacks %s: %s", text, body)
		}
	}

	for _, text := range absent {
		if strings.Contains(body, text) {
			t.Errorf("body holds %s: %s", text, body)
		}
	}
}

// TestJobDocumentShowsTheProfiles proves that a document names each profile
// revision of the job, and not the authority of an attachment.
func TestJobDocumentShowsTheProfiles(t *testing.T) {
	t.Parallel()

	j := runningJob(t, testJob)
	checkDocument(t, &j, nil, []string{`"profiles"`, `"profile"`})

	pin, err := job.NewProfilePin(job.ProfilePinParams{
		Attachment: "pat-1", Authority: "prn-secret", Object: identity.NamespaceObject("acme"),
		Root: job.ProfileRevision{ID: "prf-1", Name: "base", Revision: 4},
		Reads: []job.ProfilePinRead{{
			By: "prf-1", Reference: "aws@stable", Target: job.ProfileRevision{ID: "prf-2", Name: "aws", Revision: 7},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	j.Spec.Profiles = []job.ProfilePin{pin}

	checkDocument(t, &j, []string{
		`"profiles":[{"attachment":"pat-1","id":"prf-1","name":"base","revision":4,` +
			`"imports":[{"id":"prf-2","name":"aws","revision":7}]}]`,
	}, []string{"prn-secret"})
}

// TestJobDocumentShowsThePurpose proves that a drift check says so in its
// document, and that a job with no purpose leaves the member out.
func TestJobDocumentShowsThePurpose(t *testing.T) {
	t.Parallel()

	for purpose, want := range map[job.Purpose]bool{job.PurposeDriftCheck: true, job.PurposeNone: false} {
		j := runningJob(t, testJob)
		j.Spec.Purpose = purpose

		handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(j))
		rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

		if got := strings.Contains(rec.Body.String(), `"purpose":"drift-check"`); got != want ||
			(!want && strings.Contains(rec.Body.String(), `"purpose"`)) {
			t.Errorf("purpose %q: body = %s, want the purpose member = %t", purpose, rec.Body.String(), want)
		}
	}
}

// TestStoreFailureAnswers500 proves a failure of the store answers 500 with
// no detail of the failure.
func TestStoreFailureAnswers500(t *testing.T) {
	t.Parallel()

	jobs := newFakeJobs()
	jobs.getErr = errStore
	handler := newHandler(t, newAuthorizer(holdsBoth()...), jobs)

	rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") ||
		strings.Contains(rec.Body.String(), "database") {
		t.Fatalf("status = %d %s, want 500 with no detail", rec.Code, rec.Body.String())
	}
}

// TestNewHandlerNeedsItsDependencies proves a missing dependency fails the
// build of the handler.
func TestNewHandlerNeedsItsDependencies(t *testing.T) {
	t.Parallel()

	_, err := jobsapi.NewHandler(jobsapi.Config{
		Idempotency: nil,
		Edits:       nil,
		Decisions:   nil,
		AddressGate: nil,
		Principals:  requesterIDs{},
		Namespaces:  nil,
		Jobs:        nil,
		Units:       nil,
		Artifacts:   nil, PlanReaders: nil, PlanRevealers: nil,
		Logs:              nil,
		Cursors:           nil,
		Approvers:         gate.ApproverPolicy{Production: false, IsDev: nil},
		Starter:           nil,
		Freezes:           nil,
		Workers:           nil,
		Pools:             nil,
		Runners:           nil,
		Authenticator:     nil,
		Authorizer:        nil,
		Audit:             newTestAudit(),
		OnAuditFailure:    nil,
		DenialLimiter:     nil,
		Sessions:          nil,
		Logger:            nil,
		Now:               nil,
		FreshPolicy:       nil,
		Unstored:          nil,
		UnstoredInstaller: nil,
		LastDurable:       nil,
		StateGuard:        nil,
	})
	if !errors.Is(err, jobsapi.ErrMissingDependency) {
		t.Fatalf("NewHandler with no dependency = %v, want ErrMissingDependency", err)
	}
}

// kindsOf returns the action and the kind of the object of each check, as
// "<action> <kind>". A check is written as "<action> <object>". Each pair
// stays, so one action on two kinds gives two entries.
func kindsOf(t *testing.T, checks []string) map[string]bool {
	t.Helper()

	out := map[string]bool{}

	for _, check := range checks {
		action, text, _ := strings.Cut(check, " ")

		obj, err := identity.ParseObject(text)
		if err != nil {
			t.Fatalf("object of check %q: %v", check, err)
		}

		var kind string

		switch {
		case obj.IsUnit():
			kind = apidesc.KindUnit
		case obj.IsNamespace():
			kind = apidesc.KindNamespace
		case obj.IsCollection():
			kind = apidesc.KindCollection
		case obj.IsCaller():
			kind = apidesc.KindCaller
		case obj.IsServer():
			kind = apidesc.KindServer
		default:
			t.Fatalf("check %q has an object of no kind in the description", check)
		}

		out[action+" "+kind] = true
	}

	return out
}

// describedKinds returns the action and the kind of the object that the
// description gives to each action, as "<action> <kind>".
func describedKinds(objects map[string]string) map[string]bool {
	out := make(map[string]bool, len(objects))

	for action, kind := range objects {
		out[action+" "+kind] = true
	}

	return out
}

// TestKindsKeepEachActionKindPair proves that the comparison of the checks
// with the description keeps every action-kind pair. One action that a route
// checks on two kinds gives two pairs, and the kind that the description
// leaves out fails the comparison in either order.
func TestKindsKeepEachActionKindPair(t *testing.T) {
	t.Parallel()

	unit := "unit:read opentofu:acme/net"
	namespaceCheck := "unit:read acme"
	both := map[string]bool{
		"unit:read " + apidesc.KindUnit:      true,
		"unit:read " + apidesc.KindNamespace: true,
	}

	for name, tc := range map[string]struct {
		checks  []string
		objects map[string]string
		checked map[string]bool
		same    bool
	}{
		"unit check first, unit described": {
			[]string{unit, namespaceCheck}, map[string]string{"unit:read": apidesc.KindUnit}, both, false,
		},
		"namespace check first, unit described": {
			[]string{namespaceCheck, unit}, map[string]string{"unit:read": apidesc.KindUnit}, both, false,
		},
		"unit check first, namespace described": {
			[]string{unit, namespaceCheck}, map[string]string{"unit:read": apidesc.KindNamespace}, both, false,
		},
		"namespace check first, namespace described": {
			[]string{namespaceCheck, unit}, map[string]string{"unit:read": apidesc.KindNamespace}, both, false,
		},
		"the unit check twice, unit described": {
			[]string{unit, unit},
			map[string]string{"unit:read": apidesc.KindUnit},
			map[string]bool{"unit:read " + apidesc.KindUnit: true},
			true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := kindsOf(t, tc.checks)
			if !maps.Equal(got, tc.checked) {
				t.Fatalf("kinds = %v, want %v", got, tc.checked)
			}

			if same := maps.Equal(got, describedKinds(tc.objects)); same != tc.same {
				t.Errorf("the checks %v and the description %v are equal = %t, want %t",
					got, tc.objects, same, tc.same)
			}
		})
	}
}

// TestDescriptionHoldsTheChecksOfTheRoute sends a request that passes every
// check, and compares the checks that the authorizer saw with the actions and
// the objects of the description. A check that the description leaves out, a
// check on another kind of object, and an action that no check makes all fail
// the test.
func TestDescriptionHoldsTheChecksOfTheRoute(t *testing.T) {
	t.Parallel()

	authz := newAuthorizer(holdsBoth()...)
	handler := newHandler(t, authz, newFakeJobs(runningJob(t, testJob)))

	rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", rec.Code, rec.Body.String())
	}

	got := kindsOf(t, authz.seen())

	var op apidesc.Operation

	for _, o := range handler.Operations() {
		if o.ID == "getJob" {
			op = o
		}
	}

	if want := describedKinds(op.ActionObjects); !maps.Equal(got, want) {
		t.Errorf("the route checks %v, and the description lists %v", got, want)
	}
}

// TestCreateJobNeverTakesAUnitID proves that a body with the stable ID of a
// unit of another namespace starts no job on that unit: the handler refuses the
// field, or the unit of the request is the unit that the namespace of the path
// and the tool and the name of the body name, with no unit ID.
func TestCreateJobNeverTakesAUnitID(t *testing.T) {
	t.Parallel()

	const foreignID = "unt-of-another-namespace"

	tests := []struct {
		name string
		body string
	}{
		{
			name: "a unit ID in the unit",
			body: `{"unit":{"tool":"opentofu","name":"net","id":"` + foreignID + `","unitId":"` + foreignID +
				`"},"operation":"plan","pool":"ci"}`,
		},
		{
			name: "a unit ID beside the unit",
			body: `{"unit":{"tool":"opentofu","name":"net"},"unitId":"` + foreignID + `","unit_id":"` + foreignID +
				`","operation":"plan","pool":"ci"}`,
		},
		{
			name: "a namespace beside the unit",
			body: `{"unit":{"tool":"opentofu","name":"net","namespace":"beta"},"namespace":"beta",` +
				`"operation":"plan","pool":"ci"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			h := newStartHandler(t, newAuthorizer(readsNamespace()...), newFakeJobs(), starter, nil)

			rec := post(t, h, testToken, tc.body)
			if rec.Code >= http.StatusInternalServerError {
				t.Fatalf("status = %d %s, want a refusal or a start", rec.Code, rec.Body.String())
			}

			starter.mu.Lock()
			defer starter.mu.Unlock()

			for _, req := range starter.requests {
				if req.Unit.UnitID() != "" || req.Unit.String() != "opentofu:acme/net" {
					t.Fatalf("start of %s with unit ID %q, want opentofu:acme/net with no unit ID",
						req.Unit, req.Unit.UnitID())
				}
			}
		})
	}
}

// TestJobShowsOnlyAKnownCleanupMode proves that a stored value that no launcher
// sends, for example a row of another version, does not reach the answer, and
// that a step with no mode has no key.
//
// Removal test: return the stored value as it is, and the bad row shows it.
func TestJobShowsOnlyAKnownCleanupMode(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		mode job.CleanupMode
		want string
	}{
		{"a known mode", job.CleanupSubreaper, `"cleanupMode":"subreaper"`},
		{"no mode", "", ""},
		{"an unknown mode", "cgroup", ""},
		{"an upper case mode", "PID1", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := jobDocumentWithMode(t, tt.mode)

			if tt.want != "" && !strings.Contains(doc, tt.want) {
				t.Fatalf("job document = %s, want %s", doc, tt.want)
			}

			if tt.want == "" && strings.Contains(doc, "cleanupMode") {
				t.Fatalf("job document = %s, want no cleanupMode key", doc)
			}
		})
	}
}

// TestJobShowsOnlyTheIDAndTheReasonOfARefusal reads the refusals of a phase as a person who
// can read the runners of the namespace, and as one who cannot. Both get the same answer:
// the ID of the runner, as in the executor of the phase, and a known reason. A reason that
// is a text of a runner does not reach the answer.
//
// Removal test: return the stored reason as it is, and the answer shows the text.
func TestJobShowsOnlyTheIDAndTheReasonOfARefusal(t *testing.T) {
	t.Parallel()

	const hostText = "/srv/keys on build-host-7"

	j := runningJob(t, testJob)
	j.Phases[0].Executor = "run-1"
	j.Phases[0].Refusals[1].Reason = hostText

	readRunners := string(identity.ActionNamespaceReadRunners) + " acme"

	for name, holds := range map[string][]string{
		"with namespace:read-runners":    append(holdsBoth(), readRunners),
		"without namespace:read-runners": holdsBoth(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			handler := newHandler(t, newAuthorizer(holds...), newFakeJobs(j))
			rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

			if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), hostText) {
				t.Fatalf("answer = %d %s, want 200 without the text of the runner", rec.Code, rec.Body.String())
			}

			var doc struct {
				Phases []map[string]any `json:"phases"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
				t.Fatalf("decode: %v", err)
			}

			want := []any{
				map[string]any{
					"runner": "run-1", "reason": "image-pull-failed", "at": "2026-12-22T12:00:00Z",
					"othersFirstUntil": "2026-12-22T12:02:00Z",
				},
				map[string]any{"runner": "run-2", "reason": "", "at": "2026-12-22T12:00:00Z"},
			}
			if got := doc.Phases[0]; got["executor"] != "run-1" || !reflect.DeepEqual(got["refusals"], want) {
				t.Fatalf("executor %v, refusals %v; want run-1 and %v", got["executor"], got["refusals"], want)
			}
		})
	}
}

// jobDocumentWithMode returns the body of the job document of a job whose
// first step has the cleanup mode mode.
func jobDocumentWithMode(t *testing.T, mode job.CleanupMode) string {
	t.Helper()

	j := runningJob(t, testJob)
	j.Phases[0].Steps[0].CleanupMode = mode

	handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(j))
	rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", rec.Code, rec.Body.String())
	}

	return rec.Body.String()
}

// TestJobDocumentTellsWhyAJobIsVerified checks the rule and the reason. A job with no
// result yet has neither.
func TestJobDocumentTellsWhyAJobIsVerified(t *testing.T) {
	t.Parallel()

	for state, tt := range map[job.Verification]struct {
		note *job.VerificationNote
		want string
	}{
		job.VerificationNone: {nil, `"updatedAt"`},
		job.VerificationPending: {
			nil, `"verification":"pending","verificationReason":"the server has no result yet; after 1 day`,
		},
		job.VerificationVerified: {
			&job.VerificationNote{Rule: job.RuleMergeCommit, Reason: ""},
			`"verification":"verified","verifiedBy":"merge-commit","version"`,
		},
		job.VerificationUnknown: {
			&job.VerificationNote{Rule: "", Reason: "no answer"},
			`"verification":"unknown","verificationReason":"no answer","version"`,
		},
	} {
		j := runningJob(t, testJob)
		j.Verification, j.VerificationNote = state, tt.note

		handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(j))
		rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tt.want) {
			t.Errorf("%s: answer = %d %s, want %s in it", state, rec.Code, rec.Body.String(), tt.want)
		}
	}
}

// TestJobDocumentNamesTheCleanup checks the result of the cleanup of a write-back
// job: it names the branch, and it is not there before the first result.
func TestJobDocumentNamesTheCleanup(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)

	for name, tt := range map[string]struct {
		cleanup *job.Cleanup
		want    string
	}{
		"no result": {nil, ""},
		"deleted": {
			&job.Cleanup{State: job.CleanupDeleted, Reason: "", At: at},
			`"cleanup":{"state":"deleted","branch":"dustpan/job-1","at":"2026-10-20T09:00:00Z"}`,
		},
		"kept": {
			&job.Cleanup{State: job.CleanupKept, Reason: "a person pushed", At: at},
			`"cleanup":{"state":"kept","branch":"dustpan/job-1","reason":"a person pushed","at":"2026-10-20T09:00:00Z"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := runningJob(t, testJob)
			j.Intent, j.Cleanup = &job.DeliveryIntent{
				Branch:  "dustpan/job-1",
				Changes: "digest-of-the-changes",
			}, tt.cleanup

			handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(j))
			rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})
			doc := rec.Body.String()

			if rec.Code != http.StatusOK || !strings.Contains(doc, tt.want) || strings.Contains(doc, "digest-of") {
				t.Fatalf("status = %d %s, want %s and no digest", rec.Code, doc, tt.want)
			}

			if tt.want == "" && strings.Contains(doc, `"cleanup"`) {
				t.Fatalf("job document = %s, want no cleanup", doc)
			}
		})
	}
}

// TestJobDocumentNamesThePush checks what the job says about a direct push with no delivery.
func TestJobDocumentNamesThePush(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)

	for name, tt := range map[string]struct {
		state  job.State
		noPush *job.NoPush
		want   string
	}{
		"not sent": {
			job.StateCanceled, &job.NoPush{Cause: job.NoPushNotSent, Token: 1, At: at},
			`"push":{"result":"not-made","cause":"not-sent","reason":"The job stopped before the server sent the ` +
				`commit to the Git host.","at":"2026-10-20T09:00:00Z"}`,
		},
		"refused": {
			job.StateCanceled, &job.NoPush{Cause: job.NoPushRefused, Token: 1, At: at},
			`"push":{"result":"not-made","cause":"refused","reason":"The Git host or its connection refused `,
		},
		"not known": {
			job.StateFailed, nil,
			`"push":{"result":"not-known","reason":"The server has no record that tells if the commit is on the ` +
				`branch. Search the branch for the trailer \"Dustpan-Job: ` + string(testJob) + `\"."}`,
		},
		"a job that runs": {job.StateRunning, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := runningJob(t, testJob)
			j.State, j.Spec.Delivery, j.NoPush = tt.state, job.DeliveryDirectPush, tt.noPush
			j.Intent = &job.DeliveryIntent{Branch: "main", Changes: "digest-of-the-changes"}

			handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(j))
			rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})
			doc := rec.Body.String()

			if rec.Code != http.StatusOK || !strings.Contains(doc, tt.want) || strings.Contains(doc, "digest-of") {
				t.Fatalf("status = %d %s, want %s and no digest", rec.Code, doc, tt.want)
			}

			if tt.want == "" && strings.Contains(doc, `"push"`) {
				t.Fatalf("job document = %s, want no push", doc)
			}
		})
	}
}

// TestJobDocumentNamesTheLiveChange proves that the document of a job that a
// restore ended names the change that ran when the restore replaced the data.
func TestJobDocumentNamesTheLiveChange(t *testing.T) {
	t.Parallel()

	const mark = `"restored":{"restore":"rst-1","at":"2026-10-20T09:00:00Z","stateInBackup":"queued"`

	for name, tt := range map[string]struct {
		live *job.LiveJob
		want string
	}{
		"no change": {nil, mark + `}`},
		"a step":    {&job.LiveJob{State: job.StateRunning, Step: "apply", Branch: ""}, mark + `,"live":{"state":"running","step":"apply"}}`},
		"a phase":   {&job.LiveJob{State: job.StateCanceling, Step: "", Branch: ""}, mark + `,"live":{"state":"canceling"}}`},
		"a commit": {
			&job.LiveJob{State: job.StateDispatched, Step: "commit", Branch: "opendustpan/net"},
			mark + `,"live":{"state":"dispatched","step":"commit","branch":"opendustpan/net"}}`,
		},
		"a record with no decode": {&job.LiveJob{State: "", Step: "", Branch: ""}, mark + `,"live":{"state":"unknown"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := runningJob(t, testJob)
			j.State = job.StateFailed
			j.Restored = &job.RestoreMark{
				Restore: "rst-1",
				At:      time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC),
				State:   job.StateQueued,
				Live:    tt.live,
			}

			handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(j))
			rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tt.want) {
				t.Fatalf("status = %d %s, want %s", rec.Code, rec.Body, tt.want)
			}
		})
	}
}

type requesterIDs struct{}

func (requesterIDs) IDOf(context.Context, string) (string, error) { return "prn-1", nil }
