package selfservicesvc_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/policy"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/selfservicesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

const requestBlueprintJSON = `{
	"schemaVersion": 1, "name": "postgres", "title": "Database", "tool": "opentofu", "exprVersion": "v1.17.8",
	"program": {"module": {"source": "registry.example.com/platform/database/aws", "version": "1.2.3"}},
	"unitName": "'databases/' + request.name",
	"inputs": [
		{"name": "size", "type": "integer", "maps": "size", "required": true},
		{"name": "region", "type": "string", "maps": "region", "default": "eu",
			"choice": {"values": ["eu", "us"]}}
	],
	"quotas": [{"kind": "units", "scope": "namespace", "max": 2},
		{"kind": "requests", "scope": "requester", "max": 5, "window": "1h"}],
	"delivery": {"homes": ["opendustpan"], "default": "opendustpan"}
}`

var (
	errPort     = errors.New("port unavailable")
	errNotAsked = errors.New("the service must not call this")
)

// requestPorts is each port of the request service. The embedded interfaces are
// nil, so a call that no test expects panics.
type requestPorts struct {
	selfservice.Store
	selfservice.BlueprintStore
	selfservice.Evaluator
	job.FreezeStore

	order      []string
	denied     []identity.Action
	asked      []authorization
	authErr    error
	poolErr    error
	groupErr   error
	nameErr    error
	submitErr  error
	compileErr error
	stringErr  error
	auditErr   error
	storeErr   error
	unitName   string
	freezes    []job.Freeze
	request    selfservice.Request
	revisions  map[int]selfservice.Revision
	version    selfservice.Version
	submitted  []selfservice.Submission
	entries    []audit.Entry
	listed     []selfservice.ListFilter
	fence      namespace.Fence
	now        time.Time
}

func (p *requestPorts) Get(_ context.Context, ref selfservice.RequestRef) (selfservice.Request, error) {
	if p.storeErr != nil {
		return selfservice.Request{}, p.storeErr
	}

	if p.request.ID == "" || p.request.Ref != ref {
		return selfservice.Request{}, fmt.Errorf("secret text of the store: %w", selfservice.ErrNotFound)
	}

	return p.request, nil
}

// GetByID ignores ns, as a store with a fault would.
func (p *requestPorts) GetByID(
	_ context.Context, _ namespace.Name, id selfservice.RequestID,
) (selfservice.Request, error) {
	if p.request.ID != id {
		return selfservice.Request{}, fmt.Errorf("request: %w", selfservice.ErrNotFound)
	}

	return p.request, nil
}

func (p *requestPorts) Revision(
	_ context.Context, _ selfservice.RequestID, n int,
) (selfservice.Revision, error) {
	rev, ok := p.revisions[n]
	if !ok {
		return selfservice.Revision{}, fmt.Errorf("revision: %w", selfservice.ErrNotFound)
	}

	return rev, nil
}

func (p *requestPorts) ListRequests(
	_ context.Context, f selfservice.ListFilter,
) ([]selfservice.Request, error) {
	p.listed = append(p.listed, f)

	return []selfservice.Request{p.request}, nil
}

func (p *requestPorts) Submit(
	_ context.Context, s *selfservice.Submission, fence namespace.Fence,
) (selfservice.Request, selfservice.Revision, error) {
	p.submitted = append(p.submitted, *s)
	if p.submitErr != nil {
		return selfservice.Request{}, selfservice.Revision{}, p.submitErr
	}

	for i := range s.Audit {
		if err := s.Audit[i].Validate(); err != nil {
			return selfservice.Request{}, selfservice.Revision{}, fmt.Errorf("validate the entry: %w", err)
		}
	}

	if fence != p.fence {
		return selfservice.Request{}, selfservice.Revision{}, namespace.ErrFenced
	}

	req, rev := s.Request, s.Revision
	req.ID, req.Last, rev.Number = "req-1", p.request.Last+1, p.request.Last+1

	return req, rev, nil
}

// Version ignores ref, as a store with a fault would.
func (p *requestPorts) Version(
	_ context.Context, _ selfservice.BlueprintRef, n int,
) (selfservice.Version, error) {
	p.order = append(p.order, "version")
	if n != p.version.Number {
		return selfservice.Version{}, fmt.Errorf("version: %w", selfservice.ErrNotFound)
	}

	return p.version, nil
}

func (p *requestPorts) Compile(string, selfservice.ResultKind) error { return p.compileErr }

// Bool fails: a rule in an expression never decides a submit.
func (*requestPorts) Bool(context.Context, string, *selfservice.Env) (bool, error) {
	return true, errNotAsked
}

func (p *requestPorts) String(_ context.Context, _ string, env *selfservice.Env) (string, error) {
	if p.stringErr != nil {
		return "", p.stringErr
	}

	if p.unitName != "" {
		return p.unitName, nil
	}

	return "databases/" + env.Request.Name, nil
}

func (p *requestPorts) ListFreezes(
	context.Context, namespace.Name, time.Time, job.FreezePage,
) ([]job.Freeze, error) {
	return p.freezes, nil
}

func (p *requestPorts) RequireJobPool(context.Context, namespace.Name) error {
	p.order = append(p.order, "pool")

	return p.poolErr
}

func (p *requestPorts) GroupNames(context.Context, string) ([]string, error) {
	return []string{"developers"}, p.groupErr
}

func (p *requestPorts) CheckNew(context.Context, string, namespace.Name, string) error {
	return p.nameErr
}

func (p *requestPorts) Authorize(
	_ context.Context, who identity.Principal, action identity.Action, object selfservice.Object,
) error {
	p.order = append(p.order, "authorize")
	p.asked = append(p.asked, authorization{principal: who, action: action, object: object})

	if p.authErr != nil {
		return p.authErr
	}

	if slices.Contains(p.denied, action) {
		return fmt.Errorf("%w: secret object %s", identity.ErrDenied, object.Unit)
	}

	return nil
}

func (p *requestPorts) Now() time.Time { return p.now }

func (p *requestPorts) Fence(context.Context, namespace.Name) (namespace.Fence, error) {
	return p.fence, nil
}

func (p *requestPorts) Append(
	ctx context.Context, _ namespace.Fence, e audit.Entry,
) (audit.Entry, error) {
	if err := errors.Join(ctx.Err(), e.Validate(), p.auditErr); err != nil {
		return audit.Entry{}, err
	}

	p.entries = append(p.entries, e)

	return e, nil
}

// evaluatorPort gives the evaluator its own Version, because the blueprint store
// has a method of that name too.
type evaluatorPort struct {
	*requestPorts

	version string
}

func (e evaluatorPort) Version() string { return e.version }

func newRequestPorts(t *testing.T) *requestPorts {
	t.Helper()

	var p requestPorts

	p.now = time.Unix(1_790_000_000, 0).UTC()
	p.fence = namespace.Fence{Namespace: "payments", FailoverVersion: 7}
	p.version = selfservice.Version{
		PublishedAt: p.now, Blueprint: requestBlueprint(t, requestBlueprintJSON), Namespace: "payments",
		PublishedBy: "platform", Number: 1, DraftVersion: 1, Retired: false,
	}
	p.revisions = map[int]selfservice.Revision{}

	return &p
}

func requestBlueprint(t *testing.T, text string) selfservice.Blueprint {
	t.Helper()

	var b selfservice.Blueprint
	if err := json.Unmarshal([]byte(text), &b); err != nil {
		t.Fatal(err)
	}

	if err := b.Validate(); err != nil {
		t.Fatalf("the blueprint of the test is not valid: %v", err)
	}

	return b
}

func (p *requestPorts) config() selfservicesvc.RequestsConfig {
	return selfservicesvc.RequestsConfig{
		Store: p, Blueprints: p, Authorizer: p, Evaluator: evaluatorPort{requestPorts: p, version: "v1.17.8"},
		Freezes: p, Pools: p, Groups: p, UnitNames: p, Clock: p, Audit: p, Fences: p,
	}
}

func document(size string) selfservice.Document {
	return selfservice.Document{
		Blueprint: selfservice.BlueprintPin{Name: "postgres", Version: 1}, Ensure: "", Home: nil,
		Inputs: map[string]json.RawMessage{"size": json.RawMessage(size)}, Name: "orders-db",
		Namespace: "payments", SchemaVersion: 1,
	}
}

func person() job.Actor {
	var a job.Actor

	a.Principal.Subject, a.Principal.TokenID, a.Principal.Kind = "alice", "token-1", identity.KindPerson

	return a
}

func (p *requestPorts) service(t *testing.T) *selfservicesvc.Requests {
	t.Helper()

	svc, err := selfservicesvc.NewRequests(p.config())
	if err != nil {
		t.Fatal(err)
	}

	return svc
}

func (p *requestPorts) runSubmit(
	t *testing.T, a job.Actor, req selfservice.SubmitRequest,
) (selfservice.SubmitResult, error) {
	t.Helper()

	return p.service(t).Submit(t.Context(), a, req)
}

func submitOf(d selfservice.Document) selfservice.SubmitRequest {
	return selfservice.SubmitRequest{BreakGlass: nil, Document: d, Reason: ""}
}

// withApplied makes a stored request whose revision 1 is applied.
func (p *requestPorts) withApplied(t *testing.T) {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "payments", "databases/orders-db")
	if err != nil {
		t.Fatal(err)
	}

	d := document("2")
	p.request.ID, p.request.Ref, p.request.Unit = "req-1", d.Ref(), unit.WithUnitID("unt-1")
	p.request.UnitName, p.request.Home.Kind = "databases/orders-db", selfservice.HomeOpenDustpan
	p.request.Ensure, p.request.Last, p.request.Applied, p.request.Version = selfservice.EnsurePresent, 1, 1, 3
	p.request.QuotaKeys = []quota.Key{{
		Namespace: "payments", Blueprint: "postgres", Kind: quota.KindUnits, Scope: "namespace",
	}}

	var rev selfservice.Revision

	rev.Request, rev.Number, rev.State, rev.Document = "req-1", 1, selfservice.StateApplied, d
	rev.BlueprintVersion = 1
	p.revisions[1] = rev
}

func codesOf(t *testing.T, err error) []string {
	t.Helper()

	check, ok := errors.AsType[*selfservice.CheckError](err)
	if !ok {
		t.Fatalf("error = %v, want a CheckError", err)
	}

	codes := make([]string, 0, len(check.Failures))
	for i := range check.Failures {
		codes = append(codes, string(check.Failures[i].Code))
	}

	return codes
}

// TestRequestsSubmit proves what a valid first submit stores.
func TestRequestsSubmit(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)

	req := submitOf(document("3"))
	req.Reason = "new database of the orders team"

	got, err := p.runSubmit(t, person(), req)
	if err != nil {
		t.Fatal(err)
	}

	if got.Unchanged || got.Request.ID != "req-1" || got.Revision.Number != 1 || len(p.submitted) != 1 {
		t.Fatalf("Submit() = %+v, %d writes", got, len(p.submitted))
	}

	s := p.submitted[0]
	checkCreate(t, p, &s)
	checkCreateQuota(t, &s)

	if len(s.Audit) != 1 || len(p.entries) != 0 {
		t.Fatalf("entries = %d in the write, %d outside of it", len(s.Audit), len(p.entries))
	}

	checkCreateEntry(t, &s.Audit[0], req.Reason)
}

func checkCreateEntry(t *testing.T, e *audit.Entry, reason string) {
	t.Helper()

	if e.Action != string(selfservice.ActionSelfServiceRequest) || e.Object != "payments/postgres" ||
		e.Subject != "alice" || e.Kind != audit.KindChange || e.Reason != reason {
		t.Fatalf("audit entry = %+v", e)
	}

	if changes := audit.EncodeChanges(e.Changes); !strings.Contains(changes, `"key":"changed-inputs","new":"size"`) {
		t.Fatalf("changes = %s", changes)
	}
}

func checkCreate(t *testing.T, p *requestPorts, s *selfservice.Submission) {
	t.Helper()

	if s.Request.UnitName != "databases/orders-db" || s.Request.Home.Kind != selfservice.HomeOpenDustpan {
		t.Fatalf("request = %+v", s.Request)
	}

	rev := &s.Revision
	if rev.Operation != selfservice.OperationCreate || rev.State != selfservice.StateAccepted ||
		rev.SubmittedBy != "alice" || rev.Decision.Effect != policy.EffectAllow || !rev.Deadline.After(p.now) {
		t.Fatalf("revision = %+v", rev)
	}
}

func checkCreateQuota(t *testing.T, s *selfservice.Submission) {
	t.Helper()

	r := s.Quota.Reservation
	if r == nil || !strings.HasPrefix(string(r.ID), "res-") || !r.EndsAt.Equal(s.Revision.Deadline) ||
		!slices.Equal(r.Keys, s.Request.QuotaKeys) {
		t.Fatalf("reservation = %+v", r)
	}

	if len(s.Quota.Units) != 1 || s.Quota.Units[0].Max != 2 ||
		len(s.Quota.Requests) != 1 || s.Quota.Requests[0].Window != time.Hour {
		t.Fatalf("quota write = %+v", s.Quota)
	}
}

// TestRequestsSubmitTwoReservations proves that two creates never share the ID of
// a reservation.
func TestRequestsSubmitTwoReservations(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	for range 2 {
		if _, err := p.runSubmit(t, person(), submitOf(document("3"))); err != nil {
			t.Fatal(err)
		}
	}

	if a, b := p.submitted[0].Quota.Reservation.ID, p.submitted[1].Quota.Reservation.ID; a == b {
		t.Fatalf("two creates have the reservation %s", a)
	}
}

// TestRequestsSubmitLater proves the operation, the action and the object of a
// submit to a request that has an applied revision.
func TestRequestsSubmitLater(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		size      string
		ensure    selfservice.Ensure
		action    identity.Action
		op        selfservice.Operation
		unchanged bool
	}{
		{"other answer", "3", "", selfservice.ActionUnitEditInputs, selfservice.OperationUpdate, false},
		{"same answers", "2", "", selfservice.ActionUnitEditInputs, "", true},
		{
			"destroy", "2", selfservice.EnsureAbsent, selfservice.ActionUnitRequestDestroy,
			selfservice.OperationDestroy, false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newRequestPorts(t)
			p.withApplied(t)

			d := document(tc.size)
			d.Ensure = tc.ensure

			got, err := p.runSubmit(t, person(), submitOf(d))
			if err != nil {
				t.Fatal(err)
			}

			if len(p.asked) != 1 || p.asked[0].action != tc.action || p.asked[0].object.Unit != p.request.Unit {
				t.Fatalf("asked %+v, want %s on the unit", p.asked, tc.action)
			}

			if got.Unchanged != tc.unchanged || (len(p.submitted) == 0) != tc.unchanged {
				t.Fatalf("unchanged = %v with %d writes", got.Unchanged, len(p.submitted))
			}

			if !tc.unchanged {
				checkLater(t, p, tc.op)
			}
		})
	}
}

// checkLater proves that a later submit keeps the quota keys of the request and
// reserves nothing.
func checkLater(t *testing.T, p *requestPorts, op selfservice.Operation) {
	t.Helper()

	s := p.submitted[0]
	if s.Quota.Reservation != nil || len(s.Quota.Units) != 0 ||
		!slices.Equal(s.Request.QuotaKeys, p.request.QuotaKeys) {
		t.Fatalf("quota write = %+v, keys %v", s.Quota, s.Request.QuotaKeys)
	}

	if s.Revision.Operation != op || s.Request.Version != p.request.Version ||
		s.Audit[0].Object != p.request.Unit.String() {
		t.Fatalf("submission = %+v", s)
	}
}

// refusal is one submit that the service refuses.
type refusal struct {
	name    string
	change  func(p *requestPorts, a *job.Actor, req *selfservice.SubmitRequest)
	want    error
	outcome audit.Outcome
}

// checkRefusal proves that the submit stores nothing and leaves the entry of its
// outcome. An empty outcome wants no entry.
func checkRefusal(t *testing.T, tc refusal) error {
	t.Helper()

	p, a, req := newRequestPorts(t), person(), submitOf(document("3"))
	tc.change(p, &a, &req)

	_, err := p.runSubmit(t, a, req)
	if !errors.Is(err, tc.want) {
		t.Fatalf("Submit() = %v, want %v", err, tc.want)
	}

	if len(p.submitted) != 0 {
		t.Fatalf("a refused submit wrote %+v", p.submitted)
	}

	if tc.outcome == "" {
		if len(p.entries) != 0 {
			t.Fatalf("entries = %+v, want none", p.entries)
		}

		return err
	}

	if len(p.entries) != 1 || p.entries[0].Outcome != tc.outcome || p.entries[0].Subject != "alice" {
		t.Fatalf("entries = %+v, want one with the outcome %s", p.entries, tc.outcome)
	}

	return err
}

// TestRequestsSubmitRefuses is the table of hostile submits of the service.
func TestRequestsSubmitRefuses(t *testing.T) {
	t.Parallel()

	for _, tc := range []refusal{
		{"document with another schema version", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.Document.SchemaVersion = 2
		}, selfservice.ErrSchemaVersion, ""},
		{"name with a path", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.Document.Name = "../orders"
		}, selfservice.ErrInvalid, ""},
		{"reason with a line break", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.Reason = "ok\nlevel=error"
		}, selfservice.ErrInvalid, ""},
		{"break-glass with no reason", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.BreakGlass = &job.BreakGlass{Reason: "", Freeze: ""}
		}, selfservice.ErrInvalid, ""},
		{"break-glass with a line break", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.BreakGlass = &job.BreakGlass{Reason: "a\nb", Freeze: ""}
		}, selfservice.ErrInvalid, ""},
		{"break-glass of an agent", func(_ *requestPorts, a *job.Actor, r *selfservice.SubmitRequest) {
			a.Agent, r.BreakGlass = "agent-1", &job.BreakGlass{Reason: "outage", Freeze: ""}
		}, job.ErrAgentDenied, ""},
		{"job token", func(_ *requestPorts, a *job.Actor, _ *selfservice.SubmitRequest) {
			a.Principal.JobID = "job-1"
		}, identity.ErrDenied, ""},
		{"no action", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.denied = []identity.Action{selfservice.ActionSelfServiceRequest}
		}, identity.ErrDenied, audit.OutcomeDenied},
		{"no action for the break-glass", func(p *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			p.denied, r.BreakGlass = []identity.Action{job.ActionNamespaceBreakFreeze}, &job.BreakGlass{Reason: "outage", Freeze: ""}
		}, identity.ErrDenied, audit.OutcomeDenied},
		{"authorizer that fails", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.authErr = errPort
		}, errPort, audit.OutcomeFailure},
		{"store that fails", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.storeErr = errPort
		}, errPort, audit.OutcomeFailure},
		{"destroy of a request that never existed", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.Document.Ensure = selfservice.EnsureAbsent
		}, selfservice.ErrInvalid, audit.OutcomeFailure},
		{"revision in flight", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.request.ID, p.request.Last = "req-1", 1
			p.request.Ref = selfservice.RequestRef{Namespace: "payments", Blueprint: "postgres", Name: "orders-db"}

			var rev selfservice.Revision

			rev.Number, rev.State = 1, selfservice.StateRunning
			p.revisions[1] = rev
		}, selfservice.ErrInFlight, audit.OutcomeDenied},
		{"unknown blueprint version", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.Document.Blueprint.Version = 9
		}, selfservice.ErrNotFound, audit.OutcomeFailure},
		{"blueprint of another namespace", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.version.Namespace = "other"
		}, selfservice.ErrNotFound, audit.OutcomeFailure},
		{"active freeze", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.freezes = []job.Freeze{freezeAt(p.now)}
		}, job.ErrFrozen, audit.OutcomeDenied},
		{"break-glass with no active freeze", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.BreakGlass = &job.BreakGlass{Reason: "outage", Freeze: "frz-9"}
		}, selfservice.ErrInvalid, audit.OutcomeFailure},
		{"groups that fail", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.groupErr = errPort
		}, errPort, audit.OutcomeFailure},
		{"unit names that fail", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.nameErr = errPort
		}, errPort, audit.OutcomeFailure},
		{"home that the blueprint does not allow", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.Document.Home = gitHome("platform/live", "")
		}, selfservice.ErrInvalid, audit.OutcomeFailure},
		{"fence of another namespace", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.fence.Namespace = "other"
		}, namespace.ErrFenced, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if err := checkRefusal(t, tc); strings.Contains(err.Error(), "secret") {
				t.Fatalf("the error %q tells what the caller cannot read", err)
			}
		})
	}
}

func freezeAt(at time.Time) job.Freeze {
	return job.Freeze{
		ID: "frz-1", Namespace: "payments", Reason: "year end", StartsAt: at.Add(-time.Hour), EndsAt: time.Time{},
		CreatedBy: "platform", EndedBy: "",
	}
}

func gitHome(repository string, delivery job.Delivery) *selfservice.Home {
	return &selfservice.Home{
		Kind: selfservice.HomeGit, Connection: "", Repository: repository, Ref: "main", Delivery: delivery,
	}
}

// TestRequestsSubmitChecks proves the code of each failed check. Each one stores
// nothing.
func TestRequestsSubmitChecks(t *testing.T) {
	t.Parallel()

	replace := func(old, with string) func(*requestPorts) {
		return func(p *requestPorts) {
			text := strings.Replace(requestBlueprintJSON, old, with, 1)
			if err := json.Unmarshal([]byte(text), &p.version.Blueprint); err != nil {
				panic(err)
			}
		}
	}

	for _, tc := range []struct {
		name   string
		ports  func(p *requestPorts)
		inputs map[string]json.RawMessage
		code   selfservice.FailureCode
	}{
		{"unknown input", nil, map[string]json.RawMessage{"size": []byte("3"), "x": []byte("1")}, "unknown-input"},
		{"no answer", nil, map[string]json.RawMessage{}, "required"},
		{"wrong type", nil, map[string]json.RawMessage{"size": []byte(`"big"`)}, "type"},
		{
			"value outside the choice", nil,
			map[string]json.RawMessage{"size": []byte("3"), "region": []byte(`"mars"`)},
			"choice",
		},
		{"retired version", func(p *requestPorts) { p.version.Retired = true }, nil, "retired"},
		{"unit name that the tool refuses", func(p *requestPorts) {
			p.nameErr = fmt.Errorf("name: %w", selfservice.ErrUnitName)
		}, nil, "unit-name"},
		{"unit name with a control character", func(p *requestPorts) { p.unitName = "a\nb" }, nil, "unit-name"},
		{"unit name that fails", func(p *requestPorts) { p.stringErr = errPort }, nil, "rule-failed"},
		{"expression version", func(p *requestPorts) {
			p.version.Blueprint.ExprVersion, p.compileErr = "v1.16.0", errPort
		}, nil, "expr-version"},
		{"quota", func(p *requestPorts) {
			p.submitErr = &quota.ExceededError{Exceeded: []quota.Exceeded{{
				Key: quota.Key{Namespace: "payments", Blueprint: "postgres", Kind: quota.KindUnits, Scope: "namespace"},
				Max: 2, Used: 2,
			}}}
		}, nil, "quota"},
		{
			"validation rule",
			replace(`"required": true`, `"required": true, "validate": [{"rule": "value < 9", "message": "Too large."}]`),
			nil, "rule-unsupported",
		},
		{
			"policy rule", replace(`"quotas"`, `"policy": [{"when": "true", "effect": "deny"}], "quotas"`),
			nil, "rule-unsupported",
		},
		{
			"quota expression",
			replace(`"quotas": [`, `"quotas": [{"kind": "expr", "rule": "usage['units'] < 2", "message": "Limit."},`),
			nil, "rule-unsupported",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newRequestPorts(t)
			if tc.ports != nil {
				tc.ports(p)
			}

			d := document("3")
			if tc.inputs != nil {
				d.Inputs = tc.inputs
			}

			checkFailedCheck(t, p, d, string(tc.code))
		})
	}
}

func checkFailedCheck(t *testing.T, p *requestPorts, d selfservice.Document, code string) {
	t.Helper()

	_, err := p.runSubmit(t, person(), submitOf(d))
	if codes := codesOf(t, err); !slices.Equal(codes, []string{code}) {
		t.Fatalf("codes = %v, want %s", codes, code)
	}

	if p.submitErr == nil && len(p.submitted) != 0 {
		t.Fatal("a failed check wrote the request")
	}

	if len(p.entries) != 1 || p.entries[0].Outcome != audit.OutcomeDenied ||
		p.entries[0].Reason != "failed checks: "+code {
		t.Fatalf("entries = %+v", p.entries)
	}
}

// TestRequestsSubmitRefusesASourceChoice proves that a choice from the outputs of
// other units fails closed. The answer is not checked against anything.
func TestRequestsSubmitRefusesASourceChoice(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.version.Blueprint.Inputs[1].Choice = &selfservice.Choice{Source: new(selfservice.Source), Values: nil}

	_, err := p.runSubmit(t, person(), submitOf(document("3")))
	if codes := codesOf(t, err); !slices.Contains(codes, string(selfservice.FailureRuleUnsupported)) {
		t.Fatalf("codes = %v, want %s", codes, selfservice.FailureRuleUnsupported)
	}
}

// TestRequestsSubmitRetired proves that a request keeps the retired version that
// its applied revision pins.
func TestRequestsSubmitRetired(t *testing.T) {
	t.Parallel()

	for _, ensure := range []selfservice.Ensure{selfservice.EnsurePresent, selfservice.EnsureAbsent} {
		p := newRequestPorts(t)
		p.withApplied(t)
		p.version.Retired = true

		d := document("3")
		d.Ensure = ensure

		if _, err := p.runSubmit(t, person(), submitOf(d)); err != nil {
			t.Fatalf("Submit(%s) with the pinned version = %v", ensure, err)
		}
	}
}

// TestRequestsSubmitBreakGlass proves that a break-glass passes a freeze, with the
// action on the namespace and an entry of the kind override.
func TestRequestsSubmitBreakGlass(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.freezes = []job.Freeze{freezeAt(p.now)}

	req := submitOf(document("3"))
	req.BreakGlass = &job.BreakGlass{Reason: "outage of the orders", Freeze: "frz-other"}

	if _, err := p.runSubmit(t, person(), req); err != nil {
		t.Fatal(err)
	}

	if len(p.asked) != 2 || p.asked[1].action != job.ActionNamespaceBreakFreeze ||
		p.asked[1].object.Kind != selfservice.ObjectNamespace {
		t.Fatalf("asked %+v", p.asked)
	}

	s := p.submitted[0]
	if s.Revision.BreakGlass == nil || s.Revision.BreakGlass.Freeze != "frz-1" ||
		s.Audit[0].Kind != audit.KindOverride ||
		s.Audit[0].Reason != "outage of the orders" {
		t.Fatalf("submission = %+v", s)
	}
}

// TestRequestsSubmitGitHome proves the limits of a home in git.
func TestRequestsSubmitGitHome(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		home       *selfservice.Home
		git        *selfservice.GitDelivery
		wantRefuse bool
	}{
		{"listed repository", gitHome("platform/live", ""), &selfservice.GitDelivery{
			Repositories: []string{"platform/live"}, Deliveries: nil,
		}, false},
		{"other repository", gitHome("platform/secrets", ""), &selfservice.GitDelivery{
			Repositories: []string{"platform/live"}, Deliveries: nil,
		}, true},
		{"direct push that is not listed", gitHome("platform/live", job.DeliveryDirectPush), nil, true},
		{"default home with no repository", nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newRequestPorts(t)
			delivery := &p.version.Blueprint.Delivery
			delivery.Homes = []selfservice.HomeKind{selfservice.HomeOpenDustpan, selfservice.HomeGit}
			delivery.Git = tc.git

			if tc.home == nil {
				delivery.Default = selfservice.HomeGit
			}

			d := document("3")
			d.Home = tc.home

			_, err := p.runSubmit(t, person(), submitOf(d))

			switch {
			case tc.wantRefuse && (!errors.Is(err, selfservice.ErrInvalid) || len(p.submitted) != 0):
				t.Fatalf("Submit() = %v with %d writes, want ErrInvalid", err, len(p.submitted))
			case tc.wantRefuse:
			case err != nil || p.submitted[0].Request.Home.Delivery != job.DeliveryReviewRequest:
				t.Fatalf("Submit() = %v, %+v", err, p.submitted)
			default:
			}
		})
	}
}

// TestRequestsSubmitDenialIsNoOracle proves that a caller with no action gets one
// text for a request that exists and for one that does not.
func TestRequestsSubmitDenialIsNoOracle(t *testing.T) {
	t.Parallel()

	texts := map[string]bool{}

	for _, stored := range []bool{false, true} {
		for _, ensure := range []selfservice.Ensure{selfservice.EnsurePresent, selfservice.EnsureAbsent} {
			p := newRequestPorts(t)
			if stored {
				p.withApplied(t)
			}

			p.denied = []identity.Action{
				selfservice.ActionSelfServiceRequest, selfservice.ActionUnitEditInputs,
				selfservice.ActionUnitRequestDestroy,
			}
			p.poolErr = runner.ErrPoolRequired

			d := document("3")
			d.Ensure = ensure

			_, err := p.runSubmit(t, person(), submitOf(d))
			if !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("Submit(stored %v, %s) = %v, want ErrDenied", stored, ensure, err)
			}

			texts[err.Error()] = true
		}
	}

	if len(texts) != 1 {
		t.Fatalf("the denials have %d texts: %v", len(texts), texts)
	}
}

// TestRequestsSubmitDeniesAnUnknownObject proves that a submit whose action has no
// object is a denial: an applied request with no unit is a fault of the data.
func TestRequestsSubmitDeniesAnUnknownObject(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.withApplied(t)
	p.request.Unit = identity.Object{}

	_, err := p.runSubmit(t, person(), submitOf(document("3")))
	if !errors.Is(err, identity.ErrDenied) || len(p.asked) != 0 || len(p.submitted) != 0 {
		t.Fatalf("Submit() = %v after %+v with %d writes, want ErrDenied", err, p.asked, len(p.submitted))
	}
}

// TestRequestRefusedWithoutRunnerPool proves that the check of the pool comes
// after the check of the action and before each other check, and stores nothing.
func TestRequestRefusedWithoutRunnerPool(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.poolErr = fmt.Errorf("namespace payments: %w", runner.ErrPoolRequired)

	_, err := p.runSubmit(t, person(), submitOf(document("3")))
	if !errors.Is(err, runner.ErrPoolRequired) || len(p.submitted) != 0 {
		t.Fatalf("Submit() = %v with %d writes, want ErrPoolRequired", err, len(p.submitted))
	}

	if want := []string{"authorize", "pool"}; !slices.Equal(p.order, want) {
		t.Fatalf("order = %v, want %v", p.order, want)
	}

	if len(p.entries) != 1 || p.entries[0].Reason != "runner.pool-required" {
		t.Fatalf("entries = %+v", p.entries)
	}
}

// TestRequestsSubmitJoinsTheAuditError proves that a refusal whose entry fails
// gives both errors.
func TestRequestsSubmitJoinsTheAuditError(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.poolErr, p.auditErr = runner.ErrPoolRequired, errPort

	_, err := p.runSubmit(t, person(), submitOf(document("3")))
	if !errors.Is(err, runner.ErrPoolRequired) || !errors.Is(err, errPort) {
		t.Fatalf("Submit() = %v, want both errors", err)
	}
}

// TestRequestsGet proves the object of a read, before and after the unit exists.
func TestRequestsGet(t *testing.T) {
	t.Parallel()

	for _, withUnit := range []bool{true, false} {
		p := newRequestPorts(t)
		p.withApplied(t)

		want := selfservice.ObjectUnit
		if !withUnit {
			p.request.Unit, want = identity.Object{}, selfservice.ObjectNamespace
		}

		req, rev, err := p.service(t).Get(t.Context(), person(), "payments", "req-1")
		if err != nil || req.ID != "req-1" || rev.Number != 1 {
			t.Fatalf("Get() = %+v, %+v, %v", req, rev, err)
		}

		if len(p.asked) != 1 || p.asked[0].action != selfservice.ActionSelfServiceRead ||
			p.asked[0].object.Kind != want || p.asked[0].object.Unit != p.request.Unit {
			t.Fatalf("asked %+v, want a read on the %s", p.asked, want)
		}
	}
}

// TestRequestsGetRefuses proves that a caller learns nothing about a request that
// it cannot read.
func TestRequestsGetRefuses(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		ns     namespace.Name
		id     selfservice.RequestID
		denied []identity.Action
		want   error
	}{
		{"unknown request", "payments", "req-2", nil, selfservice.ErrNotFound},
		{"request of another namespace", "other", "req-1", nil, selfservice.ErrNotFound},
		{
			"no action", "payments", "req-1",
			[]identity.Action{selfservice.ActionSelfServiceRead},
			selfservice.ErrNotFound,
		},
		{"no namespace", "", "req-1", nil, selfservice.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newRequestPorts(t)
			p.withApplied(t)
			p.fence.Namespace, p.denied = tc.ns, tc.denied

			req, rev, err := p.service(t).Get(t.Context(), person(), tc.ns, tc.id)
			if !errors.Is(err, tc.want) || errors.Is(err, identity.ErrDenied) {
				t.Fatalf("Get() = %v, want %v", err, tc.want)
			}

			if req.ID != "" || rev.Number != 0 {
				t.Fatalf("a refused read gave %+v, %+v", req, rev)
			}
		})
	}
}

// TestRequestsList proves that a list needs a namespace and the action on it.
func TestRequestsList(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.withApplied(t)

	svc := p.service(t)

	var f selfservice.ListFilter

	_, err := svc.List(t.Context(), person(), f)
	if !errors.Is(err, selfservice.ErrInvalid) || len(p.listed) != 0 {
		t.Fatalf("List(no namespace) = %v with %d reads, want ErrInvalid", err, len(p.listed))
	}

	f.Namespace = "payments"

	got, err := svc.List(t.Context(), person(), f)
	if err != nil || len(got) != 1 {
		t.Fatalf("List() = %+v, %v", got, err)
	}

	p.denied = []identity.Action{selfservice.ActionSelfServiceRead}
	if _, err = svc.List(t.Context(), person(), f); !errors.Is(err, selfservice.ErrNotFound) || len(p.listed) != 1 {
		t.Fatalf("List(no action) = %v with %d reads, want ErrNotFound", err, len(p.listed))
	}

	if len(p.entries) != 1 || p.entries[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries = %+v, want the denial", p.entries)
	}
}

// TestNewRequestsRequiresDependencies proves that the service has each port.
func TestNewRequestsRequiresDependencies(t *testing.T) {
	t.Parallel()

	for name, remove := range map[string]func(c *selfservicesvc.RequestsConfig){
		"store":           func(c *selfservicesvc.RequestsConfig) { c.Store = nil },
		"blueprint store": func(c *selfservicesvc.RequestsConfig) { c.Blueprints = nil },
		"authorizer":      func(c *selfservicesvc.RequestsConfig) { c.Authorizer = nil },
		"evaluator":       func(c *selfservicesvc.RequestsConfig) { c.Evaluator = nil },
		"freeze store":    func(c *selfservicesvc.RequestsConfig) { c.Freezes = nil },
		"runner pools":    func(c *selfservicesvc.RequestsConfig) { c.Pools = nil },
		"groups":          func(c *selfservicesvc.RequestsConfig) { c.Groups = nil },
		"unit names":      func(c *selfservicesvc.RequestsConfig) { c.UnitNames = nil },
		"clock":           func(c *selfservicesvc.RequestsConfig) { c.Clock = nil },
		"audit":           func(c *selfservicesvc.RequestsConfig) { c.Audit = nil },
		"fences":          func(c *selfservicesvc.RequestsConfig) { c.Fences = (*fences)(nil) },
	} {
		c := newRequestPorts(t).config()
		remove(&c)

		_, err := selfservicesvc.NewRequests(c)
		if !errors.Is(err, selfservicesvc.ErrMissingDependency) || !strings.HasSuffix(err.Error(), name) {
			t.Errorf("NewRequests() with no %s = %v", name, err)
		}
	}
}
