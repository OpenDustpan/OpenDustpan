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
	"opendustpan.org/opendustpan/pkg/collection"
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

	order        []string
	denied       []identity.Action
	authFault    identity.Action
	asked        []authorization
	authErr      error
	poolErr      error
	groupErr     error
	nameErr      error
	submitErr    error
	compileErr   error
	wrongVersion bool
	stringErr    error
	auditErr     error
	storeErr     error
	versionErr   error
	listErr      error
	laterErr     error
	unitName     string
	collectionNS namespace.Name
	collectErr   error
	collectAsked []string
	freezes      []job.Freeze
	request      selfservice.Request
	revisions    map[int]selfservice.Revision
	version      selfservice.Version
	submitted    []selfservice.Submission
	others       []selfservice.Request
	fenceErr     error
	checked      []identity.Object
	entries      []audit.Entry
	listed       []selfservice.ListFilter
	fence        namespace.Fence
	now          time.Time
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
	if p.storeErr != nil {
		return selfservice.Request{}, p.storeErr
	}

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
	if p.listErr != nil {
		return nil, p.listErr
	}

	if p.laterErr != nil && f.After != "" {
		return nil, p.laterErr
	}

	var out []selfservice.Request

	all := append([]selfservice.Request{p.request}, p.others...)
	for i := range all {
		if all[i].ID > f.After && all[i].ID != "" && len(out) < f.Limit {
			out = append(out, all[i])
		}
	}

	return out, nil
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

	if p.versionErr != nil {
		return selfservice.Version{}, p.versionErr
	}

	if p.wrongVersion {
		other := p.version
		other.Number++

		return other, nil
	}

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

func (p *requestPorts) CheckNew(
	_ context.Context, _ string, _ namespace.Name, _ string, own identity.Object,
) error {
	p.order = append(p.order, "name")
	p.checked = append(p.checked, own)

	return p.nameErr
}

func (p *requestPorts) CollectionName(_ context.Context, ns namespace.Name, id string) (collection.Name, error) {
	p.collectAsked = append(p.collectAsked, id)

	if p.collectErr != nil {
		return "", p.collectErr
	}

	if ns != p.collectionNS || id != collectionID {
		return "", collection.ErrNotFound
	}

	return "databases", nil
}

func (p *requestPorts) Authorize(
	_ context.Context, who identity.Principal, action identity.Action, object selfservice.Object,
) error {
	p.order = append(p.order, "authorize")
	p.asked = append(p.asked, authorization{principal: who, action: action, object: object})

	if p.authErr != nil {
		return p.authErr
	}

	if action == p.authFault {
		return errPort
	}

	if slices.Contains(p.denied, action) {
		return fmt.Errorf("%w: secret object %s", identity.ErrDenied, object.Unit)
	}

	return nil
}

func (p *requestPorts) Now() time.Time { return p.now }

func (p *requestPorts) Fence(context.Context, namespace.Name) (namespace.Fence, error) {
	return p.fence, p.fenceErr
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
	p.collectionNS = "payments"
	p.version.Blueprint.CollectionID = collectionID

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
		Freezes: p, Pools: p, Groups: p, UnitNames: p, Collections: p, Clock: p, Audit: p, Fences: p,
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
	return selfservice.SubmitRequest{BreakGlass: nil, Document: d, Reason: "", Channel: ""}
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
		e.Subject != "alice" || e.Kind != audit.KindChange || e.Reason != reason || e.Version != "1" {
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
		}, selfservice.ErrInvalid, audit.OutcomeDenied},
		{"break-glass with no reason", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.BreakGlass = &job.BreakGlass{Reason: "", Freeze: ""}
		}, selfservice.ErrInvalid, audit.OutcomeDenied},
		{"break-glass with a line break", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.BreakGlass = &job.BreakGlass{Reason: "a\nb", Freeze: ""}
		}, selfservice.ErrInvalid, audit.OutcomeDenied},
		{"break-glass of an agent", func(_ *requestPorts, a *job.Actor, r *selfservice.SubmitRequest) {
			a.Agent, r.BreakGlass = "agent-1", &job.BreakGlass{Reason: "outage", Freeze: ""}
		}, job.ErrAgentDenied, audit.OutcomeDenied},
		{"job token", func(_ *requestPorts, a *job.Actor, _ *selfservice.SubmitRequest) {
			a.Principal.JobID = "job-1"
		}, identity.ErrDenied, audit.OutcomeDenied},
		{"job token with no job", func(_ *requestPorts, a *job.Actor, _ *selfservice.SubmitRequest) {
			a.Principal.Credential = identity.CredentialJobToken
		}, identity.ErrDenied, audit.OutcomeDenied},
		{"job token of an agent with a hidden character", func(_ *requestPorts, a *job.Actor, _ *selfservice.SubmitRequest) {
			a.Principal.JobID, a.Agent = "job-1", "agent\n1"
		}, identity.ErrDenied, audit.OutcomeDenied},
		{"agent with a hidden character, before the read", func(
			p *requestPorts, a *job.Actor, _ *selfservice.SubmitRequest,
		) {
			a.Agent, p.storeErr = "agent\n1", errPort
		}, selfservice.ErrInvalid, audit.OutcomeDenied},
		{"stored text that is too long", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.storeErr = fmt.Errorf("damaged row: %w", selfservice.ErrLimit)
		}, selfservicesvc.ErrStoreFault, audit.OutcomeFailure},
		{"damaged blueprint version", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.versionErr = fmt.Errorf("damaged version: %w", selfservice.ErrInvalid)
		}, selfservicesvc.ErrStoreFault, audit.OutcomeFailure},
		{"request that names no applied revision", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.request.ID, p.request.Last, p.request.Applied = "req-1", 1, 7
			p.request.Ref = selfservice.RequestRef{Namespace: "payments", Blueprint: "postgres", Name: "orders-db"}

			var last selfservice.Revision

			last.Number, last.State = 1, selfservice.StateFailed
			p.revisions = map[int]selfservice.Revision{1: last}
		}, selfservicesvc.ErrStoreFault, audit.OutcomeFailure},
		{"break-glass reason with a hidden character", func(_ *requestPorts, _ *job.Actor, req *selfservice.SubmitRequest) {
			req.BreakGlass = &job.BreakGlass{Reason: "out\u202eage", Freeze: ""}
		}, selfservice.ErrInvalid, audit.OutcomeDenied},
		{"unknown channel", func(_ *requestPorts, _ *job.Actor, req *selfservice.SubmitRequest) {
			req.Channel = "pigeon"
		}, selfservice.ErrInvalid, audit.OutcomeDenied},
		{"channel of the server", func(_ *requestPorts, _ *job.Actor, req *selfservice.SubmitRequest) {
			req.Channel = audit.ChannelStartup
		}, selfservice.ErrInvalid, audit.OutcomeDenied},
		{"damaged row", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.storeErr = fmt.Errorf("damaged row: %w", selfservice.ErrInvalid)
		}, selfservicesvc.ErrStoreFault, audit.OutcomeFailure},
		{"request that names no revision", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.request.ID, p.request.Last = "req-1", 1
			p.request.Ref = selfservice.RequestRef{Namespace: "payments", Blueprint: "postgres", Name: "orders-db"}
		}, selfservicesvc.ErrStoreFault, audit.OutcomeFailure},
		{"no action, with a damaged row", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.storeErr = fmt.Errorf("damaged row: %w", selfservice.ErrInvalid)
			p.denied = []identity.Action{selfservice.ActionSelfServiceRequest}
		}, identity.ErrDenied, audit.OutcomeDenied},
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
		}, selfservice.ErrInvalid, audit.OutcomeDenied},
		{"revision in flight", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.request.ID, p.request.Last = "req-1", 1
			p.request.Ref = selfservice.RequestRef{Namespace: "payments", Blueprint: "postgres", Name: "orders-db"}

			var rev selfservice.Revision

			rev.Number, rev.State = 1, selfservice.StateRunning
			p.revisions[1] = rev
		}, selfservice.ErrInFlight, audit.OutcomeDenied},
		{"unknown blueprint version", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.Document.Blueprint.Version = 9
		}, selfservice.ErrNotFound, audit.OutcomeDenied},
		{"store that gives another version", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.wrongVersion = true
		}, selfservice.ErrNotFound, audit.OutcomeDenied},
		{"agent with a hidden character", func(_ *requestPorts, a *job.Actor, _ *selfservice.SubmitRequest) {
			a.Agent = "agent\n1"
		}, selfservice.ErrInvalid, audit.OutcomeDenied},
		{"blueprint of another namespace", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.version.Namespace = "other"
		}, selfservice.ErrNotFound, audit.OutcomeDenied},
		{"active freeze", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.freezes = []job.Freeze{freezeAt(p.now)}
		}, job.ErrFrozen, audit.OutcomeDenied},
		{"break-glass with no active freeze", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.BreakGlass = &job.BreakGlass{Reason: "outage", Freeze: "frz-9"}
		}, selfservice.ErrInvalid, audit.OutcomeDenied},
		{"groups that fail", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.groupErr = errPort
		}, errPort, audit.OutcomeFailure},
		{"unit names that fail", func(p *requestPorts, _ *job.Actor, _ *selfservice.SubmitRequest) {
			p.nameErr = errPort
		}, errPort, audit.OutcomeFailure},
		{"home that the blueprint does not allow", func(_ *requestPorts, _ *job.Actor, r *selfservice.SubmitRequest) {
			r.Document.Home = gitHome("platform/live", "")
		}, selfservice.ErrInvalid, audit.OutcomeDenied},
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

// TestRequestsSubmitDestroysWithARetiredVersion proves that a destroy can pin a
// retired version that the request never applied.
func TestRequestsSubmitDestroysWithARetiredVersion(t *testing.T) {
	t.Parallel()

	for ensure, refused := range map[selfservice.Ensure]bool{
		selfservice.EnsureAbsent: false, selfservice.EnsurePresent: true,
	} {
		p := newRequestPorts(t)
		p.withApplied(t)
		p.version.Number, p.version.Retired = 2, true

		d := document("2")
		d.Ensure, d.Blueprint.Version = ensure, 2

		_, err := p.runSubmit(t, person(), submitOf(d))
		if errors.Is(err, selfservice.ErrCheckFailed) != refused || (err == nil) == refused {
			t.Fatalf("Submit(%s) = %v, want a refusal: %v", ensure, err, refused)
		}
	}
}

// TestRequestsSubmitKeepsTheTool proves that a new version cannot change the tool
// of the unit.
func TestRequestsSubmitKeepsTheTool(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.withApplied(t)
	p.version.Number, p.version.Blueprint.Tool = 2, "pulumi"

	d := document("3")
	d.Blueprint.Version = 2
	checkFailedCheck(t, p, d, string(selfservice.FailureTool))
}

// TestRequestsSubmitChecksTheNameOfEachCreate proves that a create of a stored
// request checks its name again and gives its own unit.
func TestRequestsSubmitChecksTheNameOfEachCreate(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.withApplied(t)
	p.request.Ensure = selfservice.EnsureAbsent
	p.nameErr = fmt.Errorf("name: %w", selfservice.ErrUnitName)

	checkFailedCheck(t, p, document("3"), string(selfservice.FailureUnitName))

	if len(p.checked) != 1 || p.checked[0] != p.request.Unit {
		t.Fatalf("checked %+v, want the unit of the request", p.checked)
	}
}

// TestRequestsSubmitNamesTheAgent proves the agent block, the unit ID and the
// changes of the entry of an accepted and of a refused submit.
func TestRequestsSubmitNamesTheAgent(t *testing.T) {
	t.Parallel()

	for channel, wantRun := range map[audit.Channel]string{audit.ChannelAgent: "run-1", audit.ChannelMCP: ""} {
		for _, refused := range []bool{false, true} {
			p := newRequestPorts(t)
			p.withApplied(t)

			if refused {
				p.poolErr = runner.ErrPoolRequired
			}

			a := person()
			a.Agent = "run-1"

			req := submitOf(document("3"))
			req.Channel = channel

			_, err := p.runSubmit(t, a, req)
			if (err != nil) != refused {
				t.Fatalf("Submit() = %v, want a refusal: %v", err, refused)
			}

			entries := p.entries
			if !refused {
				entries = p.submitted[0].Audit
			}

			if entries[0].Channel != channel {
				t.Fatalf("channel = %s, want %s", entries[0].Channel, channel)
			}

			checkAgentEntry(t, &entries[0], wantRun)
		}
	}
}

func checkAgentEntry(t *testing.T, e *audit.Entry, wantRun string) {
	t.Helper()

	if e.Origin == nil || e.Origin.Session() != "run-1" || e.Origin.Run() != wantRun {
		t.Fatalf("agent block = %+v, want the session run-1 and the run %q", e.Origin, wantRun)
	}

	if changes := audit.EncodeChanges(e.Changes); e.ObjectID != "unt-1" ||
		!strings.Contains(changes, `"key":"request","new":"orders-db"`) ||
		!strings.Contains(changes, `"key":"request-id","new":"req-1"`) {
		t.Fatalf("entry on the unit %q with %s", e.ObjectID, changes)
	}
}

// TestRequestsSubmitStoreRefusals proves the outcome and the reason of the entry
// for each refusal of the store.
func TestRequestsSubmitStoreRefusals(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err     error
		want    error
		outcome audit.Outcome
		reason  string
	}{
		{
			selfservice.ErrConflict, selfservice.ErrConflict, audit.OutcomeDenied,
			"the request changed during the submit",
		},
		{selfservice.ErrLimit, selfservice.ErrLimit, audit.OutcomeDenied, "the submit is above a limit"},
		{selfservice.ErrInvalid, selfservicesvc.ErrStoreFault, audit.OutcomeFailure, "the server could not do the call"},
		{errPort, errPort, audit.OutcomeFailure, "the server could not do the call"},
	} {
		p := newRequestPorts(t)
		p.submitErr = fmt.Errorf("store: %w", tc.err)

		_, err := p.runSubmit(t, person(), submitOf(document("3")))
		if !errors.Is(err, tc.want) || (!errors.Is(tc.want, tc.err) && errors.Is(err, tc.err)) {
			t.Fatalf("Submit() = %v, want %v", err, tc.want)
		}

		if len(p.entries) != 1 || p.entries[0].Outcome != tc.outcome || p.entries[0].Reason != tc.reason {
			t.Fatalf("entries = %+v, want %s with %q", p.entries, tc.outcome, tc.reason)
		}
	}
}

// TestRequestsSubmitEntryOfARefusal proves that the entry says only what the
// service knows: the state that the caller asked for before the read, and the
// operation and the changed inputs after it.
func TestRequestsSubmitEntryOfARefusal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		agent job.AgentRef
		size  string
		want  string
	}{
		{
			"before the read", "agent-1", "3",
			`{"key":"blueprint-version","new":"1"},{"key":"break-glass-reason","new":"outage"},` +
				`{"key":"ensure","new":"absent"},{"key":"request","new":"orders-db"}`,
		},
		{
			"failed check", "", `"big"`,
			`{"key":"blueprint-version","new":"1"},{"key":"changed-inputs","new":"size"},` +
				`{"key":"operation","new":"destroy"},{"key":"request","new":"orders-db"},` +
				`{"key":"request-id","new":"req-1"},{"key":"submit-reason","new":"ticket 42"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p, a := newRequestPorts(t), person()
			p.withApplied(t)

			req := submitOf(document(tc.size))
			req.Document.Ensure, a.Agent = selfservice.EnsureAbsent, tc.agent

			if tc.agent == "" {
				req.Reason = "ticket 42"
			} else {
				req.BreakGlass = &job.BreakGlass{Reason: "outage", Freeze: ""}
			}

			if _, err := p.runSubmit(t, a, req); err == nil || len(p.entries) != 1 {
				t.Fatalf("Submit() = %v with %d entries, want a refusal", err, len(p.entries))
			}

			if got := audit.EncodeChanges(p.entries[0].Changes); got != "["+tc.want+"]" {
				t.Fatalf("changes = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestRequestsSubmitEntryOfABadAgent proves that the entry says why it has no
// agent block.
func TestRequestsSubmitEntryOfABadAgent(t *testing.T) {
	t.Parallel()

	p, a := newRequestPorts(t), person()
	a.Agent = "agent\n1"

	if _, err := p.runSubmit(t, a, submitOf(document("3"))); err == nil || len(p.entries) != 1 {
		t.Fatalf("Submit() = %v with %d entries, want a refusal", err, len(p.entries))
	}

	want := "the submit is not valid; the agent reference is not valid"
	if e := &p.entries[0]; e.Origin != nil || e.Reason != want {
		t.Fatalf("entry = %+v, want the reason %q", e, want)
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
	req.Reason = "a larger database"

	if _, err := p.runSubmit(t, person(), req); err != nil {
		t.Fatal(err)
	}

	if len(p.asked) != 3 || p.asked[1].action != job.ActionNamespaceBreakFreeze ||
		p.asked[1].object.Kind != selfservice.ObjectNamespace {
		t.Fatalf("asked %+v", p.asked)
	}

	s := p.submitted[0]
	if s.Revision.BreakGlass == nil || s.Revision.BreakGlass.Freeze != "frz-1" ||
		s.Audit[0].Kind != audit.KindOverride ||
		s.Audit[0].Reason != "outage of the orders" {
		t.Fatalf("submission = %+v", s)
	}

	if changes := audit.EncodeChanges(s.Audit[0].Changes); !strings.Contains(changes, "a larger database") {
		t.Fatalf("changes = %s, want the reason of the submit", changes)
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

// TestRequestsSubmitDenialHidesTheNamespace proves that a denial has the same
// error for a namespace that does not exist.
func TestRequestsSubmitDenialHidesTheNamespace(t *testing.T) {
	t.Parallel()

	texts := make([]string, 0, 2)

	for _, fenceErr := range []error{nil, fmt.Errorf("payments: %w", namespace.ErrNotFound)} {
		p := newRequestPorts(t)
		p.denied, p.fenceErr = []identity.Action{selfservice.ActionSelfServiceRequest}, fenceErr

		_, err := p.runSubmit(t, person(), submitOf(document("3")))
		if !errors.Is(err, identity.ErrDenied) || errors.Is(err, namespace.ErrNotFound) {
			t.Fatalf("Submit() = %v, want ErrDenied only", err)
		}

		texts = append(texts, err.Error())
	}

	if texts[0] != texts[1] {
		t.Fatalf("texts = %q, want one text", texts)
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

// TestRequestsGet proves the action and the object of a read, before and after the
// unit exists.
func TestRequestsGet(t *testing.T) {
	t.Parallel()

	for _, withUnit := range []bool{true, false} {
		p := newRequestPorts(t)
		p.withApplied(t)

		action, kind := selfservice.ActionSelfServiceRead, selfservice.ObjectUnit
		if !withUnit {
			p.request.Unit = identity.Object{}
			action, kind = selfservice.ActionSelfServiceRequest, selfservice.ObjectBlueprint
		}

		req, rev, err := p.service(t).Get(t.Context(), person(), "payments", "req-1")
		if err != nil || req.ID != "req-1" || rev.Number != 1 {
			t.Fatalf("Get() = %+v, %+v, %v", req, rev, err)
		}

		if len(p.asked) != 1 || p.asked[0].action != action ||
			p.asked[0].object.Kind != kind || p.asked[0].object.Unit != p.request.Unit {
			t.Fatalf("asked %+v, want %s on the %s", p.asked, action, kind)
		}
	}
}

// TestRequestsGetRefuses proves that a caller learns nothing about a request that
// it cannot read: each answer is the same text, and each one is in the audit log.
func TestRequestsGetRefuses(t *testing.T) {
	t.Parallel()

	read := []identity.Action{selfservice.ActionSelfServiceRead}

	for _, tc := range []struct {
		name   string
		ns     namespace.Name
		id     selfservice.RequestID
		denied []identity.Action
	}{
		{"unknown request", "payments", "req-2", nil},
		{"request of another namespace", "other", "req-1", nil},
		{"no action", "payments", "req-1", read},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newRequestPorts(t)
			p.withApplied(t)
			p.fence.Namespace, p.denied = tc.ns, tc.denied

			req, rev, err := p.service(t).Get(t.Context(), person(), tc.ns, tc.id)
			if !errors.Is(err, selfservice.ErrNotFound) || errors.Is(err, identity.ErrDenied) ||
				err.Error() != "read self-service request: "+selfservice.ErrNotFound.Error() {
				t.Fatalf("Get() = %v, want the one text", err)
			}

			if req.ID != "" || rev.Number != 0 {
				t.Fatalf("a refused read gave %+v, %+v", req, rev)
			}

			if len(p.entries) != 1 || p.entries[0].Outcome != audit.OutcomeDenied ||
				p.entries[0].Kind != audit.KindReadAccess {
				t.Fatalf("entries = %+v, want one denied read", p.entries)
			}
		})
	}
}

// TestRequestsReadFaults proves that a damaged row is a failure of the server in
// the answer and in the audit log.
func TestRequestsReadFaults(t *testing.T) {
	t.Parallel()

	damaged := fmt.Errorf("damaged row: %w", selfservice.ErrInvalid)

	for name, breakIt := range map[string]func(*requestPorts){
		"request":  func(p *requestPorts) { p.storeErr = damaged },
		"revision": func(p *requestPorts) { clear(p.revisions) },
	} {
		p := newRequestPorts(t)
		p.withApplied(t)
		breakIt(p)

		_, _, err := p.service(t).Get(t.Context(), person(), "payments", "req-1")
		if !errors.Is(err, selfservicesvc.ErrStoreFault) || errors.Is(err, selfservice.ErrInvalid) ||
			errors.Is(err, selfservice.ErrNotFound) {
			t.Fatalf("%s: Get() = %v, want a fault of the store", name, err)
		}

		if len(p.entries) != 1 || p.entries[0].Outcome != audit.OutcomeFailure {
			t.Fatalf("%s: entries = %+v, want one failure", name, p.entries)
		}
	}
}

// TestRequestsListEmptyForAReader proves that a list that can lack each request
// leaves an entry, also for a caller who can read the units of the namespace.
func TestRequestsListEmptyForAReader(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.withApplied(t)
	p.request.Unit, p.denied = identity.Object{}, []identity.Action{selfservice.ActionSelfServiceRequest}

	got, err := p.service(t).List(t.Context(), person(), listOf(1))
	if err != nil || !got.Partial || len(got.Requests) != 0 {
		t.Fatalf("List() = %+v, %v, want an empty partial list", got, err)
	}

	if len(p.entries) != 1 || p.entries[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries = %+v, want one denial", p.entries)
	}
}

// TestRequestsListWithADamagedRow proves that a caller with no action gets the
// answer of a namespace with no request, and that the audit log has the fault.
func TestRequestsListWithADamagedRow(t *testing.T) {
	t.Parallel()

	damaged := fmt.Errorf("damaged row req-1: %w", selfservice.ErrInvalid)
	none := []identity.Action{selfservice.ActionSelfServiceRequest, selfservice.ActionSelfServiceRead}

	for _, tc := range []struct {
		denied []identity.Action
		given  error
		want   error
	}{
		{nil, damaged, selfservicesvc.ErrStoreFault},
		{none, damaged, nil},
		{none, errPort, errPort},
	} {
		p := newRequestPorts(t)
		p.denied, p.listErr = tc.denied, tc.given

		got, err := p.service(t).List(t.Context(), person(), listOf(1))
		if !errors.Is(err, tc.want) || len(got.Requests) != 0 || got.Next != "" || got.Partial != (tc.want == nil) {
			t.Fatalf("List() = %+v, %v, want %v", got, err, tc.want)
		}

		if len(p.entries) != 1 || p.entries[0].Outcome != audit.OutcomeFailure {
			t.Fatalf("entries = %+v, want one failure", p.entries)
		}
	}
}

// TestRequestsListIsNeverCut proves that a damaged row on a later page fails the
// list of a caller who can read an earlier request, with no namespace read.
func TestRequestsListIsNeverCut(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.withApplied(t)
	p.request.Unit, p.denied = identity.Object{}, []identity.Action{selfservice.ActionSelfServiceRead}
	p.others = otherRequests(p.request)
	p.others[0].Ref.Namespace = "other"
	p.laterErr = fmt.Errorf("damaged row: %w", selfservice.ErrInvalid)

	got, err := p.service(t).List(t.Context(), person(), listOf(1))
	if !errors.Is(err, selfservicesvc.ErrStoreFault) || len(got.Requests) != 0 || len(p.listed) != 2 {
		t.Fatalf("List() = %+v, %v after %d reads, want the fault of the second read", got, err, len(p.listed))
	}
}

// TestRequestsListReadsFewPages proves that a small limit over many requests that
// the caller cannot read does not cause one read for each of them.
func TestRequestsListReadsFewPages(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.withApplied(t)
	p.denied = []identity.Action{selfservice.ActionSelfServiceRequest, selfservice.ActionSelfServiceRead}

	first := p.request
	p.request.ID = "req-00000"

	for i := range selfservice.MaxRequests - 1 {
		first.ID = selfservice.RequestID(fmt.Sprintf("req-%05d", i+1))
		p.others = append(p.others, first)
	}

	got, err := p.service(t).List(t.Context(), person(), listOf(1))
	if err != nil || len(got.Requests) != 0 || len(p.listed) != 11 {
		t.Fatalf("List() = %+v, %v after %d reads, want an empty list after 11", got, err, len(p.listed))
	}
}

// TestRequestsReadNeedsANamespace proves that an empty namespace selects nothing.
func TestRequestsReadNeedsANamespace(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.withApplied(t)

	if _, _, err := p.service(t).Get(t.Context(), person(), "", "req-1"); !errors.Is(err, selfservice.ErrInvalid) {
		t.Fatalf("Get(no namespace) = %v, want ErrInvalid", err)
	}

	var f selfservice.ListFilter

	_, err := p.service(t).List(t.Context(), person(), f)
	if !errors.Is(err, selfservice.ErrInvalid) || len(p.listed) != 0 {
		t.Fatalf("List(no namespace) = %v with %d reads, want ErrInvalid", err, len(p.listed))
	}
}

// TestRequestsList proves that a list has only the requests that the caller can
// read, that a removed request takes no place, and that no cursor names one.
func TestRequestsList(t *testing.T) {
	t.Parallel()

	request, read := selfservice.ActionSelfServiceRequest, selfservice.ActionSelfServiceRead

	for _, tc := range []struct {
		name    string
		denied  []identity.Action
		limit   int
		want    []selfservice.RequestID
		next    selfservice.RequestID
		partial bool
	}{
		{"first page", nil, 1, []selfservice.RequestID{"req-1"}, "req-1", false},
		{"full last page", nil, 3, []selfservice.RequestID{"req-1", "req-2", "req-4"}, "", true},
		{"short last page", nil, 9, []selfservice.RequestID{"req-1", "req-2", "req-4"}, "", true},
		{"units only", []identity.Action{request}, 1, []selfservice.RequestID{"req-1"}, "req-1", true},
		{"creates only", []identity.Action{read}, 9, []selfservice.RequestID{"req-2"}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newRequestPorts(t)
			p.withApplied(t)
			p.denied, p.others = tc.denied, otherRequests(p.request)

			got, err := p.service(t).List(t.Context(), person(), listOf(tc.limit))
			if err != nil || got.Partial != tc.partial || got.Next != tc.next {
				t.Fatalf("List() = %+v, %v", got, err)
			}

			ids := make([]selfservice.RequestID, 0, len(got.Requests))
			for i := range got.Requests {
				ids = append(ids, got.Requests[i].ID)
			}

			if !slices.Equal(ids, tc.want) || len(p.entries) != 0 {
				t.Fatalf("List() = %v with the entries %+v, want %v and none", ids, p.entries, tc.want)
			}
		})
	}
}

func listOf(limit int) selfservice.ListFilter {
	return selfservice.ListFilter{
		Namespace: "payments",
		Blueprint: "",
		UnitID:    "",
		States:    nil,
		After:     "",
		Limit:     limit,
	}
}

// otherRequests returns a request with no unit, a request of another namespace,
// which only a store with a fault gives, and a second request with a unit.
func otherRequests(first selfservice.Request) []selfservice.Request {
	second, third, fourth := first, first, first
	second.ID, second.Unit = "req-2", identity.Object{}
	third.ID, third.Ref.Namespace = "req-3", "other"
	fourth.ID = "req-4"

	return []selfservice.Request{second, third, fourth}
}

// TestRequestsListIsNoOracle proves that a caller with no action gets one answer
// and leaves one entry, with and without requests in the namespace.
func TestRequestsListIsNoOracle(t *testing.T) {
	t.Parallel()

	for _, stored := range []bool{false, true} {
		p := newRequestPorts(t)
		p.denied = []identity.Action{selfservice.ActionSelfServiceRequest, selfservice.ActionSelfServiceRead}

		if stored {
			p.withApplied(t)
			p.others = otherRequests(p.request)
		}

		got, err := p.service(t).List(t.Context(), person(), listOf(1))
		if err != nil || !got.Partial || got.Next != "" || len(got.Requests) != 0 {
			t.Fatalf("List(stored %v) = %+v, %v, want an empty partial page", stored, got, err)
		}

		if len(p.entries) != 1 || p.entries[0].Outcome != audit.OutcomeDenied || p.entries[0].Object != "payments" {
			t.Fatalf("entries = %+v, want one denial", p.entries)
		}
	}
}

// TestRequestsListFails proves that an authorizer that fails gives no page.
func TestRequestsListFails(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.withApplied(t)
	p.authErr = errPort

	f := selfservice.ListFilter{Namespace: "payments", Blueprint: "", UnitID: "", States: nil, After: "", Limit: 0}

	got, err := p.service(t).List(t.Context(), person(), f)
	if !errors.Is(err, errPort) || len(got.Requests) != 0 || len(p.entries) != 1 {
		t.Fatalf("List() = %+v, %v with %d entries, want the error", got, err, len(p.entries))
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
		"collections":     func(c *selfservicesvc.RequestsConfig) { c.Collections = nil },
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
