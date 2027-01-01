package sqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/expr"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest"
	"opendustpan.org/opendustpan/internal/selfservicesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const submitBlueprint = `{"schemaVersion": 1, "name": "postgres", "title": "Database", "tool": "opentofu",
"program": {"module": {"source": "registry.example.com/platform/database/aws", "version": "1.2.3"}},
"collectionID": "col-databases", "unitName": "'databases/' + request.name",
"inputs": [{"name": "size", "type": "integer", "maps": "size", "required": true}],
"quotas": %s, "delivery": {"homes": ["opendustpan"], "default": "opendustpan"}}`

// submitPorts are the ports of the request service that this store does not
// give. They allow each call.
type submitPorts struct {
	job.FreezeStore

	fence namespace.Fence
	// now is the time of the database at the start of the test.
	now time.Time
}

func (*submitPorts) Authorize(
	context.Context, identity.Principal, identity.Action, selfservice.Object,
) error {
	return nil
}

func (*submitPorts) ListFreezes(
	context.Context, namespace.Name, time.Time, job.FreezePage,
) ([]job.Freeze, error) {
	return nil, nil
}

func (*submitPorts) RequireJobPool(context.Context, namespace.Name) error { return nil }

func (*submitPorts) GroupNames(context.Context, string) ([]string, error) {
	return []string{"dba"}, nil
}

func (*submitPorts) CheckNew(context.Context, string, namespace.Name, string, identity.Object) error {
	return nil
}

func (p *submitPorts) Now() time.Time { return p.now }

func (*submitPorts) CollectionName(context.Context, namespace.Name, string) (collection.Name, error) {
	return "databases", nil
}

func (p *submitPorts) Fence(context.Context, namespace.Name) (namespace.Fence, error) {
	return p.fence, nil
}

func (*submitPorts) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errUnexpectedEntry
}

var errUnexpectedEntry = errors.New("a submit of this test appends its entry in the store only")

type submitFixture struct {
	h     selfservicetest.Harness
	svc   *selfservicesvc.Requests
	ports *submitPorts
	expr  string
}

func newSubmitFixture(t *testing.T, quotas string) *submitFixture {
	t.Helper()

	f := submitFixture{h: newRequestHarness(t), svc: nil, ports: new(submitPorts), expr: ""}

	fence, err := f.h.Domain.CreateNamespace(t.Context(), "payments")
	if err != nil {
		t.Fatal(err)
	}

	f.ports.fence = fence

	d, ok := f.h.Domain.(requestDomain)
	if !ok {
		t.Fatalf("Domain = %T, want a requestDomain", f.h.Domain)
	}

	if f.ports.now, err = d.s.DatabaseNow(t.Context()); err != nil {
		t.Fatal(err)
	}

	// The time limit of a server can end a run on a slow machine. This test is not
	// about that limit.
	engine, err := expr.NewWithTimeout(expr.NewLimiter(), expr.MaxTestTimeout)
	if err != nil {
		t.Fatal(err)
	}

	f.expr = engine.Version()
	f.publish(t, fmt.Sprintf(submitBlueprint, quotas), 0)

	f.svc, err = selfservicesvc.NewRequests(selfservicesvc.RequestsConfig{
		Store: f.h.Requests, Blueprints: f.h.Blueprints, Authorizer: f.ports, Evaluator: engine, Freezes: f.ports,
		Pools: f.ports, Groups: f.ports, UnitNames: f.ports,
		Collections: f.ports, Clock: f.ports, Audit: f.ports, Fences: f.ports,
	})
	if err != nil {
		t.Fatal(err)
	}

	return &f
}

func (f *submitFixture) entry(changes []audit.Change) []audit.Entry {
	var e audit.Entry

	e.At, e.Namespace, e.Subject = f.ports.now, "payments", "platform"
	e.Action, e.Object = string(selfservice.ActionBlueprintPublish), "payments/postgres"
	e.Channel, e.Kind, e.Outcome, e.Changes = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess, changes

	return []audit.Entry{e}
}

func (f *submitFixture) publish(t *testing.T, text string, draft int64) {
	t.Helper()

	var b selfservice.Blueprint
	if err := json.Unmarshal([]byte(text), &b); err != nil {
		t.Fatal(err)
	}

	version, err := f.h.Blueprints.PutDraft(t.Context(), b, draft, f.ports.fence, f.entry(nil))
	if err != nil {
		t.Fatal(err)
	}

	b.ExprVersion = selfservice.ExprVersionName(f.expr)

	_, err = f.h.Blueprints.Publish(t.Context(), selfservice.Publication{
		At: f.ports.now, Ref: selfservice.BlueprintRef{Namespace: "payments", Name: "postgres"},
		By: "platform", Blueprint: b, DraftVersion: version,
	}, f.ports.fence, f.entry(nil))
	if err != nil {
		t.Fatal(err)
	}
}

func (f *submitFixture) submit(
	t *testing.T, name string, version int, size string, ensure selfservice.Ensure,
) (selfservice.SubmitResult, error) {
	t.Helper()

	var a job.Actor

	a.Principal.Subject, a.Principal.Kind = "alice", identity.KindPerson

	return f.svc.Submit(t.Context(), a, selfservice.SubmitRequest{
		BreakGlass: nil, Reason: "", Channel: "",
		Document: selfservice.Document{
			Blueprint: selfservice.BlueprintPin{Name: "postgres", Version: version}, Ensure: ensure, Home: nil,
			Inputs: map[string]json.RawMessage{"size": json.RawMessage(size)}, Name: name, Namespace: "payments",
			SchemaVersion: 1,
		},
	})
}

// end ends the last revision of the request orders-db in the state to.
func (f *submitFixture) end(t *testing.T, to selfservice.RevisionState, unit identity.Object) {
	t.Helper()

	ref := selfservice.RequestRef{Namespace: "payments", Blueprint: "postgres", Name: "orders-db"}

	req, err := f.h.Requests.Get(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}

	var (
		c     selfservice.RevisionChange
		facts selfservice.AppliedFacts
		notes []audit.Change
	)

	c.Ref, c.To, c.Number, c.Version, c.Unit = ref, to, req.Last, req.Version, unit

	if to == selfservice.StateApplied {
		facts.Version, facts.Subject, facts.PrincipalKind = "sv-1", "bob", identity.KindPerson
		facts.Credential, facts.TokenID = identity.CredentialAccessToken, "tok-1"

		applied, factsErr := selfservice.NewApplied(facts)
		if factsErr != nil {
			t.Fatal(factsErr)
		}

		c.Applied, notes = applied, applied.Changes()
	}

	if _, err = f.h.Requests.Change(t.Context(), c, f.ports.fence, f.entry(notes)); err != nil {
		t.Fatal(err)
	}
}

// TestSelfServiceSubmitsLifecycle proves that the store takes each submission that
// the request service builds in the life of a request.
func TestSelfServiceSubmitsLifecycle(t *testing.T) {
	t.Parallel()

	f := newSubmitFixture(t, `[{"kind": "units", "scope": "namespace", "max": 9},
		{"kind": "units", "scope": "requester", "max": 9}]`)

	unit, err := f.h.Domain.CreateUnit(t.Context(), f.ports.fence, "opentofu", "databases/orders-db")
	if err != nil {
		t.Fatal(err)
	}

	var none identity.Object

	f.publish(t, fmt.Sprintf(submitBlueprint, "[]"), 1)

	for _, step := range []struct {
		name    string
		size    string
		ensure  selfservice.Ensure
		op      selfservice.Operation
		end     selfservice.RevisionState
		unit    identity.Object
		version int
	}{
		{"create", "1", "", selfservice.OperationCreate, selfservice.StateFailed, none, 1},
		{"create after a failure", "2", "", selfservice.OperationCreate, selfservice.StateFailed, unit, 1},
		{"create with a unit", "2", "", selfservice.OperationCreate, selfservice.StateApplied, none, 1},
		{"update", "3", "", selfservice.OperationUpdate, selfservice.StateFailed, none, 1},
		{"other version with no quota", "3", "", selfservice.OperationUpdate, selfservice.StateApplied, none, 2},
		{
			"destroy", "3", selfservice.EnsureAbsent, selfservice.OperationDestroy, selfservice.StateApplied, none, 2,
		},
		{"create after a destroy", "4", "", selfservice.OperationCreate, selfservice.StateApplied, none, 1},
	} {
		got, submitErr := f.submit(t, "orders-db", step.version, step.size, step.ensure)
		if submitErr != nil || got.Unchanged || got.Revision.Operation != step.op {
			t.Fatalf("%s = %+v, %v, want the operation %s", step.name, got, submitErr, step.op)
		}

		f.end(t, step.end, step.unit)
	}

	got, err := f.submit(t, "orders-db", 1, "4.0", "")
	if err != nil || !got.Unchanged {
		t.Fatalf("the applied document again = %+v, %v, want unchanged", got, err)
	}

	f.publish(t, strings.NewReplacer(
		`"tool": "opentofu"`, `"tool": "pulumi"`, `"maps": "size"`, `"maps": "acme:size"`,
		`{"module": {"source": "registry.example.com/platform/database/aws", "version": "1.2.3"}}`,
		`{"component": {"type": "acme:db:Database", "package": "acme", "version": "1.2.3"}}`,
	).Replace(fmt.Sprintf(submitBlueprint, "[]")), 2)

	if _, err = f.submit(t, "orders-db", 3, "5", ""); !errors.Is(err, selfservice.ErrCheckFailed) {
		t.Fatalf("a version of another tool = %v, want a failed check", err)
	}
}

// TestSelfServiceSubmitsTwoLimits proves that two quota rules with one scope each
// count a submit one time.
func TestSelfServiceSubmitsTwoLimits(t *testing.T) {
	t.Parallel()

	for name, quotas := range map[string]string{
		"windows": `[{"kind": "requests", "scope": "requester", "max": 3, "window": "1h"},
			{"kind": "requests", "scope": "requester", "max": 100, "window": "24h"}]`,
		"units": `[{"kind": "units", "scope": "namespace", "max": 9},
			{"kind": "units", "scope": "namespace", "max": 3}]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newSubmitFixture(t, quotas)

			for i := range 3 {
				if _, err := f.submit(t, fmt.Sprintf("db-%d", i), 1, "1", ""); err != nil {
					t.Fatalf("submit %d of 3 = %v", i+1, err)
				}
			}

			_, err := f.submit(t, "db-3", 1, "1", "")

			check, ok := errors.AsType[*selfservice.CheckError](err)
			if !ok || len(check.Failures) != 1 || check.Failures[0].Code != selfservice.FailureQuota {
				t.Fatalf("the fourth submit = %v, want one failure of the quota", err)
			}
		})
	}
}
