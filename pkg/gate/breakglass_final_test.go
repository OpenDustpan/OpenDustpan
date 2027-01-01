package gate_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// finalGate returns a gate of the scope at that gives an error.
func finalGate(at string, final bool) swGate {
	g := newSWGate(at, "broken", bgBroken, gate.OutcomeDeny, "x")
	g.final = final

	return g
}

// checkFinalRefusal checks that err is the refusal of the gate in error, and
// that it names the action that the person lacks.
func checkFinalRefusal(t *testing.T, err error) {
	t.Helper()

	var refusal *gate.RefusalError
	if !errors.As(err, &refusal) || !errors.Is(err, gate.ErrRuleFailed) || !errors.Is(err, gate.ErrPassRefused) ||
		!slices.ContainsFunc(refusal.Messages, func(m string) bool {
			return strings.Contains(m, string(identity.ActionInstallationBreakGateError))
		}) {
		t.Errorf("refusal = %v, want gate.ErrRuleFailed that names the missing action", err)
	}
}

// bgAuthz allows each action, except for the callers that a test names: one
// that lost each break-glass action, one that lost the action of the
// installation only, and one whose grants no store can read.
type bgAuthz struct{ identity.Authorizer }

// callerOf returns the principal of a person with an access token.
func callerOf(subject string) *identity.Principal {
	return &identity.Principal{
		Subject: subject, DisplayName: "", Admin: false, TokenID: "tok-1", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: identity.CredentialAccessToken, JobID: "",
	}
}

const (
	callerNoGrant    = "no-grant"
	callerNoFinal    = "no-final-grant"
	callerUnreadable = "unreadable"
)

func (bgAuthz) Authorize(_ context.Context, p identity.Principal, a identity.Action, _ identity.Object) error {
	switch {
	case p.Subject == callerNoGrant && a == identity.ActionNamespaceBreakGateError,
		p.Subject == callerNoFinal && a == identity.ActionInstallationBreakGateError:
		return fmt.Errorf("%w: %s", identity.ErrDenied, a)
	case p.Subject == callerUnreadable:
		return errBGStoreDown
	default:
		return nil
	}
}

var errBGStoreDown = errors.New("the grant store does not answer")

// TestBreakGlassUseChecksTheGrantAgain sends a valid pass of a person who lost
// the grant after the issue. The use refuses it and keeps the pass, as if the
// issue and the pass had said nothing about the grant.
func TestBreakGlassUseChecksTheGrantAgain(t *testing.T) {
	t.Parallel()

	installation, ns := finalGate(atInstall, true), finalGate(atNamespace, false)
	cases := []struct {
		name   string
		caller string
		gate   swGate
		want   error
		unused int
	}{
		{"the grant is there", "alice", installation, nil, 0},
		{"no grant on the namespace", callerNoGrant, ns, gate.ErrRuleFailed, 1},
		{"no grant for a final gate", callerNoFinal, installation, gate.ErrRuleFailed, 1},
		{"no grant for a final gate, and none is in error", callerNoFinal, ns, nil, 0},
		{"grants that no store can read", callerUnreadable, ns, gate.ErrUnavailable, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newBGEnv(t)
			e.putGate(t, tc.gate)

			p := bgPass(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"), bgNow()).WithFinalGates()
			if err := e.store.IssueBreakGlassPass(t.Context(), p, e.fence, bgIssueEntry()); err != nil {
				t.Fatal(err)
			}

			*e.last = p.ID()
			c := e.change(t)
			c.Caller = callerOf(tc.caller)

			if _, err := e.svc.Evaluate(t.Context(), c); !errors.Is(err, tc.want) {
				t.Fatalf("Evaluate = %v, want %v", err, tc.want)
			}

			checkUnused(t, e.store, tc.unused)
		})
	}
}

// TestBreakGlassNeedsACaller sends a valid pass in a change that names no
// caller, as a new code path that forgets the caller would.
func TestBreakGlassNeedsACaller(t *testing.T) {
	t.Parallel()

	e := newBGEnv(t)
	e.putGate(t, finalGate(atNamespace, false))
	e.issue(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"))

	c := e.change(t)
	c.Caller = nil

	if _, err := e.svc.Evaluate(t.Context(), c); !errors.Is(err, gate.ErrUnavailable) {
		t.Errorf("Evaluate(no caller) = %v, want gate.ErrUnavailable", err)
	}

	checkUnused(t, e.store, 1)
}

// TestNewServiceNeedsAnAuthorizerForPasses proves that no server keeps passes
// and checks no grant at their use.
func TestNewServiceNeedsAnAuthorizerForPasses(t *testing.T) {
	t.Parallel()

	_, err := gate.NewService(gate.ServiceConfig{
		Store:     newBGEnv(t).swEnv.store,
		Engine:    swEngine{Engine: nil, fail: nil, failCheck: nil},
		Producers: nil,
		Units: idUnits{
			id: "",
		},
		Subjects:   swSubjects{},
		Fences:     swFences{nss: nil},
		Namespaces: noNamespaces,
		KindReader: fixedKind("production"),
		IsDev:      func(string) bool { return false },
		BreakGlass: newBGPasses(),
		Authorizer: nil,
		Now:        nil,
		Log:        slog.New(slog.DiscardHandler),
	})
	if !errors.Is(err, gate.ErrInvalid) {
		t.Errorf("NewService(a pass store and no authorizer) = %v, want gate.ErrInvalid", err)
	}
}

// TestRecordSaysWhenOnlyGateErrorsRefused checks the value that decides if a
// person can get a pass. A gate that matched and whose message does not render,
// and an answer that is not trusted, show errors in the record too.
func TestRecordSaysWhenOnlyGateErrorsRefused(t *testing.T) {
	t.Parallel()

	broken := finalGate(atNamespace, false)
	deny := newSWGate(atNamespace, "deny", "", gate.OutcomeDeny, "no")
	cases := []struct {
		name   string
		gates  []swGate
		engine error
		want   bool
	}{
		{"a gate in error", []swGate{broken}, nil, true},
		{"no gate", nil, nil, false},
		{"a gate in error and a deny", []swGate{broken, deny}, nil, false},
		{
			"a deny whose message does not render",
			[]swGate{newSWGate(atNamespace, "text", "", gate.OutcomeDeny, "no {{unit.nothing}}")},
			nil,
			false,
		},
		{"an engine that does not answer", []swGate{deny}, gate.ErrNoAnswer, true},
		{"an engine whose answer is not trusted", []swGate{deny}, gate.ErrUnavailable, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newBreakGlassSWEnv(t, swSetup{
				log:   slog.New(slog.DiscardHandler),
				units: idUnits{id: "ws-test-web"}, engineErr: tc.engine, checkErr: nil, wrap: nil,
				kinds: fixedKind("production"), producers: nil, breakGlass: nil, now: bgNow,
			})
			for _, g := range tc.gates {
				e.putGate(t, g)
			}

			if _, err := e.svc.Evaluate(t.Context(), swChange(t, e.fence)); (err == nil) != (len(tc.gates) == 0) {
				t.Fatalf("Evaluate = %v, want a refusal %v", err, len(tc.gates) > 0)
			}

			if got := e.newestRecord(t).OnlyGateErrors; got != tc.want {
				t.Errorf("OnlyGateErrors = %v, want %v", got, tc.want)
			}
		})
	}
}

// checkUnused checks that the store holds want passes that no write used. A
// refused use keeps the pass.
func checkUnused(t *testing.T, passes *bgPasses, want int) {
	t.Helper()

	if got := passes.unused(); got != want {
		t.Errorf("unused passes = %d, want %d", got, want)
	}
}

// TestBreakGlassFinalGateNeedsItsOwnPass sends a pass straight to the service,
// as if the issue had not checked the final gates of the installation. Only a
// pass for final gates lets the write through one. Each other gate in error
// takes both kinds of pass.
func TestBreakGlassFinalGateNeedsItsOwnPass(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		gate   swGate
		final  bool
		pass   bool
		unused int
	}{
		{"a final gate of the installation and a plain pass", finalGate(atInstall, true), false, false, 1},
		{"a final gate of the installation and a pass for it", finalGate(atInstall, true), true, true, 0},
		{"a gate of the installation that is not final", finalGate(atInstall, false), false, true, 0},
		{"a final gate of the namespace", finalGate(atNamespace, true), false, true, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newBGEnv(t)
			e.putGate(t, tc.gate)

			p := bgPass(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"), bgNow())
			if tc.final {
				p = p.WithFinalGates()
			}

			if err := e.store.IssueBreakGlassPass(t.Context(), p, e.fence, bgIssueEntry()); err != nil {
				t.Fatal(err)
			}

			*e.last = p.ID()

			_, err := e.svc.Evaluate(t.Context(), e.change(t))
			if (err == nil) != tc.pass {
				t.Fatalf("Evaluate = %v, want passed %v", err, tc.pass)
			}

			if !tc.pass {
				checkFinalRefusal(t, err)
			}

			checkUnused(t, e.store, tc.unused)
		})
	}
}

// idUnits gives each unit the stable ID id.
type idUnits struct{ id string }

func (u idUnits) Unit(_ context.Context, unit identity.Object) (gate.UnitInfo, error) {
	return gate.UnitInfo{Current: unit.WithUnitID(u.id), Collection: "", Labels: []string{}}, nil
}

// newIDEnv returns an environment whose source gives each unit the stable ID
// id, and its pass store.
func newIDEnv(t *testing.T, id string) (swEnv, *bgPasses) {
	t.Helper()

	passes := newBGPasses()
	e := newBreakGlassSWEnv(t, swSetup{
		log: slog.New(slog.DiscardHandler),
		units: idUnits{
			id: id,
		},
		engineErr: nil,
		checkErr:  nil,
		wrap:      nil,
		kinds:     fixedKind("production"),
		producers: nil,
		breakGlass: func(st *sqlite.Store) gate.BreakGlassStore {
			passes.inner = st

			return passes
		},
		now: bgNow,
	})

	return e, passes
}

// TestBreakGlassUsesTheStableIDOfTheSource checks the stable ID of the unit in
// the record and in the key of a pass. A route names a unit by its name, so the
// ID comes from the source of the unit facts. A source that gives another unit
// than the reference names fails closed.
func TestBreakGlassUsesTheStableIDOfTheSource(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		source    string
		reference string
		kind      error
		unused    int
	}{
		{"the ID of the source", "ws-test-web", "", nil, 0},
		{"the same ID in both", "ws-test-web", "ws-test-web", nil, 0},
		{"a new unit with the name of the old one", "ws-new-web", "", gate.ErrRuleFailed, 1},
		{"a source that gives another unit", "ws-other", "ws-test-web", gate.ErrUnavailable, 1},
		{"no ID at all", "", "", gate.ErrUnavailable, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e, passes := newIDEnv(t, tc.source)
			e.putGate(t, finalGate(atNamespace, false))

			p := bgPass(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"), bgNow())
			if err := passes.IssueBreakGlassPass(t.Context(), p, e.fence, bgIssueEntry()); err != nil {
				t.Fatal(err)
			}

			c := swChange(t, e.fence)
			c.Subject.PrincipalID, c.Operation, c.BreakGlass = "prn-alice", gate.OperationApply, p.ID()
			c.Caller = callerOf("alice")
			c.Units = []identity.Object{bgUnit(t, "web", "x").WithUnitID(tc.reference)}

			_, err := e.svc.Evaluate(t.Context(), c)
			if !errors.Is(err, tc.kind) {
				t.Fatalf("Evaluate = %v, want %v", err, tc.kind)
			}

			checkUnused(t, passes, tc.unused)

			if tc.kind != nil {
				return
			}

			rec := e.newestRecord(t)
			if rec.SubjectID != "prn-alice" || rec.Units[0].UnitID != "ws-test-web" {
				t.Errorf("record names %q and %q, want the stable IDs", rec.SubjectID, rec.Units[0].UnitID)
			}
		})
	}
}
