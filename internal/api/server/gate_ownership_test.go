package server_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

const (
	ownersDoc = `{"count":1,"approvers":{"groups":["ops"]}}`

	neverEntry = `{"if":"context.plan.available && context.plan.destroy > 0","result":"never"}`
	autoEntry  = `{"if":"context.source.kind == \"schedule\"","result":"auto"}`
)

// ownersWith returns the body of a rule in mode with the entries.
func ownersWith(mode string, entries ...string) string {
	return `{"mode":"` + mode + `","count":1,"approvers":{"groups":["ops"]},"when":[` +
		strings.Join(entries, ",") + `]}`
}

type ownershipEntryDoc struct {
	If     string `json:"if"`
	Result string `json:"result"`
}

type ownershipDoc struct {
	ID               string              `json:"id"`
	Mode             string              `json:"mode"`
	Paths            []string            `json:"paths"`
	When             []ownershipEntryDoc `json:"when"`
	Count            int                 `json:"count"`
	FreshAuthSeconds *int                `json:"freshAuthSeconds"`
	Version          int64               `json:"version"`
}

type ownershipListDoc struct {
	OwnershipRules []ownershipDoc `json:"ownershipRules"`
}

// TestOwnershipRuleRoutes follows one rule through create, read, list, a write
// with no version, a stale write, a replace and a delete at each scope level.
func TestOwnershipRuleRoutes(t *testing.T) {
	t.Parallel()

	for level, base := range pathSetScopeURLs() {
		t.Run(level, func(t *testing.T) {
			t.Parallel()

			runOwnershipLifecycle(t, base)
		})
	}
}

func runOwnershipLifecycle(t *testing.T, base string) {
	t.Helper()

	_, h := newGateHandler(t, adminGatesAndInstallation())
	item := base + "/ownership-rules/net"

	refused := func(c gateCall, status int, code string) {
		t.Helper()

		rec := serveGate(t, h, c)
		wantStatus(t, rec, status)
		wantCode(t, rec, code)
	}

	refused(gateCall{http.MethodGet, item, "", ""}, http.StatusNotFound, errcode.GateNotFound)
	refused(gateCall{http.MethodDelete, item, "", ""}, http.StatusNotFound, errcode.GateNotFound)
	refused(gateCall{http.MethodPut, item, ownersDoc, `"1"`}, http.StatusNotFound, errcode.GateNotFound)

	for _, version := range []string{`"0"`, ""} {
		rec := serveGate(t, h, gateCall{http.MethodPut, item, ownersDoc, version})
		wantStatus(t, rec, http.StatusOK)
		checkCreatedOwners(t, rec)

		if version != "" {
			wantStatus(t, serveGate(t, h, gateCall{http.MethodDelete, item, "", `"1"`}), http.StatusNoContent)
		}
	}

	update := ownersWith("evaluate", neverEntry, autoEntry)

	refused(gateCall{http.MethodPut, item, update, ""},
		http.StatusPreconditionRequired, errcode.RequestPreconditionRequired)
	refused(gateCall{http.MethodPut, item, update, `"0"`}, http.StatusConflict, errcode.GateVersionConflict)
	refused(gateCall{http.MethodPut, item, update, `"7"`}, http.StatusConflict, errcode.GateVersionConflict)
	refused(gateCall{http.MethodPut, item, update, `"x"`}, http.StatusBadRequest, errcode.RequestIfMatchInvalid)
	refused(gateCall{http.MethodDelete, item, "", ""},
		http.StatusPreconditionRequired, errcode.RequestPreconditionRequired)
	refused(gateCall{http.MethodDelete, item, "", `"7"`}, http.StatusConflict, errcode.GateVersionConflict)

	wantStatus(t, serveGate(t, h, gateCall{http.MethodPut, item, update, `"1"`}), http.StatusOK)

	var list ownershipListDoc

	decodeGateJSON(t, serveGate(t, h, gateCall{http.MethodGet, base + "/ownership-rules", "", ""}), &list)

	if len(list.OwnershipRules) != 1 || list.OwnershipRules[0].Version != 2 ||
		len(list.OwnershipRules[0].When) != 2 || list.OwnershipRules[0].When[0].Result != "never" ||
		list.OwnershipRules[0].When[1].Result != "auto" {
		t.Fatalf("list = %+v, want one rule at version 2 with the entries in order", list)
	}

	wantStatus(t, serveGate(t, h, gateCall{http.MethodDelete, item, "", `"2"`}), http.StatusNoContent)
	refused(gateCall{http.MethodGet, item, "", ""}, http.StatusNotFound, errcode.GateNotFound)
}

// checkCreatedOwners checks the answer of a new rule with the defaults.
func checkCreatedOwners(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	var created ownershipDoc

	decodeGateJSON(t, rec, &created)

	if created.ID != "net" || created.Mode != "evaluate" || created.Version != 1 || created.Paths == nil ||
		created.When == nil || created.FreshAuthSeconds != nil || rec.Header().Get("ETag") != `"1"` {
		t.Fatalf("created = %s, ETag %q; want net in evaluate mode at version 1",
			rec.Body.String(), rec.Header().Get("ETag"))
	}
}

// TestOwnershipRuleRoutesFreshStep proves which writes an access token can make.
// A refused write answers 403, keeps the rule and adds one denied entry that
// names the rule and the code. The same write works from a fresh session.
func TestOwnershipRuleRoutesFreshStep(t *testing.T) {
	t.Parallel()

	const item = gateBase + "acme/ownership-rules/net"

	for name, tt := range map[string]struct {
		seed, body string
		remove     bool
		allowed    bool
	}{
		"create with never entries":   {"", ownersWith("evaluate", neverEntry), false, true},
		"create in enforce mode":      {"", ownersWith("enforce"), false, true},
		"create with an auto entry":   {"", ownersWith("evaluate", autoEntry), false, false},
		"add a never entry":           {ownersWith("evaluate"), ownersWith("evaluate", neverEntry), false, true},
		"tighten in enforce mode":     {ownersWith("enforce"), ownersWith("enforce", neverEntry), false, false},
		"evaluate to enforce":         {ownersWith("evaluate"), ownersWith("enforce"), false, false},
		"enforce to evaluate":         {ownersWith("enforce"), ownersWith("evaluate"), false, false},
		"add an auto entry":           {ownersWith("evaluate"), ownersWith("evaluate", autoEntry), false, false},
		"auto entry moves above":      {ownersWith("evaluate", neverEntry, autoEntry), ownersWith("evaluate", autoEntry, neverEntry), false, false},
		"never entry before auto off": {ownersWith("evaluate", neverEntry, autoEntry), ownersWith("evaluate", autoEntry), false, false},
		"narrower paths": {
			ownersWith("evaluate"),
			`{"count":1,"approvers":{"groups":["ops"]},"paths":["modules/**"]}`,
			false, false,
		},
		"delete in evaluate mode": {ownersWith("evaluate"), "", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newGateEnv(t, adminGates())

			var version int64

			call := gateCall{http.MethodPut, item, tt.body, ""}
			if tt.seed != "" {
				wantStatus(t, serveGate(t, g, gateCall{http.MethodPut, item, tt.seed, ""}), http.StatusOK)

				version, call.ifMatch = 1, `"1"`
			}

			ok := http.StatusOK
			if tt.remove {
				call.method, ok = http.MethodDelete, http.StatusNoContent
			}

			rec := serveGate(t, g.env.handler, call)
			if tt.allowed {
				wantStatus(t, rec, ok)

				return
			}

			wantStatus(t, rec, http.StatusForbidden)
			wantCode(t, rec, errcode.MFAFreshStepRequired)
			checkStoredOwners(t, g, version)
			checkOwnershipRefusal(t, g, errcode.MFAFreshStepRequired+": ownership rule namespace/acme/net", "")

			wantStatus(t, serveGate(t, g, call), ok)
		})
	}
}

// checkStoredOwners checks that acme holds one rule at version, or none for 0.
func checkStoredOwners(t *testing.T, h http.Handler, version int64) {
	t.Helper()

	var list ownershipListDoc

	decodeGateJSON(t, serveGate(t, h, gateCall{http.MethodGet, gateBase + "acme/ownership-rules", "", ""}), &list)

	if version == 0 && len(list.OwnershipRules) == 0 {
		return
	}

	if len(list.OwnershipRules) != 1 || list.OwnershipRules[0].Version != version {
		t.Errorf("rules after a refused write = %+v, want version %d", list.OwnershipRules, version)
	}
}

// checkOwnershipRefusal checks that acme has one denied entry, with a reason that
// starts with want and holds cause.
func checkOwnershipRefusal(t *testing.T, g gateEnv, want, cause string) {
	t.Helper()

	var reasons []string

	entries := listNamespaceEntries(t, g.env.store, "acme")
	for i := range entries {
		if entries[i].Outcome == audit.OutcomeDenied {
			reasons = append(reasons, entries[i].Reason)
		}
	}

	if len(reasons) != 1 || !strings.HasPrefix(reasons[0], want) || !strings.Contains(reasons[0], cause) {
		t.Errorf("reasons of the denied entries = %q, want one that starts with %q and holds %q", reasons, want, cause)
	}
}

// TestOwnershipRuleRoutesStaleSession proves that a session with an old sign-in
// gets the path of a new sign-in, also when only the service knows that the
// write weakens the rule.
func TestOwnershipRuleRoutesStaleSession(t *testing.T) {
	t.Parallel()

	const item = gateBase + "acme/ownership-rules/net"

	g := newGateEnv(t, nil)
	wantStatus(t, serveGate(t, g, gateCall{http.MethodPut, item, ownersDoc, ""}), http.StatusOK)

	stale := g.env.staleSession(t)
	weaker := `{"count":1,"approvers":{"groups":["ops"]},"paths":["modules/**"]}`

	secret, err := session.ParseSecret(stale.Value)
	if err != nil {
		t.Fatalf("parse session secret: %v", err)
	}

	g.session, g.csrf = stale, session.CSRFValue(secret)

	rec := serveGate(t, g, gateCall{http.MethodPut, item, weaker, `"1"`})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "reauthenticate") {
		t.Errorf("weaker rule from a stale session = %d %s, want 403 with reauthenticate", rec.Code, rec.Body.String())
	}
}

// TestOwnershipRuleRoutesRecentSignInOnly proves that a session with a recent
// sign-in and no proof of a fresh step cannot weaken a rule. Only the service
// knows that the write weakens it, so the service runs the step check of the
// request: the time of the sign-in alone passes.
func TestOwnershipRuleRoutesRecentSignInOnly(t *testing.T) {
	t.Parallel()

	const item = gateBase + "acme/ownership-rules/net"

	g := newGateEnv(t, adminGates())
	wantStatus(t, serveGate(t, g, gateCall{http.MethodPut, item, ownersDoc, ""}), http.StatusOK)

	weaker := gateCall{http.MethodPut, item, `{"count":1,"approvers":{"groups":["ops"]},"paths":["modules/**"]}`, `"1"`}

	// The embedded handler sends no access cookie, which holds the fresh step.
	noStep := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("Authorization")
		r.AddCookie(g.session)
		r.Header.Set(apiserver.CSRFHeader, g.csrf)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		g.env.handler.Handler.ServeHTTP(w, r)
	})

	wantStatus(t, serveGate(t, noStep, weaker), http.StatusForbidden)
	checkStoredOwners(t, g, 1)
	wantStatus(t, serveGate(t, g, weaker), http.StatusOK)
}

// TestOwnershipRuleRoutesRefusals sends hostile rules from a fresh session. Each
// one answers its status and its code, stores nothing and adds one denied entry.
func TestOwnershipRuleRoutesRefusals(t *testing.T) {
	t.Parallel()

	const (
		bad     = http.StatusBadRequest
		invalid = http.StatusUnprocessableEntity
	)

	when := func(text string) string {
		return `{"count":1,"approvers":{"groups":["ops"]},"when":` + text + `}`
	}
	many := ownersWith("evaluate", slices.Repeat([]string{neverEntry}, gate.MaxOwnershipEntries+1)...)

	for name, tt := range map[string]struct {
		body   string
		status int
		code   string
		cause  string
	}{
		"no result":        {when(`[` + neverEntry + `,{"if":"true"}]`), invalid, errcode.GateInvalid, "when[1] has no result"},
		"unknown result":   {when(`[{"if":"true","result":"always"}]`), invalid, errcode.GateInvalid, "when[0]"},
		"21 entries":       {many, invalid, errcode.GateInvalid, "when has 21 entries; the limit is 20"},
		"when is a string": {when(`"true"`), invalid, errcode.GateInvalid, "when is not a list"},
		"when is an object": {
			when(`{"if":"true","result":"auto"}`), invalid, errcode.GateInvalid, "when is not a list",
		},
		"entry with an unknown field": {
			when(`[{"if":"true","result":"auto","else":"never"}]`), invalid, errcode.GateInvalid, "when is not a list",
		},
		"second policy in an entry": {
			when(`[{"if":"true }; permit (principal, action, resource) when { true","result":"auto"}]`),
			invalid, errcode.GateInvalid, "when[0]",
		},
		"hidden character": {when(`[{"if":"true \u202e","result":"never"}]`), invalid, errcode.GateInvalid, "hidden"},
		"path with a parent segment": {
			`{"count":1,"approvers":{"groups":["ops"]},"paths":["../../etc/passwd"]}`, invalid, errcode.GateInvalid, "",
		},
		"condition above 4 KiB": {
			ownersWith("evaluate", `{"if":"`+strings.Repeat("a", gate.MaxConditionBytes+1)+`","result":"never"}`),
			invalid, errcode.GateLimit, "",
		},
		"unit owners":   {`{"count":1,"approvers":{"unitOwners":true}}`, invalid, errcode.GateInvalid, ""},
		"no approvers":  {`{"count":1}`, invalid, errcode.GateInvalid, ""},
		"unknown mode":  {ownersWith("warn"), invalid, errcode.GateInvalid, "unknown mode"},
		"unknown field": {`{"count":1,"approvers":{"groups":["ops"]},"scope":"x"}`, bad, errcode.RequestBodyInvalid, ""},
		"ID in the body": {
			`{"id":"other","count":1,"approvers":{"groups":["ops"]}}`, bad, errcode.RequestBodyInvalid, "",
		},
		"body over the limit": {
			ownersWith("evaluate", `{"if":"`+strings.Repeat("a", 64*1024)+`","result":"never"}`),
			bad, errcode.RequestBodyInvalid, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newGateEnv(t, adminGates())

			rec := serveGate(t, g, gateCall{http.MethodPut, gateBase + "acme/ownership-rules/net", tt.body, ""})
			wantStatus(t, rec, tt.status)
			wantCode(t, rec, tt.code)

			if !strings.Contains(rec.Body.String(), tt.cause) {
				t.Errorf("answer = %s, want the cause %q", rec.Body.String(), tt.cause)
			}

			checkStoredOwners(t, g, 0)
			want := tt.code + ": ownership rule namespace/acme/net"
			if tt.cause != "" {
				want += ": "
			}

			checkOwnershipRefusal(t, g, want, tt.cause)
		})
	}
}

// TestOwnershipRuleRoutesAuthorization proves that a read needs the read action
// and a write the manage action, on the namespace of the path.
func TestOwnershipRuleRoutesAuthorization(t *testing.T) {
	t.Parallel()

	read, manage := identity.ActionNamespaceReadGates, identity.ActionNamespaceManageGates

	cases := map[string]struct {
		allow map[identity.Action]namespace.Name
		call  gateCall
	}{
		"list needs read": {map[identity.Action]namespace.Name{manage: "acme"}, gateCall{http.MethodGet, "", "", ""}},
		"get needs read": {
			map[identity.Action]namespace.Name{manage: "acme"},
			gateCall{http.MethodGet, "/net", "", ""},
		},
		"put needs manage": {
			map[identity.Action]namespace.Name{read: "acme"}, gateCall{http.MethodPut, "/net", ownersDoc, ""},
		},
		"delete needs manage": {
			map[identity.Action]namespace.Name{read: "acme"}, gateCall{http.MethodDelete, "/net", "", `"1"`},
		},
		"manage on another namespace": {
			map[identity.Action]namespace.Name{read: "beta", manage: "beta"},
			gateCall{http.MethodPut, "/net", ownersDoc, ""},
		},
	}

	for level, base := range gateScopeURLs() {
		for name, tt := range cases {
			t.Run(level+"/"+name, func(t *testing.T) {
				t.Parallel()

				st, h := newGateHandler(t, gateAuthorizer{allow: tt.allow})
				call := tt.call
				call.target = base + "/ownership-rules" + call.target

				rec := serveGate(t, h, call)
				wantStatus(t, rec, http.StatusForbidden)
				wantCode(t, rec, errcode.AccessDenied)

				if call.method != http.MethodGet {
					checkOneRefusalEntry(t, listNamespaceEntries(t, st, "acme"), audit.OutcomeDenied)
				}
			})
		}
	}
}

// openOwnershipConfig is a gate configuration port that asks for no fresh step.
type openOwnershipConfig struct {
	apiserver.GateConfig
}

func (openOwnershipConfig) PutOwnershipRule(
	_ context.Context, rule gate.OwnershipRule, prev int64, _ audit.Entry,
) (gate.OwnershipRule, error) {
	rule.Version = prev + 1

	return rule, nil
}

// TestOwnershipRuleRoutesStepOfTheHandler proves that the handler alone refuses
// the writes whose request shows that they need a fresh step: the service of
// this test asks for none.
func TestOwnershipRuleRoutesStepOfTheHandler(t *testing.T) {
	t.Parallel()

	g := newGateEnvWrapped(t, adminGates(), false, func(inner apiserver.GateConfig) apiserver.GateConfig {
		return openOwnershipConfig{GateConfig: inner}
	})
	item := gateBase + "acme/ownership-rules/net"

	for _, c := range []gateCall{
		{http.MethodPut, item, ownersWith("evaluate", neverEntry, autoEntry), ""},
		{http.MethodPut, item, ownersWith("enforce"), `"1"`},
	} {
		rec := serveGate(t, g.env.handler, c)
		wantStatus(t, rec, http.StatusForbidden)
		wantCode(t, rec, errcode.MFAFreshStepRequired)
	}

	// A request that only makes a rule needs the step too.
	create := putPrecondition(t, g.env.handler, item, ownersWith("evaluate", autoEntry), onlyCreate())
	wantStatus(t, create, http.StatusForbidden)
	wantCode(t, create, errcode.MFAFreshStepRequired)

	// The service of this test accepts the write that the request does not show.
	wantStatus(t, serveGate(t, g.env.handler, gateCall{http.MethodPut, item, ownersDoc, ""}), http.StatusOK)
}

// TestOwnershipEntriesRefuseASecondValue sends the text of when to its reader
// with no decode of a body before it.
func TestOwnershipEntriesRefuseASecondValue(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{`[] []`, `[` + neverEntry + `] {"if":"true"}`, `[]]`} {
		if got, err := apiserver.OwnershipEntriesForTest([]byte(raw)); !errors.Is(err, gate.ErrInvalid) {
			t.Errorf("entries of %s = %v, %v, want ErrInvalid", raw, got, err)
		}
	}
}

// TestOwnershipRuleRoutesHiddenUserOfTheHandler proves that the handler alone
// refuses a hidden character in the name of a user: the service of this test
// accepts each rule.
func TestOwnershipRuleRoutesHiddenUserOfTheHandler(t *testing.T) {
	t.Parallel()

	g := newGateEnvWrapped(t, adminGates(), false, func(inner apiserver.GateConfig) apiserver.GateConfig {
		return openOwnershipConfig{GateConfig: inner}
	})
	item := gateBase + "acme/ownership-rules/net"

	for _, name := range []string{`al\u0001ice`, `alice\u202e`, `ali\u200bce`} {
		body := `{"count":1,"approvers":{"users":["` + name + `"]}}`
		rec := serveGate(t, g, gateCall{http.MethodPut, item, body, ""})
		wantStatus(t, rec, http.StatusUnprocessableEntity)
		wantCode(t, rec, errcode.GateApproversUserInvalid)
	}
}
