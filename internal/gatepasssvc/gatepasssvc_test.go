package gatepasssvc_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/gatepasssvc"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

const (
	recordID = "gdr-a1b2c3d4e5f6g7h8i9j0"
	holderID = "prn-alice"
	unitID   = "ws-web"
	reason   = "incident 42: the gate text is broken"
)

var errDown = errors.New("store down")

func now() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 123456789, time.UTC) }

// env holds the ports of one case. A case changes one part of it.
type env struct {
	rec      gate.Record
	recErr   error
	subject  gate.Subject
	subjErr  error
	fenceErr error
	issueErr error
	policy   error
	denied   []identity.Action
	// grantErr is the answer of the grant store for a final gate.
	grantErr error

	checks []string
	pass   gate.BreakGlassPass
	entry  audit.Entry
	issued int
	asked  int
}

func (e *env) Get(context.Context, namespace.Name, gate.RecordID) (gate.Record, error) {
	return e.rec, e.recErr
}

func (e *env) IssueBreakGlassPass(
	_ context.Context, pass gate.BreakGlassPass, _ namespace.Fence, entry audit.Entry,
) error {
	if e.issueErr != nil {
		return e.issueErr
	}

	e.pass, e.entry = pass, entry
	e.issued++

	return nil
}

func (e *env) Subject(context.Context, identity.Principal) (gate.Subject, error) {
	e.asked++

	return e.subject, e.subjErr
}

func (e *env) Fence(_ context.Context, ns namespace.Name) (namespace.Fence, error) {
	return namespace.Fence{Namespace: ns, FailoverVersion: 1}, e.fenceErr
}

func (e *env) Authorize(_ context.Context, _ identity.Principal, a identity.Action, obj identity.Object) error {
	e.checks = append(e.checks, string(a)+" "+obj.String())

	if slices.Contains(e.denied, a) {
		return identity.ErrDenied
	}

	if a == identity.ActionInstallationBreakGateError {
		return e.grantErr
	}

	return nil
}

func (*env) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, errDown
}

func (e *env) Policy(context.Context) (session.Policy, error) {
	var p session.Policy

	p.FreshAuth = 5 * time.Minute

	return p, e.policy
}

// errorGate returns an enforced gate in error at scope.
func errorGate(scope gate.Scope, id gate.ID, final bool) gate.PolicyResult {
	return gate.PolicyResult{
		Policy:     gate.PolicyID{Scope: scope, ID: id},
		Version:    1,
		Mode:       gate.ModeEnforce,
		Final:      final,
		Outcome:    gate.OutcomeDeny,
		Matched:    false,
		Error:      true,
		Diagnostic: "no such key",
		Unanswered: false,
		Skipped:    false,
		BrokenBy:   "",
		Message:    "",
		Note:       "",
	}
}

func newEnv(t *testing.T) *env {
	t.Helper()

	obj, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	var facts gate.Facts

	facts.Operation.Kind = gate.OperationApply

	// A field that a pass does not read keeps its zero value.
	var e env

	e.subject.ID, e.subject.PrincipalID = "alice", holderID
	e.subject.Kind, e.subject.Credential = gate.PrincipalPerson, gate.CredentialSession

	e.rec.ID, e.rec.Point, e.rec.Namespace = recordID, gate.PointStateWrite, "acme"
	e.rec.Subject, e.rec.SubjectID, e.rec.At = "alice", holderID, now().Add(-time.Hour)
	e.rec.Change = gate.ChangeRef{Kind: gate.ChangeStateWrite, ID: ""}
	e.rec.Result, e.rec.OnlyGateErrors = gate.ResultError, true
	e.rec.Units = []gate.UnitResult{{
		Unit: gate.UnitRef{Object: obj}, UnitID: unitID, Facts: facts, Digest: "",
		Gates:  []gate.PolicyResult{errorGate(gate.NamespaceScope("acme"), "cost-cap", false)},
		Cause:  "",
		Result: gate.ResultError,
	}}

	return &e
}

func (e *env) service(t *testing.T) *gatepasssvc.Service {
	t.Helper()

	svc, err := gatepasssvc.New(gatepasssvc.Config{
		Records: e, Passes: e, Subjects: e, Fences: e, Authorizer: e, Sessions: e, Now: now,
	})
	if err != nil {
		t.Fatalf("New = %v", err)
	}

	return svc
}

func request() *gatepasssvc.Request {
	// The service sets the other fields of the entry.
	var req gatepasssvc.Request

	req.Principal.Subject, req.Principal.Kind = "alice", identity.KindPerson
	req.Namespace, req.Record, req.Reason = "acme", recordID, reason
	req.Entry.Channel, req.Entry.SourceIP = audit.ChannelAPI, "192.0.2.1"

	return &req
}

// signedIn returns the context of a console session that signed in age ago.
func signedIn(t *testing.T, age time.Duration) context.Context {
	t.Helper()

	return sessionauth.WithSession(t.Context(), sessionauth.SignIn{
		At: now().Add(-age), Provider: "corp",
		Fresh: sessionauth.FreshFact{MFAAt: time.Time{}, At: time.Time{}, Kind: session.FreshNone},
		Owner: session.Owner{
			ActiveAt: time.Time{}, DisabledAt: time.Time{}, ID: "", Subject: "", DisplayName: "",
			Kind: "", BreakGlass: false,
		},
	})
}

func TestIssueGivesOnePassForTheWriteOfTheRecord(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	got, err := e.service(t).Issue(signedIn(t, time.Minute), request())
	if err != nil {
		t.Fatalf("Issue = %v", err)
	}

	want := gate.BreakGlassKey{Holder: holderID, Namespace: "acme", UnitID: unitID, Kind: gate.OperationApply}
	if got.Pass.Key() != want {
		t.Errorf("key = %+v, want %+v", got.Pass.Key(), want)
	}

	if got.Pass != e.pass || e.issued != 1 {
		t.Errorf("the store got %+v in %d calls, want the answered pass one time", e.pass, e.issued)
	}

	if got.Pass.FinalGates() || got.Pass.Reason() != reason || got.Pass.Record() != recordID {
		t.Errorf("pass = %+v, want the reason and the record, and no final gate", got.Pass)
	}

	if at := now().Truncate(time.Millisecond); !got.Pass.IssuedAt().Equal(at) {
		t.Errorf("issued at %v, want %v", got.Pass.IssuedAt(), at)
	}

	if !slices.Equal(e.checks, []string{"namespace:break-gate-error acme"}) {
		t.Errorf("checks = %q, want the one action on the namespace", e.checks)
	}
}

func TestIssueWritesTheOverrideEntry(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	got, err := e.service(t).Issue(signedIn(t, time.Minute), request())
	if err != nil {
		t.Fatalf("Issue = %v", err)
	}

	if err := e.entry.Validate(); err != nil {
		t.Fatalf("the entry is not valid: %v", err)
	}

	if e.entry.Kind != audit.KindOverride {
		t.Errorf("kind = %s, want %s", e.entry.Kind, audit.KindOverride)
	}

	for _, f := range [][3]string{
		{"action", e.entry.Action, gate.BreakGateErrorAction},
		{"subject", e.entry.Subject, "alice"},
		{"reason", e.entry.Reason, reason},
		{"object ID", e.entry.ObjectID, unitID},
		{"object", e.entry.Object, "opentofu:acme/web"},
		{"source IP", e.entry.SourceIP, "192.0.2.1"},
	} {
		if f[1] != f[2] {
			t.Errorf("%s = %q, want %q", f[0], f[1], f[2])
		}
	}

	changes := map[string]string{}
	for _, c := range e.entry.Changes {
		changes[c.Key] = c.New
	}

	for key, want := range map[string]string{
		"pass.id": got.Pass.ID(), "record.id": recordID, "operation.kind": "apply",
	} {
		if changes[key] != want {
			t.Errorf("change %s = %v, want %s", key, changes[key], want)
		}
	}

	if !strings.Contains(changes["gates"], "cost-cap") {
		t.Errorf("change gates = %q, want the gate in error", changes["gates"])
	}
}

// refusal is one hostile case: a change of the valid request, and the error.
type refusal struct {
	name   string
	change func(e *env, r *gatepasssvc.Request)
	want   error
}

func requestRefusals() []refusal {
	text := func(s string) func(*env, *gatepasssvc.Request) {
		return func(_ *env, r *gatepasssvc.Request) { r.Reason = s }
	}
	id := func(s string) func(*env, *gatepasssvc.Request) {
		return func(_ *env, r *gatepasssvc.Request) { r.Record = s }
	}
	ns := func(s namespace.Name) func(*env, *gatepasssvc.Request) {
		return func(_ *env, r *gatepasssvc.Request) { r.Namespace = s }
	}

	return []refusal{
		{"no reason", text(""), gate.ErrInvalid},
		{"a reason with a line break", text("a\nb"), gate.ErrInvalid},
		{"a reason with invalid UTF-8", text("a\xff"), gate.ErrInvalid},
		{"a reason over the limit", text(strings.Repeat("a", 501)), gate.ErrInvalid},
		{"no record ID", id(""), gate.ErrInvalid},
		{"SQL text as the record ID", id("gdr-' OR 1=1 --"), gate.ErrInvalid},
		{"a path as the record ID", id("../../acme"), gate.ErrInvalid},
		{"no namespace", ns(""), gate.ErrInvalid},
		{"a namespace with a slash", ns("acme/x"), gate.ErrInvalid},
		{"the scope of the installation", ns(audit.ServerScope), gate.ErrInvalid},
	}
}

func callerRefusals() []refusal {
	return []refusal{
		{"an access token", func(e *env, _ *gatepasssvc.Request) {
			e.subject.Credential = gate.CredentialAccessToken
		}, gatepasssvc.ErrSignInRequired},
		{"an agent", func(e *env, _ *gatepasssvc.Request) {
			e.subject.Kind = gate.PrincipalAgent
		}, gatepasssvc.ErrSignInRequired},
		{"a service", func(e *env, _ *gatepasssvc.Request) {
			e.subject.Kind = gate.PrincipalService
		}, gatepasssvc.ErrSignInRequired},
		{"a person with no record", func(e *env, _ *gatepasssvc.Request) {
			e.subject.PrincipalID, e.rec.SubjectID = "", ""
		}, gatepasssvc.ErrSignInRequired},
		{"no grant", func(e *env, _ *gatepasssvc.Request) {
			e.denied = []identity.Action{identity.ActionNamespaceBreakGateError}
		}, identity.ErrDenied},
		{"a principal store that is down", func(e *env, _ *gatepasssvc.Request) { e.subjErr = errDown }, errDown},
		{"a session policy that is down", func(e *env, _ *gatepasssvc.Request) { e.policy = errDown }, errDown},
	}
}

func recordRefusals() []refusal {
	rec := func(change func(*gate.Record)) func(*env, *gatepasssvc.Request) {
		return func(e *env, _ *gatepasssvc.Request) { change(&e.rec) }
	}
	extra := func(mode gate.Mode, outcome gate.Outcome) func(*env, *gatepasssvc.Request) {
		return rec(func(r *gate.Record) {
			g := errorGate(gate.NamespaceScope("acme"), "no-friday", false)
			g.Mode, g.Outcome, g.Matched, g.Error, g.Diagnostic = mode, outcome, true, false, ""
			r.Units[0].Gates = append(r.Units[0].Gates, g)
		})
	}

	return []refusal{
		{"no such record", func(e *env, _ *gatepasssvc.Request) { e.recErr = gate.ErrNotFound }, gate.ErrNotFound},
		{"a record store that is down", func(e *env, _ *gatepasssvc.Request) { e.recErr = errDown }, errDown},
		{"a record of another person", rec(func(r *gate.Record) { r.SubjectID = "prn-bob" }), gate.ErrNotFound},
		{"a record with no person", rec(func(r *gate.Record) { r.SubjectID = "" }), gate.ErrNotFound},
		{"a store that gives a record of another namespace", rec(func(r *gate.Record) {
			r.Namespace = "globex"
		}), gate.ErrNotFound},
		{"a store that gives another record", rec(func(r *gate.Record) {
			r.ID = "gdr-u1v2w3x4y5z6a7b8c9d0"
		}), gate.ErrNotFound},
		{"a record of another point", rec(func(r *gate.Record) { r.Point = gate.PointChangeApply }), gate.ErrNotFound},
		{"a record of a change order", rec(func(r *gate.Record) {
			r.Change.Kind = gate.ChangeChangeOrder
		}), gate.ErrNotFound},
		{"a record of more than 24 hours ago", rec(func(r *gate.Record) {
			r.At = now().Add(-gate.BreakGlassRecordWindow - time.Second)
		}), gate.ErrRecordTooOld},
		{"a record of the future", rec(func(r *gate.Record) {
			r.At = now().Add(gate.BreakGlassClockTolerance + time.Second)
		}), gate.ErrRecordTooOld},
		{"a denied write", rec(func(r *gate.Record) { r.Result = gate.ResultDeny }), gatepasssvc.ErrNotInError},
		{"an allowed write", rec(func(r *gate.Record) { r.Result = gate.ResultAllow }), gatepasssvc.ErrNotInError},
		{"a refusal with another reason than its gates in error", rec(func(r *gate.Record) {
			r.OnlyGateErrors = false
		}), gatepasssvc.ErrNotInError},
		{"no gate in error", rec(func(r *gate.Record) { r.Units[0].Gates = nil }), gatepasssvc.ErrNotInError},
		{"a gate that denies too", extra(gate.ModeEnforce, gate.OutcomeDeny), gatepasssvc.ErrNotInError},
		{
			"a gate that needs an approval too", extra(gate.ModeEnforce, gate.ApprovalOutcome("finance")),
			gatepasssvc.ErrNotInError,
		},
		{"no unit", rec(func(r *gate.Record) { r.Units = nil }), gatepasssvc.ErrNotInError},
		{"two units", rec(func(r *gate.Record) { r.Units = append(r.Units, r.Units[0]) }), gatepasssvc.ErrNotInError},
		{"a unit with no stable ID", rec(func(r *gate.Record) { r.Units[0].UnitID = "" }), gatepasssvc.ErrNotInError},
		{"no operation kind", rec(func(r *gate.Record) {
			r.Units[0].Facts.Operation.Kind = ""
		}), gatepasssvc.ErrNotInError},
	}
}

// TestIssueRefuses is the hostile table of the service. Each case changes one
// part of a request that gets a pass, and gets none.
func TestIssueRefuses(t *testing.T) {
	t.Parallel()

	cases := slices.Concat(requestRefusals(), callerRefusals(), recordRefusals(), []refusal{
		{"a fence that is not available", func(e *env, _ *gatepasssvc.Request) { e.fenceErr = errDown }, errDown},
		{"a store that has a pass of the record", func(e *env, _ *gatepasssvc.Request) {
			e.issueErr = gate.ErrPassIssued
		}, gate.ErrPassIssued},
		{"a pass store that is down", func(e *env, _ *gatepasssvc.Request) { e.issueErr = errDown }, errDown},
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e, req := newEnv(t), request()
			tc.change(e, req)

			_, err := e.service(t).Issue(signedIn(t, time.Minute), req)
			if !errors.Is(err, tc.want) {
				t.Errorf("Issue = %v, want %v", err, tc.want)
			}

			if e.issued != 0 {
				t.Error("a refused request issued a pass")
			}
		})
	}
}

// TestIssueParsesBeforeItReads proves that a request that is not valid reaches
// no port: the parse alone refuses it, not a check of a later step.
func TestIssueParsesBeforeItReads(t *testing.T) {
	t.Parallel()

	for _, tc := range requestRefusals() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e, req := newEnv(t), request()
			tc.change(e, req)

			if _, err := e.service(t).Issue(signedIn(t, time.Minute), req); !errors.Is(err, tc.want) {
				t.Errorf("Issue = %v, want %v", err, tc.want)
			}

			if e.asked != 0 || len(e.checks) != 0 {
				t.Errorf("the request reached %d subject reads and the checks %q, want none", e.asked, e.checks)
			}
		})
	}
}

// TestIssueNeedsAFreshSession checks the sign-in of the session. The session
// and its age are always needed: no setting turns the check off.
func TestIssueNeedsAFreshSession(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ctx  func(t *testing.T) context.Context
		want error
	}{
		{
			"in the window",
			func(t *testing.T) context.Context { t.Helper(); return signedIn(t, time.Minute) },
			nil,
		},
		{"too old", func(t *testing.T) context.Context {
			t.Helper()

			return signedIn(t, 6*time.Minute)
		}, gatepasssvc.ErrStaleSignIn},
		{"in the future", func(t *testing.T) context.Context {
			t.Helper()

			return signedIn(t, -time.Minute)
		}, gatepasssvc.ErrStaleSignIn},
		{"much too old", func(t *testing.T) context.Context {
			t.Helper()

			return signedIn(t, time.Hour)
		}, gatepasssvc.ErrStaleSignIn},
		{"no session", func(t *testing.T) context.Context {
			t.Helper()

			return t.Context()
		}, gatepasssvc.ErrSignInRequired},
		{"a session with no sign-in time", func(t *testing.T) context.Context {
			t.Helper()

			return sessionauth.WithSession(t.Context(), sessionauth.SignIn{
				At: time.Time{}, Provider: "",
				Fresh: sessionauth.FreshFact{MFAAt: time.Time{}, At: time.Time{}, Kind: session.FreshNone},
				Owner: session.Owner{
					ActiveAt: time.Time{}, DisabledAt: time.Time{}, ID: "", Subject: "", DisplayName: "",
					Kind: "", BreakGlass: false,
				},
			})
		}, gatepasssvc.ErrStaleSignIn},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t)

			_, err := e.service(t).Issue(tc.ctx(t), request())
			if !errors.Is(err, tc.want) {
				t.Errorf("Issue = %v, want %v", err, tc.want)
			}

			if (e.issued == 1) != (tc.want == nil) {
				t.Errorf("issued %d passes with the error %v", e.issued, err)
			}
		})
	}
}

// TestIssueNeedsASessionBeforeTheGrant proves that a caller with no session
// mark is refused before the service asks for a grant. The check of the age of
// the sign-in comes later, so it cannot be the check that refused.
func TestIssueNeedsASessionBeforeTheGrant(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	_, err := e.service(t).Issue(t.Context(), request())
	if !errors.Is(err, gatepasssvc.ErrSignInRequired) || len(e.checks) != 0 {
		t.Errorf("Issue = %v after the checks %q, want ErrSignInRequired and no check", err, e.checks)
	}
}

// TestIssueForAFinalGate checks that a final gate of the installation in error
// needs the action of the installation too.
func TestIssueForAFinalGate(t *testing.T) {
	t.Parallel()

	final := errorGate(gate.InstallationScope(), "no-public", true)

	e := newEnv(t)
	e.rec.Units[0].Gates = append(e.rec.Units[0].Gates, final)
	e.denied = []identity.Action{identity.ActionInstallationBreakGateError}

	_, err := e.service(t).Issue(signedIn(t, time.Minute), request())
	if !errors.Is(err, gatepasssvc.ErrFinalGate) || !errors.Is(err, identity.ErrDenied) || e.issued != 0 {
		t.Errorf(
			"Issue with no action of the installation = %v and %d passes, want ErrFinalGate and none",
			err,
			e.issued,
		)
	}

	e.denied, e.checks = nil, nil

	got, err := e.service(t).Issue(signedIn(t, time.Minute), request())
	if err != nil || !got.Pass.FinalGates() || !e.pass.FinalGates() {
		t.Errorf("Issue = %+v, %v, want a pass for final gates", got, err)
	}

	want := []string{
		"namespace:break-gate-error acme", "installation:break-gate-error " + identity.ServerObject().String(),
	}
	if !slices.Equal(e.checks, want) {
		t.Errorf("checks = %q, want %q", e.checks, want)
	}
}

// TestIssueForUnansweredGates checks that only the record of a write that the
// engine did not answer for gives a pass for unanswered gates.
func TestIssueForUnansweredGates(t *testing.T) {
	t.Parallel()

	for _, unanswered := range []bool{false, true} {
		e := newEnv(t)
		e.rec.Units[0].Gates[0].Unanswered = unanswered

		got, err := e.service(t).Issue(signedIn(t, time.Minute), request())
		if err != nil || got.Pass.UnansweredGates() != unanswered || e.pass.UnansweredGates() != unanswered {
			t.Errorf("Issue = %+v, %v, want a pass for unanswered gates %v", got, err, unanswered)
		}

		want := ""
		if unanswered {
			want = e.rec.Units[0].Gates[0].Policy.String()
		}

		for key, value := range map[string]string{
			"gates.unanswered": want, "pass.unansweredGates": strconv.FormatBool(unanswered),
		} {
			if !slices.ContainsFunc(e.entry.Changes, func(c audit.Change) bool {
				return c.Key == key && c.New == value
			}) {
				t.Errorf("changes = %+v, want %s %q", e.entry.Changes, key, value)
			}
		}
	}
}

// TestIssueForAFinalGateFailsClosed checks that an error of the grant store is
// no grant: the issue gives no pass.
func TestIssueForAFinalGateFailsClosed(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.rec.Units[0].Gates = append(e.rec.Units[0].Gates, errorGate(gate.InstallationScope(), "no-public", true))
	e.grantErr = errDown

	_, err := e.service(t).Issue(signedIn(t, time.Minute), request())
	if !errors.Is(err, errDown) || e.issued != 0 {
		t.Errorf("Issue = %v and %d passes, want the error of the store and none", err, e.issued)
	}
}

func TestNewNeedsEachPort(t *testing.T) {
	t.Parallel()

	var empty gatepasssvc.Config

	if _, err := gatepasssvc.New(empty); !errors.Is(err, gatepasssvc.ErrMissingDependency) {
		t.Errorf("New = %v, want ErrMissingDependency", err)
	}
}
