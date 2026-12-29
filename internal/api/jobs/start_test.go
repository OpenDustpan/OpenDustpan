package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/api/refusal/refusaltest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

const jobsURL = "/api/dustpan/v1/namespaces/acme/jobs"

var errDriver = errors.New("driver: password=hunter2 refused at /var/lib/secret/path")

// fakeStarter is a job.Starter that records the actor and the request of each
// start, and answers with its job, its created flag and its error.
type fakeStarter struct {
	job.Starter

	mu       sync.Mutex
	actors   []job.Actor
	requests []job.StartRequest
	started  job.Job
	created  bool
	err      error
	// keys, when it is not nil, makes a start with a key that it saw before
	// answer created false, as the job store does.
	keys map[string]bool
}

func (f *fakeStarter) StartOnce(_ context.Context, a job.Actor, req job.StartRequest) (job.Job, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.actors = append(f.actors, a)
	f.requests = append(f.requests, req)

	if f.err != nil {
		return job.Job{}, false, f.err
	}

	if f.keys != nil && req.IdempotencyKey != "" {
		seen := f.keys[req.IdempotencyKey]
		f.keys[req.IdempotencyKey] = true

		return f.started, !seen, nil
	}

	return f.started, f.created, nil
}

func (f *fakeStarter) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.requests)
}

// recordingAudit keeps the entries that the handler appends.
type recordingAudit struct {
	audit.Store

	mu      sync.Mutex
	entries []audit.Entry
}

func (a *recordingAudit) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.entries = append(a.entries, e)

	return e, nil
}

// AppendServer keeps an entry of the installation scope, so that a test counts
// the refusals of a namespace that does not exist.
func (a *recordingAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.entries = append(a.entries, e)

	return e, nil
}

func newFakeStarter(t *testing.T) *fakeStarter {
	t.Helper()

	j := runningJob(t, testJob)
	j.State = job.StateDispatched
	j.Source = job.SourceAPI

	return &fakeStarter{
		Starter: nil, mu: sync.Mutex{}, actors: nil, requests: nil, started: j, created: true, err: nil, keys: nil,
	}
}

const goodBody = `{"unit":{"tool":"opentofu","name":"net"},"operation":"plan","pool":"ci",` +
	`"location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"check"}`

// post sends one POST to the jobs route with the headers.
func post(t *testing.T, h http.Handler, token, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, jobsURL, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "token "+token)
	}

	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

func readsNamespace() []string { return []string{string(identity.ActionNamespaceRead) + " acme"} }

const planHold = "unit:run-plan opentofu:acme/net"

func startsPlan() []string { return append(readsNamespace(), planHold) }

func TestStartRouteIsDeclared(t *testing.T) {
	t.Parallel()

	with := newStartHandler(t, newAuthorizer(), newFakeJobs(), newFakeStarter(t), nil)

	checkPostRoute(t, with)

	if rec := post(t, with, "", goodBody); rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST with no token = %d, want 401", rec.Code)
	}

	for _, pattern := range with.RegisteredPatterns() {
		if strings.HasPrefix(pattern, "POST") && pattern != "POST "+jobsURLPattern &&
			pattern != "POST "+jobsURLPattern+"/{job_id}/approvals" &&
			pattern != "POST "+jobsURLPattern+"/{job_id}/cancel" &&
			pattern != "POST "+jobsURLPattern+"/{job_id}/confirmations" &&
			pattern != "POST "+jobsURLPattern+"/{job_id}/log-redactions" {
			t.Errorf("served pattern %q is not the declared route", pattern)
		}
	}

	checkStartOperation(t, with.Operations())

	// A server without a job service starts no job.
	without := newHandler(t, newAuthorizer(readsNamespace()...), newFakeJobs())
	for _, r := range without.Routes() {
		if r.Method == http.MethodPost {
			t.Fatalf("a handler with no job service serves %s %s", r.Method, r.Path)
		}
	}

	if rec := post(t, without, testToken, goodBody); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST without a job service = %d, want 405", rec.Code)
	}
}

// checkPostRoute checks that the handler declares one authorized POST route.
func checkPostRoute(t *testing.T, h testHandler) {
	t.Helper()

	var found *jobsapi.Route

	routes := h.Routes()
	for i := range routes {
		if routes[i].Method == http.MethodPost && routes[i].Path == jobsURLPattern {
			found = &routes[i]
		}
	}

	if found == nil {
		t.Fatal("a handler with a job service serves no POST route")
	}

	declares := found.Scope == jobsapi.ScopeAuthorized &&
		slices.Equal(found.Writes, []identity.Action{
			identity.ActionUnitRunPlan,
			identity.ActionUnitRunApply,
			identity.ActionUnitRunDestroy,
			identity.ActionUnitWriteBack, identity.ActionNamespaceBreakFreeze,
		}) && len(found.Reads) == 0
	serves := found.Resolve != nil && found.Serve != nil

	if !declares || !serves || !found.IdempotencyKey || !found.ETag {
		t.Fatalf("route = %+v, want an authorized POST that declares unit:run-plan, the key and the ETag", found)
	}
}

func checkStartOperation(t *testing.T, ops []apidesc.Operation) {
	t.Helper()

	for i := range ops {
		op := &ops[i]

		if op.ID != "startJob" {
			continue
		}

		// The wrapper reads the namespace of the path first, then the job
		// service checks the start action on the unit of the body.
		wantActions := []string{
			"namespace:read",
			"unit:run-plan",
			"unit:run-apply",
			"unit:run-destroy",
			"unit:write-back",
			"namespace:break-freeze",
		}
		wantObjects := map[string]string{
			"namespace:read":  apidesc.KindNamespace,
			"unit:run-plan":   apidesc.KindUnit,
			"unit:run-apply":  apidesc.KindUnit,
			"unit:write-back": apidesc.KindUnit, "unit:run-destroy": apidesc.KindUnit,
			"namespace:break-freeze": apidesc.KindNamespace,
		}

		if !op.IdempotencyKey || !op.ETag || !slices.Equal(op.Actions, wantActions) ||
			!maps.Equal(op.ActionObjects, wantObjects) {
			t.Fatalf("operation = %+v, want the key, the ETag, %v and the kinds %v", op, wantActions, wantObjects)
		}

		return
	}

	t.Fatalf("operations = %+v, want startJob", ops)
}

const jobsURLPattern = "/api/dustpan/v1/namespaces/{namespace}/jobs"

func TestStartJob(t *testing.T) {
	t.Parallel()

	starter := newFakeStarter(t)
	h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, nil)

	rec := post(t, h, testToken, goodBody, "Idempotency-Key", "key-1", "Dustpan-Channel", "console")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %s, want 201", rec.Code, rec.Body.String())
	}

	checkStartResponse(t, rec)

	if starter.calls() != 1 {
		t.Fatalf("starts = %d, want 1", starter.calls())
	}

	checkStartRequest(t, starter.requests[0])

	if actor := starter.actors[0]; actor.Principal.Subject != "ada" || !actor.Agent.IsZero() || actor.Mode != "" ||
		actor.ConfirmAuth != "" {
		t.Fatalf("actor = %+v, want ada acting alone", actor)
	}
}

func checkStartResponse(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	if got := rec.Header().Get("Location"); got != jobsURL+"/"+testJob {
		t.Errorf("Location = %q, want the job", got)
	}

	if got := rec.Header().Get("ETag"); got != `"v3"` {
		t.Errorf("ETag = %q, want the version of the job in quotes", got)
	}

	if rec.Header().Get("Idempotent-Replayed") != "" {
		t.Error("the first request is marked as a replay")
	}

	if !strings.Contains(rec.Body.String(), `"id":"`+testJob+`"`) || strings.Contains(rec.Body.String(), "hunter2") {
		t.Errorf("body = %s, want the job document", rec.Body.String())
	}
}

func checkStartLocation(t *testing.T, loc job.Location) {
	t.Helper()

	if loc.Repository != "acme/infra" || loc.Ref != "main" || loc.Directory != "net" {
		t.Fatalf("location = %+v, want the location of the body", loc)
	}
}

func checkStartRequest(t *testing.T, req job.StartRequest) {
	t.Helper()

	if req.Source != job.SourceAPI || req.Operation != job.OperationPlan || req.Executor != "" ||
		req.IdempotencyKey != "key-1" || req.Pool != "ci" || req.Reason != "check" ||
		req.Unit.String() != "opentofu:acme/net" || req.Unit.UnitID() != "" || req.BreakGlass != nil {
		t.Fatalf("request = %+v, want a plan of opentofu:acme/net with the source api and no unit ID", req)
	}

	checkStartLocation(t, req.Location)

	if req.Channel != audit.ChannelConsole {
		t.Errorf("channel = %q, want console", req.Channel)
	}
}

func TestStartJobReplay(t *testing.T) {
	t.Parallel()

	starter := newFakeStarter(t)
	starter.created = false
	h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, nil)

	rec := post(t, h, testToken, goodBody, "Idempotency-Key", "key-1")
	if rec.Code != http.StatusCreated || rec.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay = %d, replayed %q; want the job again marked as a replay", rec.Code,
			rec.Header().Get("Idempotent-Replayed"))
	}

	// With no key a start is never a replay.
	rec = post(t, h, testToken, goodBody)
	if rec.Header().Get("Idempotent-Replayed") != "" {
		t.Fatal("a start with no key is marked as a replay")
	}
}

// TestStartRefusesHostileBodies proves a body that is not valid fails before
// the service sees it. A client never picks the source kind, the executor,
// the steps or the profile of a job.
func TestStartRefusesHostileBodies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		body     string
		wantCode string
	}{
		{"empty", ``, "request.body-invalid"},
		{"not json", `plan please`, "request.body-invalid"},
		{"an array", `[]`, "request.body-invalid"},
		{"a second document", goodBody + goodBody, "request.body-invalid"},
		{"trailing text", goodBody + ` x`, "request.body-invalid"},
		{
			"a source kind",
			strings.Replace(goodBody, `"reason"`, `"source":"schedule","reason"`, 1),
			"request.body-invalid",
		},
		{
			"an executor",
			strings.Replace(goodBody, `"reason"`, `"executor":"write-back","reason"`, 1),
			"request.body-invalid",
		},
		{
			"steps",
			strings.Replace(goodBody, `"reason"`, `"steps":[{"args":["sh","-c","id"]}],"reason"`, 1),
			"request.body-invalid",
		},
		{
			"a profile",
			strings.Replace(goodBody, `"reason"`, `"profile":"prf-prod","reason"`, 1),
			"request.body-invalid",
		},
		{
			"a break-glass",
			strings.Replace(goodBody, `"reason"`, `"breakGlass":{"reason":"x"},"reason"`, 1),
			"request.body-invalid",
		},
		{
			"a unit ID",
			strings.Replace(goodBody, `"name":"net"`, `"name":"net","id":"unt-x"`, 1),
			"request.body-invalid",
		},
		{"no unit", `{"operation":"plan","pool":"ci"}`, "request.body-invalid"},
		{"a unit with no name", `{"unit":{"tool":"opentofu"},"operation":"plan"}`, "request.body-invalid"},
		{"a unit that is null", `{"unit":null,"operation":"plan"}`, "request.body-invalid"},
		{
			"a number for the pool",
			`{"unit":{"tool":"opentofu","name":"net"},"operation":"plan","pool":7}`,
			"request.body-invalid",
		},
		{"control in apply", strings.Replace(goodBody, `"plan"`, `"apply\n"`, 1), "job.invalid"},
		{"an unknown operation", strings.Replace(goodBody, `"plan"`, `"reboot"`, 1), "job.invalid"},
		{"no operation", `{"unit":{"tool":"opentofu","name":"net"}}`, "job.invalid"},
		{"an operation in capitals", strings.Replace(goodBody, `"plan"`, `"PLAN"`, 1), "job.invalid"},
		{"a tool with a slash", strings.Replace(goodBody, `"opentofu"`, `"open/tofu"`, 1), "job.invalid"},
		{"a tool with a colon", strings.Replace(goodBody, `"opentofu"`, `"a:b"`, 1), "job.invalid"},
		{"a unit name with a tab", strings.Replace(goodBody, `"net"`, `"a\tb"`, 1), "job.invalid"},
		{
			"a unit name with a right-to-left override",
			strings.Replace(goodBody, `"net"`, `"a\u202eb"`, 1),
			"job.invalid",
		},
		{"a unit name with a line break", strings.Replace(goodBody, `"net"`, `"a\nb"`, 1), "job.invalid"},
		{"a unit name with a NUL byte", strings.Replace(goodBody, `"net"`, `"a\u0000b"`, 1), "job.invalid"},
		{
			"a body over the limit",
			`{"unit":{"tool":"opentofu","name":"` + strings.Repeat("a", 70<<10) + `"}}`,
			"request.body-invalid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, nil)

			rec := post(t, h, testToken, tt.body)
			if rec.Code != http.StatusBadRequest ||
				!strings.Contains(rec.Body.String(), `"errorCode":"`+tt.wantCode+`"`) {
				t.Fatalf("status = %d %s, want 400 with %s", rec.Code, rec.Body.String(), tt.wantCode)
			}

			if starter.calls() != 0 {
				t.Fatalf("the service saw %d requests, want none", starter.calls())
			}
		})
	}
}

func TestStartRefusesABadKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		headers []string
	}{
		{"empty", []string{"Idempotency-Key", ""}},
		{"too long", []string{"Idempotency-Key", strings.Repeat("k", 256)}},
		{"a control character", []string{"Idempotency-Key", "a\tb"}},
		{"not ASCII", []string{"Idempotency-Key", "schlüssel"}},
		{"two keys", []string{"Idempotency-Key", "a", "Idempotency-Key", "b"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, nil)

			rec := post(t, h, testToken, goodBody, tt.headers...)
			if rec.Code != http.StatusBadRequest ||
				!strings.Contains(rec.Body.String(), `"errorCode":"request.idempotency-key-invalid"`) {
				t.Fatalf("status = %d %s, want 400 with the key code", rec.Code, rec.Body.String())
			}

			if starter.calls() != 0 {
				t.Fatalf("the service saw %d requests, want none", starter.calls())
			}
		})
	}
}

// TestStartRefusesAReservedKeyPrefix proves: a key with the prefix of the drift
// checks of the server, in any case, starts no job, and a key with the prefix
// inside or no prefix starts one.
func TestStartRefusesAReservedKeyPrefix(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		key  string
		want int
	}{
		{"lowercase prefix", "drift-unit-1-29000000", http.StatusBadRequest},
		{"mixed case prefix", "Drift-unit-1", http.StatusBadRequest},
		{"uppercase prefix", "DRIFT-x", http.StatusBadRequest},
		{"prefix inside", "my-drift-1", http.StatusCreated},
		{"plain key", "click-1", http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, nil)

			rec := post(t, h, testToken, goodBody, "Idempotency-Key", tc.key)
			if rec.Code != tc.want {
				t.Fatalf("start = %d %s, want %d", rec.Code, rec.Body.String(), tc.want)
			}

			wantCalls := 0
			if tc.want == http.StatusCreated {
				wantCalls = 1
			}

			if starter.calls() != wantCalls {
				t.Errorf("starts = %d, want %d", starter.calls(), wantCalls)
			}
		})
	}
}

// TestStartNeedsTheNamespace proves a caller who cannot read the namespace,
// and a namespace that does not exist, answer alike and reach no service.
func TestStartNeedsTheNamespace(t *testing.T) {
	t.Parallel()

	starter := newFakeStarter(t)
	h := newStartHandler(t, newAuthorizer(), newFakeJobs(), starter, nil)

	denied := post(t, h, testToken, goodBody)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/dustpan/v1/namespaces/absent/jobs", strings.NewReader(goodBody))
	req.Header.Set("Authorization", "token "+testToken)

	unknown := httptest.NewRecorder()
	h.ServeHTTP(unknown, req)

	if denied.Code != http.StatusNotFound || unknown.Code != http.StatusNotFound ||
		denied.Body.String() != unknown.Body.String() {
		t.Fatalf("denied = %d %s, unknown = %d %s; want the same 404", denied.Code, denied.Body.String(),
			unknown.Code, unknown.Body.String())
	}

	if starter.calls() != 0 {
		t.Fatalf("the service saw %d requests, want none", starter.calls())
	}
}

func TestStartPoolRequired(t *testing.T) {
	t.Parallel()
	starter := newFakeStarter(t)
	starter.err = fmt.Errorf("plan: %w", runner.ErrPoolRequired)
	entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, entries)
	rec := post(t, h, testToken, goodBody)
	checkErrorBody(t, rec.Body.String(), "runner.pool-required", "runner-pools")
	for _, field := range []string{`"purpose":"jobs"`, `"feature":"job-start"`} {
		if !strings.Contains(rec.Body.String(), field) {
			t.Errorf("body = %s, want %s", rec.Body.String(), field)
		}
	}
}

func TestStartMapsTheErrorsOfTheService(t *testing.T) {
	t.Parallel()

	tests := []struct {
		err      error
		status   int
		wantCode string
		wantText string
	}{
		{
			fmt.Errorf("%w: invalid pool name", job.ErrInvalid),
			http.StatusBadRequest,
			"job.invalid",
			"invalid pool name",
		},
		{
			fmt.Errorf("%w: plans only", job.ErrUnsupported),
			http.StatusUnprocessableEntity,
			"job.unsupported",
			"plans only",
		},
		{
			fmt.Errorf("%w: plans are off", job.ErrPolicyDenied),
			http.StatusForbidden,
			"job.policy-denied",
			"plans are off",
		},
		{fmt.Errorf("%w: no agents", job.ErrAgentDenied), http.StatusForbidden, "job.agent-denied", "no agents"},
		{
			fmt.Errorf(
				"policy: %w: the requirement default/collection/acme/prod names users or unit owners, and a job "+
					"enforces groups only; name groups instead",
				gate.ErrUnavailable,
			),
			http.StatusServiceUnavailable,
			"gate.unavailable",
			"default/collection/acme/prod names users",
		},
		{job.ErrFrozen, http.StatusConflict, "job.frozen", "freeze"},
		{job.ErrLimit, http.StatusTooManyRequests, "job.limit", "too many"},
		{
			&job.RefNotFoundError{Repository: "acme/infra", Ref: "gone"}, http.StatusUnprocessableEntity,
			"job.ref-not-found", "the connection finds no ref or commit",
		},
		{
			&job.SourceUnavailableError{After: 0}, http.StatusServiceUnavailable, "job.source-unavailable",
			"start the job again later",
		},
		{
			&job.SourceLimitError{After: time.Minute}, http.StatusTooManyRequests, "job.source-limit",
			"10 for a principal and 30 for a namespace",
		},
		{job.ErrKeyConflict, http.StatusUnprocessableEntity, "request.idempotency-key-reused", "key"},
		{
			&job.GateError{Gates: []job.EnforcedGate{
				{Scope: "unit/acme/opentofu/net", ID: "no-plans", Point: "state.write"},
			}},
			http.StatusForbidden, "job.gate-enforced", "no-plans at state.write",
		},
		{namespace.ErrFenced, http.StatusConflict, "namespace.fenced", ""},
		{fmt.Errorf("%w: unit and action", identity.ErrDenied), http.StatusForbidden, "", "forbidden"},
		{job.ErrNotFound, http.StatusNotFound, "", "not found"},
		{errDriver, http.StatusInternalServerError, "", "internal error"},
	}

	for _, tt := range tests {
		t.Run(tt.err.Error(), func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			starter.err = tt.err
			h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, nil)

			rec := post(t, h, testToken, goodBody)
			if rec.Code != tt.status {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body.String(), tt.status)
			}

			checkErrorBody(t, rec.Body.String(), tt.wantCode, tt.wantText)
		})
	}
}

// TestStartRefusalOfAFailedUnitReadHidesTheDriver proves that the refusal that
// the store gives for a failed read of the unit is a 400 with the code
// job.invalid, and that the body holds no text of the driver.
func TestStartRefusalOfAFailedUnitReadHidesTheDriver(t *testing.T) {
	t.Parallel()

	starter := newFakeStarter(t)
	starter.err = fmt.Errorf("job job-1: read the unit: %w: %w: %s",
		job.ErrInvalid, job.ErrUnitOutsideFence, errDriver.Error())
	h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, nil)

	rec := post(t, h, testToken, goodBody)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d %s, want 400", rec.Code, rec.Body.String())
	}

	for _, secret := range []string{"hunter2", "/var/lib/secret/path", "driver:"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("body = %s, want no driver text %q", rec.Body.String(), secret)
		}
	}
}

// TestStartAnswersAFailedUnitReadAsUnavailable proves that a failed read of the
// unit answers 503 with a fixed text, although the error also matches the
// refusal of a missing unit, and that a failed read of the gates stays a 403.
func TestStartAnswersAFailedUnitReadAsUnavailable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		status   int
		wantCode string
	}{
		{
			name: "a failed read of the unit",
			err: fmt.Errorf("create job: %w: %w: %w: %s",
				job.ErrInvalid, job.ErrUnitOutsideFence, job.ErrCheckUnavailable, errDriver.Error()),
			status: http.StatusServiceUnavailable, wantCode: "job.check-unavailable",
		},
		{
			name:   "a failed read of the gates",
			err:    fmt.Errorf("%w: %w", job.ErrGateEnforced, job.ErrCheckUnavailable),
			status: http.StatusForbidden, wantCode: "job.gate-enforced",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			starter.err = tt.err
			h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, nil)

			rec := post(t, h, testToken, goodBody)
			if rec.Code != tt.status || !strings.Contains(rec.Body.String(), `"errorCode":"`+tt.wantCode+`"`) {
				t.Fatalf("answer = %d %s, want %d with %s", rec.Code, rec.Body.String(), tt.status, tt.wantCode)
			}

			for _, secret := range []string{"hunter2", "/var/lib/secret/path", "driver:"} {
				if strings.Contains(rec.Body.String(), secret) {
					t.Fatalf("body = %s, want no driver text %q", rec.Body.String(), secret)
				}
			}
		})
	}
}

// TestStartPassesTheOperationAndTheRefusal proves that the route passes the
// operation of an apply and of a destroy to the service, and that a refusal of
// the service reaches the caller as 422 with the code job.unsupported.
func TestStartPassesTheOperationAndTheRefusal(t *testing.T) {
	t.Parallel()

	for _, op := range []job.Operation{job.OperationApply, job.OperationDestroy} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			starter.err = fmt.Errorf("%w: no runner runs the operation %s", job.ErrUnsupported, op)
			h := newStartHandler(
				t,
				newAuthorizer(append(readsNamespace(), "unit:run-"+string(op)+" opentofu:acme/net")...),
				newFakeJobs(),
				starter,
				nil,
			)

			body := strings.Replace(goodBody, `"operation":"plan"`, `"operation":"`+string(op)+`"`, 1)

			rec := post(t, h, testToken, body)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d %s, want 422", rec.Code, rec.Body.String())
			}

			checkErrorBody(t, rec.Body.String(), "job.unsupported", "no runner runs the operation "+string(op))

			if len(starter.requests) != 1 || starter.requests[0].Operation != op {
				t.Fatalf("the service saw %+v, want one request with the operation %s", starter.requests, op)
			}
		})
	}
}

func checkErrorBody(t *testing.T, body, wantCode, wantText string) {
	t.Helper()

	if wantCode != "" && !strings.Contains(body, `"errorCode":"`+wantCode+`"`) {
		t.Errorf("body = %s, want the code %s", body, wantCode)
	}

	if !strings.Contains(body, wantText) {
		t.Errorf("body = %s, want the text %q", body, wantText)
	}

	for _, leak := range []string{"hunter2", "/var/lib", "unit and action"} {
		if strings.Contains(body, leak) {
			t.Errorf("body = %s, leaks %q", body, leak)
		}
	}
}

// TestStartDeniedWritesTheAuditEntry proves every refusal of the start is in
// the audit log, with the subject and the unit, and that a request that is
// not a refusal writes no entry.
func TestStartDeniedWritesTheAuditEntry(t *testing.T) {
	t.Parallel()

	enforced := &job.GateError{Gates: []job.EnforcedGate{
		{Scope: "unit/acme/opentofu/net", ID: "no-plans", Point: "state.write"},
	}}

	tests := []struct {
		name       string
		err        error
		status     int
		wantReason string
	}{
		{
			"the start action", fmt.Errorf("%w: unit:run-plan on opentofu:acme/net", identity.ErrDenied),
			http.StatusForbidden, "denied by policy",
		},
		{
			"the action for a pool", fmt.Errorf("%w: namespace:manage-runners on acme", identity.ErrDenied),
			http.StatusForbidden, "denied by policy",
		},
		{
			"the action for a location", fmt.Errorf("%w: unit:define-steps on opentofu:acme/net", identity.ErrDenied),
			http.StatusForbidden, "denied by policy",
		},
		{
			"a connection of another namespace", fmt.Errorf("%w: the connection cannot be used", identity.ErrDenied),
			http.StatusForbidden, "denied by policy",
		},
		{
			"the policy", fmt.Errorf("%w: plans are off", job.ErrPolicyDenied), http.StatusForbidden,
			"policy denied the job",
		},
		{
			"the agent mode", fmt.Errorf("%w: no agents", job.ErrAgentDenied), http.StatusForbidden,
			"an agent cannot do this",
		},
		{"a freeze", job.ErrFrozen, http.StatusConflict, "a change freeze is active"},
		{
			"a start with no freeze store fails closed",
			fmt.Errorf("check freeze gate: %w", job.ErrNoFreezeStore),
			http.StatusInternalServerError, "the server cannot read the freezes",
		},
		{"the limit", job.ErrLimit, http.StatusTooManyRequests, "too many open jobs"},
		{"an enforced gate", enforced, http.StatusForbidden, "an enforced gate covers the unit: no-plans"},
		{
			"a gate that cannot be read", fmt.Errorf("%w: unreadable", job.ErrGateEnforced), http.StatusForbidden,
			"an enforced gate covers the unit",
		},
		{
			"the approval defaults need more than a job enforces",
			fmt.Errorf("policy: %w: the requirement default names users or unit owners", gate.ErrUnavailable),
			http.StatusServiceUnavailable, "the approval defaults need more than a job enforces",
		},
		{
			"no source", fmt.Errorf("start apply: %w", job.ErrNoSource), http.StatusUnprocessableEntity,
			"the server cannot give the code of the job to a runner",
		},
		{
			"no check of the resource claim", fmt.Errorf("start apply: %w", job.ErrNoResourceClaim),
			http.StatusUnprocessableEntity, "the server cannot check the claim on the resources of the job",
		},
		{
			"two missing parts", fmt.Errorf("start apply: %w; %w", job.ErrNoSource, job.ErrNoResourceClaim),
			http.StatusUnprocessableEntity,
			"the server cannot give the code of the job to a runner; " +
				"the server cannot check the claim on the resources of the job",
		},
		{
			"zero pools", fmt.Errorf("plan: %w", runner.ErrPoolRequired),
			http.StatusConflict, "runner.pool-required",
		},
		{
			"two pools", fmt.Errorf("%w: no default pool", job.ErrUnsupported),
			http.StatusUnprocessableEntity, "the server cannot start this job",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			starter.err = tt.err
			entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
			h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, entries)

			rec := post(t, h, testToken, goodBody)
			if rec.Code != tt.status {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body.String(), tt.status)
			}

			if len(entries.entries) != 1 {
				t.Fatalf("audit entries = %d, want 1", len(entries.entries))
			}

			e := entries.entries[0]
			if e.Subject != "ada" || e.Action != string(identity.ActionUnitRunPlan) ||
				e.Object != "opentofu:acme/net" ||
				e.Outcome != audit.OutcomeDenied ||
				!strings.HasPrefix(e.Reason, tt.wantReason+" on POST ") {
				t.Fatalf("entry = %+v, want a refusal for ada with the reason %q", e, tt.wantReason)
			}

			if strings.Contains(e.Reason, "hunter2") || strings.Contains(e.Reason, "unreadable") {
				t.Fatalf("reason %q holds the text of the error", e.Reason)
			}
		})
	}
}

// TestStartRecordsEachRefusedStart proves that a refused start writes the entry
// that the other routes write for the same refusal.
func TestStartRecordsEachRefusedStart(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "net")
	if err != nil {
		t.Fatal(err)
	}

	refusaltest.RunStart(t, unit, func(t *testing.T, err error) []audit.Entry {
		t.Helper()

		starter := newFakeStarter(t)
		starter.err = err
		entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}

		post(
			t,
			newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, entries),
			testToken,
			goodBody,
		)

		return entries.entries
	})
}

// failedGateReadError gives the handler both matches and the fixed public text.
type failedGateReadError struct{}

func (failedGateReadError) Error() string {
	return "an enforced gate covers the unit: the gates of the unit cannot be read, so the start is refused"
}

func (failedGateReadError) Unwrap() []error {
	return []error{job.ErrGateEnforced, job.ErrCheckUnavailable}
}

func TestStartGateReadFailure(t *testing.T) {
	t.Parallel()

	starter := newFakeStarter(t)
	starter.err = failedGateReadError{}
	entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, entries)

	rec := post(t, h, testToken, goodBody)
	want := `{"message":"` + starter.err.Error() + `",` +
		`"code":403,"errorCode":"job.gate-enforced"}` + "\n"

	if rec.Code != http.StatusForbidden || rec.Header().Get("Location") != "" || rec.Body.String() != want {
		t.Fatalf("response = %d %s", rec.Code, rec.Body.String())
	}

	if len(entries.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(entries.entries))
	}

	e := entries.entries[0]
	if e.Subject != "ada" || e.Namespace != "acme" || e.Action != string(identity.ActionUnitRunPlan) ||
		e.Object != "opentofu:acme/net" || e.Outcome != audit.OutcomeDenied ||
		e.Reason != "an enforced gate covers the unit on POST "+jobsURLPattern {
		t.Fatalf("unexpected refusal: %+v", e)
	}
}

// TestStartWritesNoDenialForOtherErrors proves a request that is not valid, a
// key that names another request, and a failure of the server write no
// denial entry.
func TestStartWritesNoDenialForOtherErrors(t *testing.T) {
	t.Parallel()

	for _, err := range []error{
		fmt.Errorf("%w: invalid pool name", job.ErrInvalid), job.ErrKeyConflict, namespace.ErrFenced, errDriver,
	} {
		starter := newFakeStarter(t)
		starter.err = err
		entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
		h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, entries)

		post(t, h, testToken, goodBody)

		if len(entries.entries) != 0 {
			t.Errorf("error %v wrote %d audit entries, want none", err, len(entries.entries))
		}
	}
}

// TestStartWritesNoSecondDenialForARecordedRefusal proves that a refusal whose
// denial entry the service already wrote keeps its answer and gets no second
// entry from the handler. Remove the check of the mark in refusal.Start and
// this test fails.
func TestStartWritesNoSecondDenialForARecordedRefusal(t *testing.T) {
	t.Parallel()

	starter := newFakeStarter(t)
	starter.err = &job.DenialRecordedError{Err: &job.FrozenError{Freeze: "frz-1"}}
	entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, entries)

	rec := post(t, h, testToken, goodBody)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d %s, want 409", rec.Code, rec.Body.String())
	}

	if len(entries.entries) != 0 {
		t.Fatalf("audit entries = %d, want none: the service wrote the denial", len(entries.entries))
	}
}

// TestStartWritesTheDenialOfTheExecutionSettings proves that a refusal of the execution
// settings gets its entry from the handler when the service could not write it, and no
// second entry when the service wrote it.
func TestStartWritesTheDenialOfTheExecutionSettings(t *testing.T) {
	t.Parallel()

	refused := &job.ExecutionRefusedError{
		Reason: job.ExecutionSourceMissing, Source: job.SourceProfile, Version: "", Detail: "the profile is gone",
	}

	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"not recorded": {fmt.Errorf("%w; the denial entry is not written: %w", refused, errDriver), 1},
		"recorded":     {&job.DenialRecordedError{Err: refused}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			starter.err = tc.err
			entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
			h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, entries)

			if rec := post(t, h, testToken, goodBody); rec.Code != http.StatusConflict {
				t.Fatalf("status = %d %s, want 409", rec.Code, rec.Body.String())
			}

			if len(entries.entries) != tc.want {
				t.Fatalf("audit entries = %d, want %d", len(entries.entries), tc.want)
			}

			if tc.want == 1 && !strings.HasPrefix(entries.entries[0].Reason, refused.AuditReason()) {
				t.Errorf("reason = %q, want %q", entries.entries[0].Reason, refused.AuditReason())
			}
		})
	}
}

// TestStartPassesThePoolAndTheLocation proves the handler hands the pool and
// the location of the body to the service as they are, and leaves them empty
// for a body that names neither. The service checks the extra actions.
func TestStartPassesThePoolAndTheLocation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		body         string
		wantPool     string
		wantLocation job.Location
	}{
		{"both", goodBody, "ci", job.Location{
			Connection: "", Repository: "acme/infra", Ref: "main", Directory: "net", Revision: "",
		}},
		{"neither", `{"unit":{"tool":"opentofu","name":"net"},"operation":"plan"}`, "", job.Location{
			Connection: "", Repository: "", Ref: "", Directory: "", Revision: "",
		}},
		{
			"a pool only", `{"unit":{"tool":"opentofu","name":"net"},"operation":"plan","pool":"ci"}`, "ci",
			job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""},
		},
		{
			"a location with a connection",
			`{"unit":{"tool":"opentofu","name":"net"},"operation":"plan",` +
				`"location":{"connection":"other-conn","repository":"acme/infra","ref":"main"}}`,
			"",
			job.Location{
				Connection: "other-conn", Repository: "acme/infra", Ref: "main", Directory: "", Revision: "",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, nil)

			if rec := post(t, h, testToken, tt.body); rec.Code != http.StatusCreated {
				t.Fatalf("status = %d %s, want 201", rec.Code, rec.Body.String())
			}

			got := starter.requests[0]
			if got.Pool != tt.wantPool || got.Location != tt.wantLocation {
				t.Fatalf("request pool %q, location %+v; want %q, %+v", got.Pool, got.Location, tt.wantPool,
					tt.wantLocation)
			}
		})
	}
}

// TestStartRefusesAJobOfAnotherNamespace proves the handler never answers a
// job of another namespace, whatever the service gives back.
func TestStartRefusesAJobOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	starter := newFakeStarter(t)
	starter.started.Spec.Unit = unitOf(t, "other", testUnit)
	h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, nil)

	rec := post(t, h, testToken, goodBody)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), testJob) {
		t.Fatalf("status = %d %s, want 500 with no job", rec.Code, rec.Body.String())
	}
}

// TestGetJobAnswersTheETag proves the read route answers the version of the
// job as its ETag.
func TestGetJobAnswersTheETag(t *testing.T) {
	t.Parallel()

	handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(runningJob(t, testJob)))
	rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

	if rec.Code != http.StatusOK || rec.Header().Get("ETag") != `"v3"` {
		t.Fatalf("status = %d, ETag = %q; want 200 and \"v3\"", rec.Code, rec.Header().Get("ETag"))
	}
}

var errStartActionRead = errors.New("read-canary")

func TestStartActionReadFailure(t *testing.T) {
	t.Parallel()
	starter := newFakeStarter(t)
	entries := newTestAudit()
	authz := newAuthorizer(startsPlan()...)
	authz.fail[planHold] = errStartActionRead
	h := newStartHandler(t, authz, newFakeJobs(), starter, entries)
	rec := post(t, h, testToken, goodBody)
	if rec.Code != http.StatusInternalServerError || starter.calls() != 0 || len(entries.entries) != 1 {
		t.Fatalf("status %d, starts %d, entries %d", rec.Code, starter.calls(), len(entries.entries))
	}
	e := entries.entries[0]
	if e.Namespace != "acme" || e.Subject != "ada" || e.Object != "opentofu:acme/net" || e.Action != "unit:run-plan" ||
		e.Outcome != audit.OutcomeDenied || e.Reason != "authorization failed on POST "+jobsURLPattern {
		t.Error("wrong authorization failure entry")
	}
	if strings.Contains(rec.Body.String(), "read-canary") || strings.Contains(fmt.Sprintf("%+v", e), "read-canary") {
		t.Error("read error reached the answer or audit")
	}
}
