package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/gatepasssvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// errPassStoreDown is the error of a pass service whose store does not answer.
var errPassStoreDown = errors.New("dial tcp 192.0.2.9:5432: refused")

// fakePasses issues a pass for each request, or answers err.
type fakePasses struct {
	mu  sync.Mutex
	err error
	got []gatepasssvc.Request
}

func (p *fakePasses) Issue(_ context.Context, r *gatepasssvc.Request) (gate.BreakGlassPass, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.got = append(p.got, *r)

	if p.err != nil {
		return gate.BreakGlassPass{}, p.err
	}

	unit, err := identity.UnitObject("opentofu", r.Namespace, "web")
	if err != nil {
		return gate.BreakGlassPass{}, err
	}

	key, err := gate.NewBreakGlassKey("prn-alice", unit.WithUnitID("ws-web"), gate.OperationLock)
	if err != nil {
		return gate.BreakGlassPass{}, err
	}

	return gate.NewBreakGlassPass(r.Reason, key, gate.RecordID(r.Record), time.Now().UTC())
}

func (p *fakePasses) asked() []gatepasssvc.Request {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]gatepasssvc.Request(nil), p.got...)
}

const (
	passAction     = "namespace:break-gate-error"
	passSiteAction = "installation:break-gate-error"
	reasonBody     = `{"reason":"incident 42: the gate text is broken"}`
)

func passPath(record string) string {
	return gateBase + testNamespace + "/decision-records/" + record + "/break-glass"
}

// newPassEnv returns a handler whose pass service is passes. The authorizer
// denies the actions deny.
func newPassEnv(t *testing.T, passes apiserver.BreakGlassPasses, deny ...identity.Action) signInEnv {
	t.Helper()

	denied := map[identity.Action]bool{}
	for _, a := range deny {
		denied[a] = true
	}

	return newSignInEnvWith(t, signInEnvOptions{
		autoCreate: true, idempotency: false, failTempAdminRead: false, wrapGates: nil, passes: passes,
		wrapUnitLocks: nil, lockout: nil, noPolicyRoutes: false, noGateEngine: false, stored: nil,
		authz: selectiveAuthorizer{deny: denied}, hostile: nil, passwords: nil, namespaces: nil, failPolicyRead: nil,
	})
}

// passEntries returns the entries of the namespace and of the installation with
// a break action.
func passEntries(t *testing.T, e signInEnv) []audit.Entry {
	t.Helper()

	keep := func(en *audit.Entry) bool { return en.Action == passAction || en.Action == passSiteAction }

	return append(entriesOf(t, e.store, testNamespace, keep), entriesOf(t, e.store, audit.ServerScope, keep)...)
}

// TestIssueBreakGlassPassAnswersThePass checks a good request: the service gets
// the caller, the record, the reason and a fresh step, and the answer names the
// pass, the operation and the expiry.
func TestIssueBreakGlassPassAnswersThePass(t *testing.T) {
	t.Parallel()

	passes := &fakePasses{mu: sync.Mutex{}, err: nil, got: nil}
	e := newPassEnv(t, passes)
	record := string(gate.NewRecordID())

	rec := e.postWithSession(t, e.freshSignIn(t), passPath(record), reasonBody)
	wantStatus(t, rec, http.StatusCreated)

	var got struct {
		ID        string `json:"id"`
		Record    string `json:"record"`
		Operation string `json:"operation"`
		ExpiresAt string `json:"expiresAt"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}

	expires, err := time.Parse(time.RFC3339, got.ExpiresAt)
	if gate.CheckPassID(got.ID) != nil || got.Record != record || got.Operation != "lock" || err != nil ||
		time.Until(expires) > gate.BreakGlassPassWindow || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("answer = %+v, %v, want the pass of the record %s and no cache", got, err, record)
	}

	checkAsked(t, passes.asked(), record)
}

// checkAsked checks that the service got one request: the one of the person
// with a fresh step, for the record.
func checkAsked(t *testing.T, asked []gatepasssvc.Request, record string) {
	t.Helper()

	if len(asked) != 1 {
		t.Fatalf("the service got %d requests, want 1", len(asked))
	}

	r := &asked[0]
	if !r.Fresh || r.Record != record || r.Namespace != testNamespace ||
		r.Reason != "incident 42: the gate text is broken" || r.Caller.Subject == "" ||
		r.Entry.Subject != r.Caller.Subject {
		t.Errorf("the service got %+v, want the caller, the record, the reason and a fresh step", r)
	}
}

// TestIssueBreakGlassPassNeedsAFreshPerson checks that an old session and an
// access token get no pass, with one audit entry each, also when the
// installation turned the fresh step of the other routes off.
func TestIssueBreakGlassPassNeedsAFreshPerson(t *testing.T) {
	t.Parallel()

	for _, on := range []bool{true, false} {
		passes := &fakePasses{mu: sync.Mutex{}, err: nil, got: nil}
		e := newPassEnv(t, passes)
		e.freshOn.Store(on)

		target := passPath(string(gate.NewRecordID()))

		stale := e.sendWithSession(t, http.MethodPost, e.staleSession(t), target, reasonBody)
		token := serveGate(t, e.handler, gateCall{http.MethodPost, target, reasonBody, ""})

		for name, rec := range map[string]string{"stale session": stale.Body.String(), "token": token.Body.String()} {
			if !strings.Contains(rec, `"errorCode":"mfa.fresh-step-required"`) {
				t.Errorf("%s with freshAuthEnabled %v: body = %s, want mfa.fresh-step-required", name, on, rec)
			}
		}

		if stale.Code != http.StatusForbidden || token.Code != http.StatusForbidden || len(passes.asked()) != 0 {
			t.Errorf("status = %d and %d with %d issues, want 403, 403 and none",
				stale.Code, token.Code, len(passes.asked()))
		}

		if got := passEntries(t, e); len(got) != 2 || got[0].Outcome == audit.OutcomeSuccess ||
			got[1].Outcome == audit.OutcomeSuccess {
			t.Errorf("entries = %+v, want one entry for each refusal", got)
		}
	}
}

// TestIssueBreakGlassPassNeedsTheAction checks the denial of a caller without
// the action: 403, one denied entry and no call of the service.
func TestIssueBreakGlassPassNeedsTheAction(t *testing.T) {
	t.Parallel()

	passes := &fakePasses{mu: sync.Mutex{}, err: nil, got: nil}
	e := newPassEnv(t, passes, passAction)

	rec := e.postWithSession(t, e.freshSignIn(t), passPath(string(gate.NewRecordID())), reasonBody)
	wantStatus(t, rec, http.StatusForbidden)

	if len(passes.asked()) != 0 {
		t.Error("a caller without the action reached the service")
	}

	if got := passEntries(t, e); len(got) != 1 || got[0].Outcome != audit.OutcomeDenied || got[0].Action != passAction {
		t.Errorf("entries = %+v, want one denied entry of %s", got, passAction)
	}
}

// TestIssueBreakGlassPassRefusesHostileInput sends hostile record IDs and
// bodies to the handler, with a service that accepts everything. The service
// is never called, and each refusal writes one entry.
func TestIssueBreakGlassPassRefusesHostileInput(t *testing.T) {
	t.Parallel()

	good := string(gate.NewRecordID())

	for name, tc := range map[string]struct{ record, body string }{
		"another prefix":    {"bgp-aaaaaaaaaaaaaaaaaaaa", reasonBody},
		"upper case":        {strings.ToUpper(good), reasonBody},
		"too long":          {good + "a", reasonBody},
		"a line break":      {good[:len(good)-2] + "%0d%0a", reasonBody},
		"a path":            {"gdr-..%2f..%2f..%2fetc%2fpass", reasonBody},
		"SQL text":          {"gdr-%27%20OR%20%271%27=%271", reasonBody},
		"no reason":         {good, `{}`},
		"an empty reason":   {good, `{"reason":""}`},
		"a two-line reason": {good, `{"reason":"a\r\nb"}`},
		"NUL":               {good, `{"reason":"a\u0000b"}`},
		"bidi override":     {good, `{"reason":"a\u202eb"}`},
		"501 characters":    {good, `{"reason":"` + strings.Repeat("a", 501) + `"}`},
		"an unknown field":  {good, `{"reason":"ok","final":true}`},
		"a second document": {good, reasonBody + reasonBody},
		"no JSON":           {good, "reason=ok"},
		"a wrong type":      {good, `{"reason":["ok"]}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			passes := &fakePasses{mu: sync.Mutex{}, err: nil, got: nil}
			e := newPassEnv(t, passes)

			rec := e.postWithSession(t, e.freshSignIn(t), passPath(tc.record), tc.body)
			if rec.Code < http.StatusBadRequest || rec.Code >= http.StatusInternalServerError {
				t.Errorf("status = %d %s, want a refusal of the caller", rec.Code, rec.Body)
			}

			if len(passes.asked()) != 0 {
				t.Error("the hostile input reached the service")
			}

			if got := passEntries(t, e); len(got) != 1 || got[0].Outcome == audit.OutcomeSuccess {
				t.Errorf("entries = %+v, want one entry of the refusal", got)
			}
		})
	}
}

// TestIssueBreakGlassPassMapsEachRefusal checks the answer and the one audit
// entry of each refusal of the service. The text of a store never shows.
func TestIssueBreakGlassPassMapsEachRefusal(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err    error
		status int
		text   string
		action string
	}{
		"not fresh": {gatepasssvc.ErrNotFresh, http.StatusForbidden, "mfa.fresh-step-required", passAction},
		"not a person": {
			gatepasssvc.ErrNotPerson, http.StatusForbidden, "only a person in a session", passAction,
		},
		"another principal": {
			gatepasssvc.ErrNotHolder, http.StatusForbidden, "of a write of another principal", passAction,
		},
		"a final gate": {gatepasssvc.ErrFinalDenied, http.StatusForbidden, passSiteAction, passSiteAction},
		"no gate in error": {
			gatepasssvc.ErrNoGateInError, http.StatusUnprocessableEntity, "a gate in error refused", passAction,
		},
		"an unknown record": {gatepasssvc.ErrNoRecord, http.StatusNotFound, "no decision record of the namespace", passAction},
		"a store that is down": {
			errPassStoreDown, http.StatusInternalServerError, "internal", passAction,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPassEnv(t, &fakePasses{mu: sync.Mutex{}, err: tc.err, got: nil})

			rec := e.postWithSession(t, e.freshSignIn(t), passPath(string(gate.NewRecordID())), reasonBody)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.text) {
				t.Errorf("answer = %d %s, want %d with %q", rec.Code, rec.Body, tc.status, tc.text)
			}

			if strings.Contains(rec.Body.String(), "192.0.2.9") {
				t.Error("the answer holds the text of the store")
			}

			if got := passEntries(t, e); len(got) != 1 || got[0].Outcome == audit.OutcomeSuccess ||
				got[0].Action != tc.action {
				t.Errorf("entries = %+v, want one entry of the refusal of %s", got, tc.action)
			}
		})
	}
}

// TestBreakGlassPassRouteNeedsAService checks that a server whose store keeps no
// passes mounts no route.
func TestBreakGlassPassRouteNeedsAService(t *testing.T) {
	t.Parallel()

	e := newPassEnv(t, nil)

	rec := e.postWithSession(t, e.freshSignIn(t), passPath(string(gate.NewRecordID())), reasonBody)
	wantStatus(t, rec, http.StatusNotFound)
}
