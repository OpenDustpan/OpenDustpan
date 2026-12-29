package dustpan

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/forgelink"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/runner"
)

const editFile = "web.auto.tfvars.json"

// newEditPlanner returns a planner whose unit has the code location loc. calls
// counts the reads of the branch.
func newEditPlanner(loc job.Location, pools fakePools, calls *int) editPlanner {
	conns := fakeForge{records: []forge.ConnectionRecord{
		forgeRecord("acme", "conn-1", false), forgeRecord("other", "conn-2", false),
	}, getErr: nil, listErr: nil}
	fromSettings := newSettingsPlanner(pools, conns, unitRecord("", loc), "")

	return editPlanner{
		runner: fromSettings, settings: fromSettings, pools: writeBackPools{pools: pools},
		base: func(context.Context, *job.Spec) (string, error) {
			*calls++

			return "base-commit", nil
		},
	}
}

func editRequestOf(unit identity.Object) job.StartRequest {
	var req job.StartRequest

	req.Unit, req.Operation, req.Executor = unit, job.OperationApply, job.ExecutorWriteBack
	req.Edits = []job.FileEdit{{Path: editFile, Keys: map[string][]byte{"size": []byte("2")}}}

	return req
}

func jobPools() fakePools { return poolsOf(testPool("pool-1", "acme", "ci", runner.PurposeJobs)) }

// TestEditPlannerTakesTheSettings checks that the settings of the unit give the
// location and the delivery, and that the base is the head of the branch.
func TestEditPlannerTakesTheSettings(t *testing.T) {
	t.Parallel()

	var calls int

	unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")
	loc := plannerLocation("conn-1", "acme/infra", "main", "live")
	// Two pools do not matter: a write-back runs on no runner.
	pools := poolsOf(
		testPool("pool-1", "acme", "ci", runner.PurposeJobs), testPool("pool-2", "acme", "deploy", runner.PurposeJobs),
	)
	req := editRequestOf(unit)

	spec, err := newEditPlanner(loc, pools, &calls).Plan(t.Context(), unit, &req)
	if err != nil {
		t.Fatalf("Plan = %v", err)
	}

	loc.Revision = "base-commit"
	if spec.Location != loc || spec.LocationSource != job.LocationSourceUnit || spec.Pool != "" ||
		spec.Delivery != job.DeliveryReviewRequest || spec.Executor != job.ExecutorWriteBack || len(spec.Edits) != 1 {
		t.Fatalf("spec = %+v", spec)
	}
}

// TestEditPlannerRefuses sends each hostile request directly to the planner, as
// if the route passed it. No refusal calls the Git host.
func TestEditPlannerRefuses(t *testing.T) {
	t.Parallel()

	good := plannerLocation("conn-1", "acme/infra", "main", "")

	for _, tt := range []struct {
		name   string
		loc    job.Location
		pools  fakePools
		change func(*job.StartRequest)
		want   error
	}{
		{"no edits", good, jobPools(), func(q *job.StartRequest) { q.Edits = nil }, job.ErrInvalid},
		{
			"edits for a runner", good, jobPools(),
			func(q *job.StartRequest) { q.Executor = job.ExecutorRunner }, job.ErrInvalid,
		},
		{"a destroy", good, jobPools(), func(q *job.StartRequest) { q.Operation = job.OperationDestroy }, job.ErrInvalid},
		{
			"a purpose", good, jobPools(),
			func(q *job.StartRequest) { q.Purpose = job.PurposeDriftCheck }, job.ErrInvalid,
		},
		{
			"a branch", good, jobPools(),
			func(q *job.StartRequest) { q.Location = plannerLocation("", "", "release", "") }, job.ErrInvalid,
		},
		{"a pool", good, jobPools(), func(q *job.StartRequest) { q.Pool = "ci" }, job.ErrInvalid},
		{
			"a delivery", good, jobPools(),
			func(q *job.StartRequest) { q.Delivery = job.DeliveryDirectPush }, job.ErrInvalid,
		},
		{
			"a label", good, jobPools(),
			func(q *job.StartRequest) { q.RequiredLabels = map[string]string{"a": "b"} }, job.ErrInvalid,
		},
		{
			"the file of a different unit", good, jobPools(),
			func(q *job.StartRequest) { q.Edits[0].Path = "prod.auto.tfvars.json" }, job.ErrInvalid,
		},
		{"no pool", good, poolsOf(), nil, runner.ErrPoolRequired},
		{
			"a sweep pool only", good, poolsOf(testPool("pool-s", "acme", "s", runner.PurposeSweeps)), nil,
			runner.ErrPoolRequired,
		},
		{
			"a pool of a different namespace", good, poolsOf(testPool("pool-x", "other", "ci", runner.PurposeJobs)), nil,
			runner.ErrPoolRequired,
		},
		{"no branch", plannerLocation("conn-1", "acme/infra", "", ""), jobPools(), nil, job.ErrUnsupported},
		{"no connection", plannerLocation("", "acme/infra", "main", ""), jobPools(), nil, job.ErrUnsupported},
		{
			"a connection of a different namespace", plannerLocation("conn-2", "acme/infra", "main", ""), jobPools(), nil,
			identity.ErrDenied,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls int

			unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")

			req := editRequestOf(unit)
			if tt.change != nil {
				tt.change(&req)
			}

			_, err := newEditPlanner(tt.loc, tt.pools, &calls).Plan(t.Context(), unit, &req)
			if !errors.Is(err, tt.want) || calls != 0 {
				t.Fatalf("Plan = %v with %d calls, want %v", err, calls, tt.want)
			}
		})
	}
}

// TestEditPlannerWithoutAGitHost checks a server with no Git host service.
func TestEditPlannerWithoutAGitHost(t *testing.T) {
	t.Parallel()

	var calls int

	unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")
	req := editRequestOf(unit)

	p := newEditPlanner(plannerLocation("conn-1", "acme/infra", "main", ""), jobPools(), &calls)
	p.base = nil

	if _, err := p.Plan(t.Context(), unit, &req); !errors.Is(err, job.ErrUnsupported) {
		t.Fatalf("Plan = %v, want ErrUnsupported", err)
	}
}

// peopleStore is a store with one principal, its links and one connection.
type peopleStore struct {
	principal.RecordStore
	forgelink.Store
	hosts

	links []forgelink.Link
	err   error
}

type hosts struct {
	forge.Store

	kind forge.Kind
	url  string
}

func (h hosts) GetConnection(_ context.Context, ns namespace.Name, id string) (forge.ConnectionRecord, error) {
	if ns != "acme" || id != "conn-1" {
		return forge.ConnectionRecord{}, forge.ErrConnectionNotFound
	}

	rec := forgeRecord("acme", id, false)
	rec.Kind = h.kind

	return rec, nil
}

func (h hosts) GetRegistration(_ context.Context, k forge.Kind) (forge.Registration, error) {
	var reg forge.Registration

	reg.Kind, reg.BaseURL = k, h.url

	return reg, nil
}

func (s peopleStore) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	var p principal.Principal

	if id != "prn-1" {
		return p, principal.ErrNotFound
	}

	p.ID, p.DisplayName = id, "Ada"

	return p, nil
}

func (s peopleStore) LinksOf(context.Context, string) ([]forgelink.Link, error) {
	return s.links, s.err
}

// TestWriteBackPeople checks that only a github.com account of the person who
// started the job gives an address, and only on a github.com connection.
func TestWriteBackPeople(t *testing.T) {
	t.Parallel()

	const (
		api  = "https://api.github.com"
		want = "42+ada@users.noreply.github.com"
	)

	link := func(host, id, login, owner string) []forgelink.Link {
		var l forgelink.Link

		l.Account = forgelink.Account{Kind: forge.KindGitHub, Host: host, ID: id}
		l.Login, l.Principal = login, owner

		return []forgelink.Link{l}
	}
	other := link("github.com", "42", "ada", "prn-1")
	other[0].Account.Kind = "gitlab"

	for _, tt := range []struct {
		name  string
		url   string
		links []forgelink.Link
		want  string
	}{
		{"a linked account", api, link("github.com", "42", "ada", "prn-1"), want},
		{"no linked account", api, nil, ""},
		{"a different server", "https://ghe.example.com/api/v3", link("github.com", "42", "ada", "prn-1"), ""},
		{"a host that looks like it", "https://api.github.com.example.com", link("github.com", "42", "ada", "prn-1"), ""},
		{"no TLS", "http://api.github.com", link("github.com", "42", "ada", "prn-1"), ""},
		{"an account of a different server", api, link("ghe.example.com", "42", "ada", "prn-1"), ""},
		{"an account of a different kind", api, other, ""},
		{"the account of a different person", api, link("github.com", "42", "ada", "prn-2"), ""},
		{"an ID with a line", api, link("github.com", "42\nX: y", "ada", "prn-1"), ""},
		{"a login with a line", api, link("github.com", "42", "ada\nCo-authored-by: Eve", "prn-1"), ""},
		{"a login with an address", api, link("github.com", "42", "ada@example.com> <eve", "prn-1"), ""},
		{"an empty login", api, link("github.com", "42", "", "prn-1"), ""},
	} {
		s := peopleStore{
			RecordStore: nil, Store: nil, hosts: hosts{Store: nil, kind: forge.KindGitHub, url: tt.url},
			links: tt.links, err: nil,
		}

		got, err := writeBackPeople{people: s, links: s, hosts: s.hosts}.Starter(t.Context(), "acme", "conn-1", "prn-1")
		if err != nil || got != (writebacksvc.Starter{Name: "Ada", Address: tt.want}) {
			t.Errorf("%s: Starter = %+v, %v; want the address %q", tt.name, got, err, tt.want)
		}
	}
}

var errReadLinks = errors.New("read the links")

// TestWriteBackPeopleWithoutAPerson checks a job with no known person, and a
// failed read of the links.
func TestWriteBackPeopleWithoutAPerson(t *testing.T) {
	t.Parallel()

	other := hosts{Store: nil, kind: forge.KindGitLab, url: "https://api.github.com"}
	wrongKind := writeBackPeople{
		people: nil, links: peopleStore{RecordStore: nil, Store: nil, hosts: other, links: nil, err: nil}, hosts: other,
	}

	on, err := wrongKind.onGitHub(t.Context(), "acme", "conn-1")
	if on || err != nil {
		t.Errorf("onGitHub of a different kind = %t, %v", on, err)
	}

	s := peopleStore{
		RecordStore: nil, Store: nil, hosts: hosts{Store: nil, kind: forge.KindGitHub, url: "https://api.github.com"},
		links: nil, err: errReadLinks,
	}
	p := writeBackPeople{people: s, links: s, hosts: s.hosts}

	for _, id := range []string{"", "prn-gone"} {
		got, err := p.Starter(t.Context(), "acme", "conn-1", id)
		if err != nil || got != (writebacksvc.Starter{Name: "", Address: ""}) {
			t.Errorf("Starter(%q) = %+v, %v", id, got, err)
		}
	}

	if _, err := p.Starter(t.Context(), "acme", "conn-1", "prn-1"); !errors.Is(err, errReadLinks) {
		t.Errorf("a failed read of the links = %v", err)
	}
}
