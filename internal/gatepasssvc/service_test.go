package gatepasssvc_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/gatepasssvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errStoreDown is the error of a port that does not answer.
var errStoreDown = errors.New("store down")

func now() time.Time { return time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC) }

// fakes are the ports of one test. Each field is the answer of a port, and the
// zero answer is an answer that allows nothing.
type fakes struct {
	record     gate.Record
	recordErr  error
	final      map[gate.PolicyID]bool
	gateErr    error
	subject    gate.Subject
	subjectErr error
	unitID     string
	unitErr    error
	fenceErr   error
	allow      map[identity.Action]identity.Object
	authErr    error
	issueErr   error

	// asked holds the object of each authorization check, by its action.
	asked map[identity.Action]identity.Object
	// reads counts the reads of a decision record.
	reads  int
	issued []gate.BreakGlassPass
	entry  audit.Entry
}

type (
	recordPort struct {
		gate.Records

		f *fakes
	}
	gatePort struct {
		gate.Objects[gate.Gate]

		f *fakes
	}
	passPort struct {
		gate.BreakGlassStore

		f *fakes
	}
)

func (p recordPort) Get(context.Context, namespace.Name, gate.RecordID) (gate.Record, error) {
	p.f.reads++

	return p.f.record, p.f.recordErr
}

func (p gatePort) Get(_ context.Context, scope gate.Scope, id gate.ID) (gate.Gate, error) {
	var g gate.Gate

	if p.f.gateErr != nil {
		return g, p.f.gateErr
	}

	final, ok := p.f.final[gate.PolicyID{Scope: scope, ID: id}]
	if !ok {
		return g, gate.ErrNotFound
	}

	g.Scope, g.ID, g.Final = scope, id, final

	return g, nil
}

func (p passPort) IssueBreakGlassPass(
	_ context.Context, pass gate.BreakGlassPass, fence namespace.Fence, e audit.Entry,
) error {
	if p.f.issueErr != nil {
		return p.f.issueErr
	}

	if fence.Namespace != pass.Key().Namespace {
		return gate.ErrInvalid
	}

	p.f.issued, p.f.entry = append(p.f.issued, pass), e

	return nil
}

func (f *fakes) Subject(context.Context, identity.Principal) (gate.Subject, error) {
	return f.subject, f.subjectErr
}

func (f *fakes) Unit(context.Context, identity.Object) (gate.UnitInfo, error) {
	return gate.UnitInfo{ID: f.unitID, Collection: "", Labels: nil}, f.unitErr
}

func (f *fakes) Fence(_ context.Context, ns namespace.Name) (namespace.Fence, error) {
	return namespace.Fence{Namespace: ns, FailoverVersion: 1}, f.fenceErr
}

func (f *fakes) Authorize(_ context.Context, _ identity.Principal, a identity.Action, obj identity.Object) error {
	f.asked[a] = obj

	if f.authErr != nil {
		return f.authErr
	}

	if want, ok := f.allow[a]; !ok || want != obj {
		return identity.ErrDenied
	}

	return nil
}

func (*fakes) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, errStoreDown
}

func unitGate() gate.PolicyID {
	return gate.PolicyID{Scope: gate.NamespaceScope("acme"), ID: "broken"}
}

func siteGate() gate.PolicyID {
	return gate.PolicyID{Scope: gate.InstallationScope(), ID: "site-broken"}
}

// inError returns the result of the enforced gate id in error.
func inError(id gate.PolicyID) gate.PolicyResult {
	var r gate.PolicyResult

	r.Policy, r.Mode, r.Error = id, gate.ModeEnforce, true

	return r
}

// newFakes returns ports that let alice, a person in a session, get a pass for
// the refused lock of the workspace web.
func newFakes(t *testing.T) *fakes {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	var (
		f gate.Facts
		u gate.UnitResult
		r gate.Record
		s gate.Subject
	)

	f.Operation.Kind = gate.OperationLock
	u.Unit, u.Facts, u.Result = gate.UnitRef{Object: unit}, f, gate.ResultError
	u.Gates = []gate.PolicyResult{inError(unitGate())}
	r.ID, r.Point, r.Namespace, r.Subject = gate.NewRecordID(), gate.PointStateWrite, "acme", "alice"
	r.Units, r.Result = []gate.UnitResult{u}, gate.ResultError
	s.ID, s.PrincipalID, s.Kind, s.Credential = "alice", "prn-alice", gate.PrincipalPerson, gate.CredentialSession

	return &fakes{
		record: r, recordErr: nil, final: map[gate.PolicyID]bool{unitGate(): false}, gateErr: nil,
		subject: s, subjectErr: nil, unitID: "ws-web", unitErr: nil, fenceErr: nil,
		allow: map[identity.Action]identity.Object{
			"namespace:break-gate-error": identity.NamespaceObject("acme"),
		},
		authErr: nil, issueErr: nil, asked: map[identity.Action]identity.Object{}, reads: 0, issued: nil, entry: entry(),
	}
}

func (f *fakes) config() gatepasssvc.Config {
	return gatepasssvc.Config{
		Records: recordPort{Records: nil, f: f}, Gates: gatePort{Objects: nil, f: f},
		Passes: passPort{BreakGlassStore: nil, f: f}, Subjects: f, Units: f, Fences: f, Authorizer: f, Now: now,
	}
}

// entry returns the facts of a request as the handler gives them.
func entry() audit.Entry {
	var e audit.Entry

	e.Subject, e.SourceIP, e.Channel, e.RequestID = "alice", "192.0.2.1", audit.ChannelAPI, "req-1"

	return e
}

// request returns the request of alice for the record of f.
func (f *fakes) request() gatepasssvc.Request {
	var p identity.Principal

	p.Subject, p.Kind = "alice", identity.KindPerson

	return gatepasssvc.Request{
		Caller: p, Namespace: "acme", Record: string(f.record.ID), Reason: "incident 42: the gate text is broken",
		Fresh: true, Entry: entry(),
	}
}

func (f *fakes) issue(t *testing.T, r *gatepasssvc.Request) (gate.BreakGlassPass, error) {
	t.Helper()

	svc, err := gatepasssvc.New(f.config())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return svc.Issue(t.Context(), r)
}

// TestIssueStoresThePassAndItsEntry checks the pass and the audit entry of a
// good request.
func TestIssueStoresThePassAndItsEntry(t *testing.T) {
	t.Parallel()

	f := newFakes(t)

	pass, err := f.issue(t, new(f.request()))
	if err != nil {
		t.Fatalf("Issue = %v", err)
	}

	wantKey := gate.BreakGlassKey{Holder: "prn-alice", Namespace: "acme", UnitID: "ws-web", Kind: gate.OperationLock}
	if pass.Key() != wantKey || pass.Record() != f.record.ID || pass.PassesFinal() || !pass.IssuedAt().Equal(now()) {
		t.Errorf("pass = %+v, want the pass of alice for the lock of ws-web", pass)
	}

	if len(f.issued) != 1 || f.issued[0].ID() != pass.ID() {
		t.Errorf("the store holds %+v, want the pass of the answer", f.issued)
	}

	checkIssueEntry(t, &f.entry, pass)
}

// checkIssueEntry checks the audit entry of the issue of pass to alice.
func checkIssueEntry(t *testing.T, e *audit.Entry, pass gate.BreakGlassPass) {
	t.Helper()

	facts := []string{
		string(e.Kind), e.Action, string(e.Namespace), string(e.Outcome), e.Object, e.ObjectID, e.Reason,
		e.Subject, e.RequestID, e.At.String(),
	}
	wantFacts := []string{
		string(audit.KindOverride), "namespace:break-gate-error", "acme", string(audit.OutcomeSuccess),
		"opentofu:acme/web", "ws-web", pass.Reason(), "alice", "req-1", now().String(),
	}

	if !slices.Equal(facts, wantFacts) {
		t.Errorf("entry = %q, want %q", facts, wantFacts)
	}

	got := map[string]string{}
	for _, c := range e.Changes {
		got[c.Key] = c.New
	}

	want := map[string]string{
		"pass.id": pass.ID(), "record.id": string(pass.Record()), "operation.kind": "lock",
		"gates.in-error": unitGate().String(),
	}
	if !maps.Equal(got, want) {
		t.Errorf("changes = %v, want %v", got, want)
	}
}

// TestIssueRefuses sends each hostile request straight to the service, as if
// the handler and the store checked nothing. Each one stores no pass.
func TestIssueRefuses(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		set  func(f *fakes, r *gatepasssvc.Request)
		want error
	}{
		"no fresh authentication": {
			func(_ *fakes, r *gatepasssvc.Request) { r.Fresh = false }, gatepasssvc.ErrNotFresh,
		},
		"no action on the namespace": {
			func(f *fakes, _ *gatepasssvc.Request) { f.allow = nil }, identity.ErrDenied,
		},
		"the action on another namespace": {
			func(f *fakes, _ *gatepasssvc.Request) {
				f.allow["namespace:break-gate-error"] = identity.NamespaceObject("globex")
			},
			identity.ErrDenied,
		},
		"the authorizer does not answer": {
			func(f *fakes, _ *gatepasssvc.Request) { f.authErr = errStoreDown }, errStoreDown,
		},
		"an access token of the person": {
			func(f *fakes, _ *gatepasssvc.Request) { f.subject.Credential = gate.CredentialAccessToken },
			gatepasssvc.ErrNotPerson,
		},
		"a service": {
			func(f *fakes, _ *gatepasssvc.Request) { f.subject.Kind = gate.PrincipalService },
			gatepasssvc.ErrNotPerson,
		},
		"an agent": {
			func(f *fakes, _ *gatepasssvc.Request) { f.subject.Kind = gate.PrincipalAgent },
			gatepasssvc.ErrNotPerson,
		},
		"a principal with no record": {
			func(f *fakes, _ *gatepasssvc.Request) { f.subject.PrincipalID = "" }, gatepasssvc.ErrNotPerson,
		},
		"the principals do not answer": {
			func(f *fakes, _ *gatepasssvc.Request) { f.subjectErr = errStoreDown }, errStoreDown,
		},
		"a record of another principal": {
			func(f *fakes, _ *gatepasssvc.Request) { f.record.Subject = "bob" }, gatepasssvc.ErrNotHolder,
		},
		"an unknown record": {
			func(f *fakes, _ *gatepasssvc.Request) { f.recordErr = gate.ErrNotFound }, gatepasssvc.ErrNoRecord,
		},
		"a store that gives a record of another namespace": {
			func(f *fakes, _ *gatepasssvc.Request) { f.record.Namespace = "globex" }, gatepasssvc.ErrNoRecord,
		},
		"a store that gives another record": {
			func(_ *fakes, r *gatepasssvc.Request) { r.Record = string(gate.NewRecordID()) }, gatepasssvc.ErrNoRecord,
		},
		"the installation as the namespace": {
			func(f *fakes, r *gatepasssvc.Request) {
				r.Namespace, f.record.Namespace = audit.ServerScope, audit.ServerScope
				f.allow["namespace:break-gate-error"] = identity.NamespaceObject(audit.ServerScope)
			},
			gate.ErrInvalid,
		},
		"a denied write": {
			func(f *fakes, _ *gatepasssvc.Request) { f.record.Result = gate.ResultDeny }, gatepasssvc.ErrNoGateInError,
		},
		"an allowed write": {
			func(f *fakes, _ *gatepasssvc.Request) { f.record.Result = gate.ResultAllow }, gatepasssvc.ErrNoGateInError,
		},
		"another decision point": {
			func(f *fakes, _ *gatepasssvc.Request) { f.record.Point = gate.PointChangeApply },
			gatepasssvc.ErrNoGateInError,
		},
		"no gate in error": {
			func(f *fakes, _ *gatepasssvc.Request) { f.record.Units[0].Gates = nil }, gatepasssvc.ErrNoGateInError,
		},
		"a gate in evaluate mode in error": {
			func(f *fakes, _ *gatepasssvc.Request) { f.record.Units[0].Gates[0].Mode = gate.ModeEvaluate },
			gatepasssvc.ErrNoGateInError,
		},
		"two units": {
			func(f *fakes, _ *gatepasssvc.Request) {
				f.record.Units = append(f.record.Units, f.record.Units[0])
			},
			gatepasssvc.ErrNoGateInError,
		},
		"a unit with no stable ID": {
			func(f *fakes, _ *gatepasssvc.Request) { f.unitID = "" }, gate.ErrInvalid,
		},
		"a unit that is gone": {
			func(f *fakes, _ *gatepasssvc.Request) { f.unitErr = gate.ErrNotFound }, gatepasssvc.ErrUnitGone,
		},
		"no fence": {
			func(f *fakes, _ *gatepasssvc.Request) { f.fenceErr = errStoreDown }, errStoreDown,
		},
		"a store that does not store": {
			func(f *fakes, _ *gatepasssvc.Request) { f.issueErr = errStoreDown }, errStoreDown,
		},
	} {
		f := newFakes(t)
		r := f.request()
		tc.set(f, &r)

		if _, err := f.issue(t, &r); !errors.Is(err, tc.want) || len(f.issued) != 0 {
			t.Errorf("%s: Issue = %v with %d passes, want %v and no pass", name, err, len(f.issued), tc.want)
		}
	}
}

// TestIssueRefusesHostileText sends hostile record IDs and reasons straight to
// the service. Each one is refused with ErrInvalid.
func TestIssueRefusesHostileText(t *testing.T) {
	t.Parallel()

	for _, id := range []string{
		"", "gdr-", "bgp-aaaaaaaaaaaaaaaaaaaa", "gdr-AAAAAAAAAAAAAAAAAAAA", "gdr-aaaaaaaaaaaaaaaaaaa\n",
		"gdr-' OR '1'='1' --aaaa", "gdr-../../../etc/passwd", "gdr-aaaaaaaaaaaaaaaaaaa\x00",
		"gdr-aaaaaaaaaaaaaaaaaaaaa", "gdr-aaaaaaaaaaaaaaaaaaa\xff",
	} {
		f := newFakes(t)
		r := f.request()
		r.Record, f.record.ID = id, gate.RecordID(id)

		if _, err := f.issue(t, &r); !errors.Is(err, gate.ErrInvalid) || len(f.issued) != 0 || f.reads != 0 {
			t.Errorf("record %q: Issue = %v with %d reads, want ErrInvalid, no read and no pass", id, err, f.reads)
		}
	}

	for _, reason := range []string{
		"", "a\nb", "a\rb", "a\x00b", "a\x1b[31m", "a\u202eb", "a\u200bb", "a\xff", strings.Repeat("a", 501),
	} {
		f := newFakes(t)
		r := f.request()
		r.Reason = reason

		if _, err := f.issue(t, &r); !errors.Is(err, gate.ErrInvalid) || len(f.issued) != 0 {
			t.Errorf("reason %.20q: Issue = %v, want ErrInvalid and no pass", reason, err)
		}
	}
}

// TestIssueForAFinalGate checks the second action: a final gate of the
// installation in error needs it on the installation, a gate that is gone reads
// as final, and a read that fails stores no pass.
func TestIssueForAFinalGate(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		final  map[gate.PolicyID]bool
		allow  bool
		down   error
		want   error
		passes bool
	}{
		"final without the action": {map[gate.PolicyID]bool{siteGate(): true}, false, nil, gatepasssvc.ErrFinalDenied, false},
		"final with the action":    {map[gate.PolicyID]bool{siteGate(): true}, true, nil, nil, true},
		"not final":                {map[gate.PolicyID]bool{siteGate(): false}, false, nil, nil, false},
		"gone without the action":  {nil, false, nil, gatepasssvc.ErrFinalDenied, false},
		"gone with the action":     {nil, true, nil, nil, true},
		"the read fails":           {nil, true, errStoreDown, errStoreDown, false},
	} {
		f := newFakes(t)
		f.final, f.gateErr = tc.final, tc.down
		f.record.Units[0].Gates = append(f.record.Units[0].Gates, inError(siteGate()))

		if tc.allow {
			f.allow["installation:break-gate-error"] = identity.ServerObject()
		}

		pass, err := f.issue(t, new(f.request()))
		if !errors.Is(err, tc.want) || (len(f.issued) == 1) != (tc.want == nil) {
			t.Errorf("%s: Issue = %v with %d passes, want %v", name, err, len(f.issued), tc.want)
		}

		if pass.PassesFinal() != tc.passes {
			t.Errorf("%s: PassesFinal = %v, want %v", name, pass.PassesFinal(), tc.passes)
		}

		if obj, ok := f.asked["installation:break-gate-error"]; ok && obj != identity.ServerObject() {
			t.Errorf("%s: the action was checked on %v, want the installation", name, obj)
		}
	}
}

// TestNewNeedsEachPort checks that a service with no value for one port does
// not start.
func TestNewNeedsEachPort(t *testing.T) {
	t.Parallel()

	for name, clearPort := range map[string]func(c *gatepasssvc.Config){
		"records":    func(c *gatepasssvc.Config) { c.Records = nil },
		"gates":      func(c *gatepasssvc.Config) { c.Gates = nil },
		"passes":     func(c *gatepasssvc.Config) { c.Passes = nil },
		"subjects":   func(c *gatepasssvc.Config) { c.Subjects = nil },
		"units":      func(c *gatepasssvc.Config) { c.Units = nil },
		"fences":     func(c *gatepasssvc.Config) { c.Fences = nil },
		"authorizer": func(c *gatepasssvc.Config) { c.Authorizer = nil },
		"now":        func(c *gatepasssvc.Config) { c.Now = nil },
	} {
		cfg := newFakes(t).config()
		clearPort(&cfg)

		if svc, err := gatepasssvc.New(cfg); svc != nil || !errors.Is(err, gatepasssvc.ErrMissingDependency) {
			t.Errorf("no %s: New = %v, %v, want ErrMissingDependency", name, svc, err)
		}
	}
}
