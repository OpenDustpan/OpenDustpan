package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	networkSetDoc = `{"globs":["modules/net/**","guides/net-*.md"]}`
	docsSetDoc    = `{"globs":["docs/**"]}`
)

type pathSetDoc struct {
	ID      string   `json:"id"`
	Globs   []string `json:"globs"`
	Version int64    `json:"version"`
}

type pathSetListDoc struct {
	PathSets []pathSetDoc `json:"pathSets"`
}

// pathSetScopeURLs are the four scope levels of the path set routes.
func pathSetScopeURLs() map[string]string {
	out := gateScopeURLs()
	out["installation"] = installationBase

	return out
}

// TestPathSetRoutesLifecycle follows one path set through create, read, list,
// a write with no version, a stale write, a replace and a delete at each of the
// four scope levels.
func TestPathSetRoutesLifecycle(t *testing.T) {
	t.Parallel()

	for level, base := range pathSetScopeURLs() {
		t.Run(level, func(t *testing.T) {
			t.Parallel()

			runPathSetLifecycle(t, level, base)
		})
	}
}

func runPathSetLifecycle(t *testing.T, level, base string) {
	t.Helper()

	_, h := newGateHandler(t, adminGatesAndInstallation())
	item := base + "/path-sets/network"

	refused := func(c gateCall, status int, code string) {
		t.Helper()

		rec := serveGate(t, h, c)
		wantStatus(t, rec, status)
		wantCode(t, rec, code)
	}

	refused(gateCall{http.MethodGet, item, "", ""}, http.StatusNotFound, errcode.GateNotFound)
	refused(gateCall{http.MethodDelete, item, "", ""}, http.StatusNotFound, errcode.GateNotFound)
	refused(gateCall{http.MethodPut, item, networkSetDoc, `"1"`}, http.StatusNotFound, errcode.GateNotFound)

	rec := serveGate(t, h, gateCall{http.MethodPut, item, networkSetDoc, ""})
	wantStatus(t, rec, http.StatusOK)

	var created pathSetDoc

	decodeGateJSON(t, rec, &created)

	if created.ID != "network" || created.Version != 1 || rec.Header().Get("ETag") != `"1"` ||
		!slices.Equal(created.Globs, []string{"modules/net/**", "guides/net-*.md"}) {
		t.Fatalf("created = %+v, ETag %q; want network, version 1 and both globs", created, rec.Header().Get("ETag"))
	}

	for other, otherBase := range pathSetScopeURLs() {
		var list pathSetListDoc

		rec = serveGate(t, h, gateCall{http.MethodGet, otherBase + "/path-sets", "", ""})
		wantStatus(t, rec, http.StatusOK)
		decodeGateJSON(t, rec, &list)

		want := 0
		if other == level {
			want = 1
		}

		if list.PathSets == nil || len(list.PathSets) != want {
			t.Errorf("%s list = %s, want %d path sets of %s", other, rec.Body.String(), want, level)
		}
	}

	// A write that does not name the stored version changes nothing.
	refused(gateCall{http.MethodPut, item, docsSetDoc, ""},
		http.StatusPreconditionRequired, errcode.RequestPreconditionRequired)
	refused(gateCall{http.MethodPut, item, docsSetDoc, `"0"`},
		http.StatusConflict, errcode.GateVersionConflict)
	refused(gateCall{http.MethodPut, item, docsSetDoc, `"7"`},
		http.StatusConflict, errcode.GateVersionConflict)
	refused(gateCall{http.MethodPut, item, docsSetDoc, `"x"`}, http.StatusBadRequest, errcode.RequestIfMatchInvalid)
	refused(gateCall{http.MethodDelete, item, "", ""},
		http.StatusPreconditionRequired, errcode.RequestPreconditionRequired)
	refused(gateCall{http.MethodDelete, item, "", `"7"`},
		http.StatusConflict, errcode.GateVersionConflict)

	var kept pathSetDoc

	decodeGateJSON(t, serveGate(t, h, gateCall{http.MethodGet, item, "", ""}), &kept)

	if kept.Version != 1 || !slices.Equal(kept.Globs, created.Globs) {
		t.Fatalf("path set after the refused writes = %+v, want %+v", kept, created)
	}

	wantStatus(t, serveGate(t, h, gateCall{http.MethodPut, item, docsSetDoc, `"1"`}), http.StatusOK)
	wantStatus(t, serveGate(t, h, gateCall{http.MethodDelete, item, "", `"2"`}), http.StatusNoContent)
	refused(gateCall{http.MethodGet, item, "", ""}, http.StatusNotFound, errcode.GateNotFound)

	// The version 0 makes a new path set, as a missing header does.
	wantStatus(t, serveGate(t, h, gateCall{http.MethodPut, item, docsSetDoc, `"0"`}), http.StatusOK)
}

// globsDoc returns a request body with globs.
func globsDoc(t *testing.T, globs ...string) string {
	t.Helper()

	raw, err := json.Marshal(map[string][]string{"globs": globs})
	if err != nil {
		t.Fatalf("encode the globs: %v", err)
	}

	return string(raw)
}

// TestPathSetRoutesRefusals sends hostile path sets. Each one answers its status
// and its code, writes one denied entry, and stores nothing.
func TestPathSetRoutesRefusals(t *testing.T) {
	t.Parallel()

	const (
		bad     = http.StatusBadRequest
		invalid = http.StatusUnprocessableEntity
	)

	many := make([]string, 0, gate.MaxPathSetGlobs+1)
	for i := range gate.MaxPathSetGlobs + 1 {
		many = append(many, strings.Repeat("a", i+1))
	}

	tests := map[string]struct {
		id, body string
		status   int
		code     string
	}{
		"no globs":       {"x", `{"globs":[]}`, invalid, errcode.GateInvalid},
		"no field globs": {"x", `{}`, invalid, errcode.GateInvalid},
		"65 globs":       {"x", globsDoc(t, many...), invalid, errcode.GateInvalid},
		"over the byte limit": {
			"x",
			globsDoc(t, strings.Repeat("a", gate.MaxPathSetBytes+1)),
			invalid,
			errcode.GateLimit,
		},
		"parent segment":                 {"x", globsDoc(t, "../../etc/passwd"), invalid, errcode.GateInvalid},
		"absolute glob":                  {"x", globsDoc(t, "/etc/passwd"), invalid, errcode.GateInvalid},
		"backslash":                      {"x", globsDoc(t, `..\..\etc`), invalid, errcode.GateInvalid},
		"line break":                     {"x", globsDoc(t, "a\nb"), invalid, errcode.GateInvalid},
		"zero-width space":               {"x", globsDoc(t, "a\u200bb"), invalid, errcode.GateInvalid},
		"right-to-left override":         {"x", globsDoc(t, "a\u202eb"), invalid, errcode.GateInvalid},
		"repeated glob":                  {"x", globsDoc(t, "a", "a"), invalid, errcode.GateInvalid},
		"reason with line break":         {"x", `{"globs":["a"],"reason":"a\nb"}`, invalid, errcode.GateInvalid},
		"reason with a zero-width space": {"x", `{"globs":["a"],"reason":"a\u200bb"}`, invalid, errcode.GateInvalid},
		"reason with U+FFFD":             {"x", `{"globs":["a"],"reason":"a\ufffdb"}`, invalid, errcode.GateInvalid},
		"reason with an escape":          {"x", `{"globs":["a"],"reason":"a\u001bb"}`, invalid, errcode.GateInvalid},
		"upper-case ID":                  {"X", docsSetDoc, invalid, errcode.GateInvalid},
		"ID with SQL text":               {"a%27%3B--", docsSetDoc, invalid, errcode.GateInvalid},
		"ID in the body":                 {"x", `{"id":"x","globs":["a"]}`, bad, errcode.RequestBodyInvalid},
		"unknown field": {
			"x",
			`{"globs":["a"],"scope":"installation"}`,
			bad,
			errcode.RequestBodyInvalid,
		},
		"glob that is no text": {"x", `{"globs":[1]}`, bad, errcode.RequestBodyInvalid},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			st, h := newGateHandler(t, adminGates())

			rec := serveGate(t, h, gateCall{http.MethodPut, gateBase + "acme/path-sets/" + tt.id, tt.body, ""})
			wantStatus(t, rec, tt.status)
			wantCode(t, rec, tt.code)

			var list pathSetListDoc

			decodeGateJSON(t, serveGate(t, h, gateCall{http.MethodGet, gateBase + "acme/path-sets", "", ""}), &list)

			if len(list.PathSets) != 0 {
				t.Errorf("a refused write stored %+v", list.PathSets)
			}

			checkOneRefusalEntry(t, listNamespaceEntries(t, st, "acme"), audit.OutcomeDenied)
		})
	}
}

// TestPathSetCreateOnlyPut proves that If-None-Match: * makes a new path set and
// never replaces one, and that a form that the server does not take changes
// nothing. A precondition that the server ignored would hide that the caller
// asked for something else.
func TestPathSetCreateOnlyPut(t *testing.T) {
	t.Parallel()

	const target = gateBase + "acme/path-sets/once"

	st, h := newGateHandler(t, adminGates())

	none := preconditions{noneMatch: nil, match: nil}
	version := preconditions{noneMatch: []string{`"1"`}, match: nil}
	both := preconditions{noneMatch: []string{"*"}, match: []string{`"1"`}}
	zero := preconditions{noneMatch: []string{"*"}, match: []string{`"0"`}}

	for _, tt := range []struct {
		name   string
		pre    preconditions
		status int
		code   string
	}{
		{"a version before the path set exists", version, http.StatusBadRequest, errcode.RequestIfNoneMatchInvalid},
		{"both headers before the path set exists", zero, http.StatusBadRequest, errcode.RequestIfNoneMatchInvalid},
		{"a new path set", onlyCreate(), http.StatusOK, ""},
		{"a path set that exists", onlyCreate(), http.StatusPreconditionFailed, errcode.GateObjectExists},
		{"both headers", both, http.StatusBadRequest, errcode.RequestIfNoneMatchInvalid},
		{"no header", none, http.StatusPreconditionRequired, errcode.RequestPreconditionRequired},
	} {
		rec := putPrecondition(t, h, target, docsSetDoc, tt.pre)
		if rec.Code != tt.status {
			t.Fatalf("%s: status = %d, want %d: %s", tt.name, rec.Code, tt.status, rec.Body)
		}

		if tt.code != "" {
			wantCode(t, rec, tt.code)

			// The newest entry is the first one.
			entries := listNamespaceEntries(t, st, "acme")
			if len(entries) == 0 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Reason != tt.code {
				t.Errorf("%s: entries = %+v, want a denied one first with %s", tt.name, entries, tt.code)
			}
		}
	}

	read := serveGate(t, h, gateCall{http.MethodGet, target, "", ""})
	wantStatus(t, read, http.StatusOK)

	if got := read.Header().Get("ETag"); got != `"1"` {
		t.Errorf("ETag after the refused puts = %s, want version 1", got)
	}
}

// checkOneRefusalEntry checks that entries hold no path set change and one
// entry of a refused write, with outcome and the manage action.
func checkOneRefusalEntry(t *testing.T, entries []audit.Entry, outcome audit.Outcome) {
	t.Helper()

	refusals := 0

	for i := range entries {
		e := &entries[i]
		if slices.Contains([]string{
			gate.AuditSetPathSet, gate.AuditDeletePathSet,
			gate.AuditSetOwnershipRule, gate.AuditDeleteOwnershipRule,
		}, e.Action) {
			t.Errorf("a refused write has the entry %+v", e)
		}

		if e.Outcome == outcome && e.Action == string(identity.ActionNamespaceManageGates) {
			refusals++
		}
	}

	if refusals != 1 {
		t.Errorf("refusal entries = %d, want 1: %+v", refusals, entries)
	}
}

// TestPathSetScopeShadow proves that a narrower and a wider scope cannot take
// the ID of a stored path set.
func TestPathSetScopeShadow(t *testing.T) {
	t.Parallel()

	urls := pathSetScopeURLs()

	for _, tt := range []struct{ name, first, second string }{
		{"narrower scope", "installation", "unit"},
		{"wider scope", "unit", "installation"},
		{"collection under its namespace", "namespace", "collection"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, h := newGateHandler(t, adminGatesAndInstallation())
			first, second := urls[tt.first]+"/path-sets/network", urls[tt.second]+"/path-sets/network"

			wantStatus(t, serveGate(t, h, gateCall{http.MethodPut, first, networkSetDoc, ""}), http.StatusOK)

			rec := serveGate(t, h, gateCall{http.MethodPut, second, networkSetDoc, ""})
			wantStatus(t, rec, http.StatusUnprocessableEntity)
			wantCode(t, rec, errcode.GateInvalid)
			wantStatus(t, serveGate(t, h, gateCall{http.MethodGet, second, "", ""}), http.StatusNotFound)
		})
	}
}

// TestPathSetRoutesAuthorization proves that a read needs the read action and
// that a write needs the manage action on the namespace of the path. A refused
// write leaves one denied entry.
func TestPathSetRoutesAuthorization(t *testing.T) {
	t.Parallel()

	read, manage := identity.ActionNamespaceReadGates, identity.ActionNamespaceManageGates

	cases := []struct {
		name  string
		allow map[identity.Action]namespace.Name
		call  gateCall
	}{
		{"list needs read", map[identity.Action]namespace.Name{manage: "acme"}, gateCall{http.MethodGet, "", "", ""}},
		{"get needs read", map[identity.Action]namespace.Name{manage: "acme"}, gateCall{http.MethodGet, "/x", "", ""}},
		{
			"put needs manage",
			map[identity.Action]namespace.Name{read: "acme"},
			gateCall{http.MethodPut, "/x", docsSetDoc, ""},
		},
		{
			"delete needs manage",
			map[identity.Action]namespace.Name{read: "acme"},
			gateCall{http.MethodDelete, "/x", "", `"1"`},
		},
		{
			"manage on another namespace",
			map[identity.Action]namespace.Name{read: "beta", manage: "beta"},
			gateCall{http.MethodPut, "/x", docsSetDoc, ""},
		},
	}

	for level, base := range gateScopeURLs() {
		for _, tt := range cases {
			t.Run(level+"/"+tt.name, func(t *testing.T) {
				t.Parallel()

				st, h := newGateHandler(t, gateAuthorizer{allow: tt.allow})
				call := tt.call
				call.target = base + "/path-sets" + call.target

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

// TestPathSetRoutesRefuseAccessTokenWrites proves that, with the setting
// freshAuthEnabled on, an access token never
// writes a path set, and that it reads one.
func TestPathSetRoutesRefuseAccessTokenWrites(t *testing.T) {
	t.Parallel()

	g := newGateEnv(t, adminGates())
	item := gateBase + "acme/path-sets/seed"

	wantStatus(t, serveGate(t, g, gateCall{http.MethodPut, item, networkSetDoc, ""}), http.StatusOK)

	for _, c := range []gateCall{
		{http.MethodPut, item, docsSetDoc, `"1"`},
		{http.MethodPut, gateBase + "acme/path-sets/new", docsSetDoc, ""},
		{http.MethodDelete, item, "", `"1"`},
	} {
		rec := serveGate(t, g.env.handler, c)
		wantStatus(t, rec, http.StatusForbidden)
		wantCode(t, rec, errcode.MFAFreshStepRequired)
	}

	rec := serveGate(t, g.env.handler, gateCall{http.MethodGet, item, "", ""})
	wantStatus(t, rec, http.StatusOK)

	if rec.Header().Get("ETag") != `"1"` {
		t.Errorf("ETag after the refused writes = %q, want \"1\"", rec.Header().Get("ETag"))
	}
}

// TestPathSetRoutesSettingOff proves that an access token can change a path set
// while the setting freshAuthEnabled is off, and cannot while it is on.
func TestPathSetRoutesSettingOff(t *testing.T) {
	t.Parallel()

	g := newGateEnv(t, adminGates())
	put := gateCall{http.MethodPut, gateBase + "acme/path-sets/network", networkSetDoc, ""}

	wantStatus(t, serveGate(t, g.env.handler, put), http.StatusForbidden)

	g.env.handler.SetFreshPolicy(freshstep.PolicyFunc(func(context.Context) bool { return false }))
	wantStatus(t, serveGate(t, g.env.handler, put), http.StatusOK)

	put.body = strings.Replace(networkSetDoc, "{", `{"reason":"a\tb",`, 1)
	put.ifMatch = `"1"`
	wantStatus(t, serveGate(t, g.env.handler, put), http.StatusOK)

	sets := 0

	for _, e := range listNamespaceEntries(t, g.env.store, "acme") {
		if e.Action == gate.AuditSetPathSet && e.Outcome == audit.OutcomeSuccess {
			sets++
		}
	}

	if sets != 2 {
		t.Errorf("entries of a set = %d, want 2", sets)
	}
}

// TestPathSetRoutesWriteAuditEntries proves the entry of a set and of a delete.
func TestPathSetRoutesWriteAuditEntries(t *testing.T) {
	t.Parallel()

	st, h := newGateHandler(t, adminGates())
	item := gateScopeURLs()["unit"] + "/path-sets/network"

	reasons := map[string]string{gate.AuditSetPathSet: "new module", gate.AuditDeletePathSet: "module gone"}

	wantStatus(t, serveGate(t, h, gateCall{
		http.MethodPut, item, `{"globs":["modules/net/**"],"reason":"new module"}`, "",
	}), http.StatusOK)

	// A hidden character is an error of the client, not of the server.
	for _, reason := range []string{"a%0Ab", "a%1Bb", "a%E2%80%8Bb", "a%E2%80%AEb", "a%FFb"} {
		rec := serveGate(t, h, gateCall{http.MethodDelete, item + "?reason=" + reason, "", `"1"`})
		wantStatus(t, rec, http.StatusUnprocessableEntity)
		wantCode(t, rec, errcode.GateInvalid)
	}

	wantStatus(t, serveGate(t, h, gateCall{http.MethodDelete, item + "?reason=module%20gone", "", `"1"`}),
		http.StatusNoContent)

	for _, action := range []string{gate.AuditSetPathSet, gate.AuditDeletePathSet} {
		got := entriesOf(t, st, "acme", func(e *audit.Entry) bool { return e.Action == action })
		if len(got) != 1 {
			t.Fatalf("entries with the action %s = %d, want 1", action, len(got))
		}

		if want := reasons[action]; !strings.Contains(fmt.Sprintf("%+v", got[0].Changes), want) {
			t.Errorf("the changes %+v of %s do not hold the reason %q", got[0].Changes, action, want)
		}

		if e := got[0]; e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess || e.Subject == "" ||
			!strings.HasSuffix(e.Object, "/path-sets/network") {
			t.Errorf("entry = %+v, want a successful change of the path set by a subject", e)
		}
	}
}

// downPathSetStore is a gate configuration port whose write of a path set fails
// as a store that is down does.
type downPathSetStore struct {
	apiserver.GateConfig
}

func (downPathSetStore) PutPathSet(
	context.Context, gate.PathSet, int64, string, audit.Entry,
) (gate.PathSet, error) {
	return gate.PathSet{}, errGateStoreDown
}

// TestPathSetFailedWriteStoresNothing proves that a store error answers 500
// with no detail of the error, and leaves one failure entry and no path set.
func TestPathSetFailedWriteStoresNothing(t *testing.T) {
	t.Parallel()

	g := newGateEnvWrapped(t, adminGates(), false, func(inner apiserver.GateConfig) apiserver.GateConfig {
		return downPathSetStore{GateConfig: inner}
	})
	item := gateBase + "acme/path-sets/network"

	rec := serveGate(t, g, gateCall{http.MethodPut, item, networkSetDoc, ""})
	wantStatus(t, rec, http.StatusInternalServerError)

	if strings.Contains(rec.Body.String(), errGateStoreDown.Error()) {
		t.Errorf("body = %s, want no detail of the store error", rec.Body.String())
	}

	wantStatus(t, serveGate(t, g, gateCall{http.MethodGet, item, "", ""}), http.StatusNotFound)
	checkOneRefusalEntry(t, listNamespaceEntries(t, g.env.store, "acme"), audit.OutcomeFailure)
}
