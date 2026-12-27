package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/accesstoken/accesstokentest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

type reviewRowDoc struct {
	Via               *reviewViaDoc `json:"via"`
	LastAccessTracked *bool         `json:"lastAccessTracked"`
	LastAccessAtMs    *int64        `json:"lastAccessAtMs"`
	Subject           string        `json:"subject"`
	SubjectName       string        `json:"subjectName"`
	Holder            string        `json:"holder"`
	Role              string        `json:"role"`
	Object            string        `json:"object"`
	ObjectState       string        `json:"objectState"`
	InheritedFrom     string        `json:"inheritedFrom"`
	CanGrantAccess    bool          `json:"canGrantAccess"`
}

type reviewViaDoc struct {
	Group  string `json:"group"`
	Member string `json:"member"`
}

type reviewDoc struct {
	Total      *int64         `json:"total"`
	AsOfMs     *int64         `json:"asOfMs"`
	Grants     []reviewRowDoc `json:"grants"`
	NextCursor string         `json:"nextCursor"`
}

// callerGrantsDoc is one page of the grants of the caller.
type callerGrantsDoc struct {
	Total         *int64         `json:"total"`
	AsOfMs        *int64         `json:"asOfMs"`
	Grants        []reviewRowDoc `json:"grants"`
	NextPageToken string         `json:"nextPageToken"`
}

type accessDoc struct {
	Object  string     `json:"object"`
	Actions []string   `json:"actions"`
	Grants  []grantDoc `json:"grants"`
}

type accessObjectDoc struct {
	Object string `json:"object"`
	Kind   string `json:"kind"`
}

type accessObjectsDoc struct {
	Objects       []accessObjectDoc `json:"objects"`
	Action        string            `json:"action"`
	NextPageToken string            `json:"nextPageToken"`
	Total         int64             `json:"total"`
	All           bool              `json:"all"`
}

// TestReviewScopesAndActions reads the exports as callers with grants: the
// namespace admin reads its namespace with the installation grant that
// gives data access, and not the operator grant. Only a holder of
// server:read-access reads the export of the installation.
func TestReviewScopesAndActions(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	var ns reviewDoc
	f.as(t, "alice", apiCall{http.MethodGet, "/api/dustpan/v1/namespaces/acme/access-review", "", http.StatusOK}, &ns)

	got := make([]string, 0, len(ns.Grants))
	for _, g := range ns.Grants {
		got = append(got, fmt.Sprintf("%s%s %s %s <%s grant=%t", g.Subject, g.Holder, g.Role, g.Object,
			g.InheritedFrom, g.CanGrantAccess))
	}

	slices.Sort(got)

	// The bootstrap admin token holds every action with no grant. An account
	// administrator and a namespace admin can both change who has access.
	// The agent reaper holds a server action through its grant on @server and
	// a namespace action through its own grant on the namespace. Its grant on
	// @server holds no namespace action, so the review of acme does not list
	// it. The fixture seeds acme with no grant of the housekeeping principals;
	// checkAgentReaperRows reads both grants of the agent reaper.
	want := []string{
		"bootstrap admin token admin @server <@server grant=true",
		"principal:prn-alice admin acme < grant=true",
		"principal:prn-ann account-administrator @server <@server grant=true",
	}
	if !slices.Equal(got, want) || ns.Total == nil || *ns.Total != int64(len(want)) || ns.AsOfMs == nil {
		t.Fatalf("export of acme = %q (total %v, as of %v), want %q", got, ns.Total, ns.AsOfMs, want)
	}

	checkTrackedRows(t, ns.Grants)

	for _, c := range []struct {
		subject string
		path    string
		want    int
	}{
		{"alice", "/api/dustpan/v1/access-review", http.StatusForbidden},
		{"olga", "/api/dustpan/v1/access-review", http.StatusForbidden},
		{"olga", "/api/dustpan/v1/namespaces/acme/access-review", http.StatusForbidden},
		{"bob", "/api/dustpan/v1/namespaces/acme/access-review", http.StatusForbidden},
		{"ann", "/api/dustpan/v1/access-review", http.StatusOK},
		{"ann", "/api/dustpan/v1/namespaces/acme/access-review?subject=principal:prn-olga", http.StatusOK},
	} {
		f.as(t, c.subject, apiCall{http.MethodGet, c.path, "", c.want}, nil)
	}

	var all reviewDoc
	f.as(t, "ann", apiCall{http.MethodGet, "/api/dustpan/v1/access-review", "", http.StatusOK}, &all)

	// The total is the 4 fixture rows and the grants of the housekeeping
	// principals on the installation.
	if want := int64(4 + seededInstallationGrants()); all.Total == nil || *all.Total != want {
		t.Fatalf(
			"export of the installation = %+v, want the 3 seeded grants, the bootstrap admin and %d install grants",
			all, seededInstallationGrants(),
		)
	}

	f.as(t, "ann", apiCall{
		http.MethodGet,
		"/api/dustpan/v1/namespaces/acme/collections/payments/access-review",
		"",
		http.StatusNotImplemented,
	}, nil)
	f.as(t, "ann", apiCall{
		http.MethodGet, "/api/dustpan/v1/access-review?expand=everyone", "", http.StatusBadRequest,
	}, nil)

	// The export moved under the prefix of the tool-neutral REST API with no
	// alias: each old path answers 404.
	for _, old := range []string{
		"/api/server/access-review",
		"/api/server/namespaces/acme/access-review",
		"/api/server/namespaces/acme/collections/payments/access-review",
		"/api/server/namespaces/acme/unit-access-review?tool=pulumi&unit=web",
		"/api/server/principals/prn-deploy/access-review",
	} {
		f.as(t, "ann", apiCall{http.MethodGet, old, "", http.StatusNotFound}, nil)
	}

	checkAgentReaperRows(t, f)
}

// seededInstallationGrants returns the count of the grants that the baseline
// seeds on @server: one for each housekeeping purpose that acts on the
// installation.
func seededInstallationGrants() int {
	n := 0

	for _, p := range principal.HousekeepingPurposes() {
		if p.ActsOnInstallation() {
			n++
		}
	}

	return n
}

// checkAgentReaperRows creates the namespace gamma and checks the two grants
// of the agent reaper: the installation review lists its grant of the reveal
// sweep on @server and its grant of the run reaper on gamma, and the review
// of gamma lists only the grant on gamma.
func checkAgentReaperRows(t *testing.T, f accessFixture) {
	t.Helper()

	f.as(t, "ann", apiCall{http.MethodPost, "/api/server/namespaces", `{"name":"gamma"}`, http.StatusCreated}, nil)

	const subject = "principal:prn-housekeeping-agent-reaper"

	onServer := subject + " " + access.RoleHousekeepingAgentRevealSweep + " @server"
	onGamma := subject + " " + access.RoleHousekeepingAgentRunReaper + " gamma"

	for _, c := range []struct {
		path string
		want []string
	}{
		{"/api/dustpan/v1/access-review", []string{onServer, onGamma}},
		{"/api/dustpan/v1/namespaces/gamma/access-review", []string{onGamma}},
	} {
		var doc reviewDoc
		f.as(t, "ann", apiCall{http.MethodGet, c.path + "?subject=" + subject, "", http.StatusOK}, &doc)

		got := make([]string, 0, len(doc.Grants))
		for i := range doc.Grants {
			got = append(got, doc.Grants[i].Subject+" "+doc.Grants[i].Role+" "+doc.Grants[i].Object)
		}

		slices.Sort(got)

		if !slices.Equal(got, c.want) {
			t.Errorf("review %s of the agent reaper = %q, want %q", c.path, got, c.want)
		}
	}
}

// checkTrackedRows checks that each principal row says that the last
// access is tracked with no last access time, that a group row and a
// bootstrap row carry neither field, and that every object is live.
func checkTrackedRows(t *testing.T, rows []reviewRowDoc) {
	t.Helper()

	for i := range rows {
		g := &rows[i]

		tracked := g.LastAccessTracked != nil && *g.LastAccessTracked
		if g.LastAccessAtMs != nil || tracked != (g.Holder == "") || g.ObjectState != access.ObjectLive {
			t.Fatalf(
				"row %+v: want lastAccessTracked true on a principal row, no lastAccessAtMs, and a live object",
				g,
			)
		}
	}
}

// TestReviewWritesAnAuditEntry checks that each export request writes one
// entry of the kind read-access (ADR 52, decision 13): in @server for the
// installation, in the namespace for a namespace export. A read of the
// access of the caller writes none.
func TestReviewWritesAnAuditEntry(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	latest := func(scope string) audit.Entry {
		listing, err := f.store.List(t.Context(), namespace.Name(scope), audit.Page{Size: 1, Before: 0})
		if err != nil || len(listing.Entries) != 1 {
			t.Fatalf("list %s entries: %v", scope, err)
		}

		return listing.Entries[0]
	}

	f.as(t, "ann", apiCall{http.MethodGet, "/api/dustpan/v1/access-review?from=0&to=60000", "", http.StatusOK}, nil)

	if e := latest("@server"); !isReadAccess(e, "ann", "server:read-access") ||
		e.Object != "access-review @server history 0-60000" {
		t.Fatalf("entry of the installation export = %+v", e)
	}

	f.as(t, "alice", apiCall{
		http.MethodGet, "/api/dustpan/v1/namespaces/acme/access-review?subject=principal:prn-bob&expand=members", "",
		http.StatusOK,
	}, nil)

	if e := latest("acme"); !isReadAccess(e, "alice", "namespace:read-access") ||
		!strings.HasPrefix(e.Object, "access-review acme snapshot asOf=") ||
		!strings.HasSuffix(e.Object, " subject=principal:prn-bob expand=members") {
		t.Fatalf("entry of the namespace export = %+v", e)
	}

	before := latest("@server")

	f.as(t, "alice", apiCall{http.MethodGet, "/api/dustpan/v1/me/access?object=acme", "", http.StatusOK}, nil)

	if after := latest("@server"); after.Sequence != before.Sequence {
		t.Fatalf("caller access wrote %+v, want no entry", after)
	}
}

// isReadAccess reports whether e is a read-access entry of subject with the
// action action.
func isReadAccess(e audit.Entry, subject, action string) bool {
	return e.Kind == audit.KindReadAccess && e.Subject == subject && e.Action == action
}

// TestReviewPagesOneSnapshot reads an export in pages: the first page
// answers the total and the time of the snapshot, the next pages keep that
// time and answer no total.
func TestReviewPagesOneSnapshot(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	var first reviewDoc
	f.as(t, "ann", apiCall{http.MethodGet, "/api/dustpan/v1/access-review?limit=2", "", http.StatusOK}, &first)

	// The bootstrap row counts inside the limit. The total is the 4 fixture
	// rows and the grants of the housekeeping principals on the installation.
	total := int64(4 + seededInstallationGrants())
	if first.Total == nil || *first.Total != total || first.AsOfMs == nil || first.NextCursor == "" ||
		len(first.Grants) != 2 || first.Grants[0].Holder != access.BootstrapHolder {
		t.Fatalf("first page = %+v, want the bootstrap row, one more grant, a total and a time", first)
	}

	var next reviewDoc
	f.as(t, "ann", apiCall{
		http.MethodGet, "/api/dustpan/v1/access-review?limit=2&cursor=" + first.NextCursor, "", http.StatusOK,
	}, &next)

	if next.Total != nil || next.AsOfMs == nil || *next.AsOfMs != *first.AsOfMs || len(next.Grants) != 2 {
		t.Fatalf("second page = %+v, want 2 grants, no total, and the time of the first page", next)
	}
}

// TestCallerAccess reads the access of callers with and without grants.
func TestCallerAccess(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	var one accessDoc
	f.as(t, "alice", apiCall{http.MethodGet, "/api/dustpan/v1/me/access?object=acme", "", http.StatusOK}, &one)

	if one.Object != "acme" || !slices.Contains(one.Actions, "namespace:read-access") ||
		len(one.Grants) != 1 || one.Grants[0].Role != "admin" {
		t.Fatalf("access of alice on acme = %+v, want the admin grant and its actions", one)
	}

	var none accessDoc
	f.as(t, "bob", apiCall{http.MethodGet, "/api/dustpan/v1/me/access?object=acme", "", http.StatusOK}, &none)

	if len(none.Actions) != 0 || len(none.Grants) != 0 {
		t.Fatalf("access of bob on acme = %+v, want none", none)
	}

	for _, c := range []struct {
		subject, query string
		want           string
	}{
		{"alice", "type=unit", "unit:read [acme:namespace] all=false total=1"},
		{"alice", "type=namespace&action=namespace:read-access", "namespace:read-access [acme:namespace] all=false total=1"},
		{"olga", "type=namespace", "namespace:read [] all=false total=0"},
		{"ann", "type=collection", "collection:read [] all=true total=0"},
		{"bob", "type=unit", "unit:read [] all=false total=0"},
	} {
		var page accessObjectsDoc
		f.as(t, c.subject, apiCall{
			http.MethodGet, "/api/dustpan/v1/me/access/objects?" + c.query, "", http.StatusOK,
		}, &page)

		objs := make([]string, 0, len(page.Objects))
		for _, o := range page.Objects {
			objs = append(objs, o.Object+":"+o.Kind)
		}

		got := fmt.Sprintf("%s [%s] all=%t total=%d", page.Action, strings.Join(objs, " "), page.All, page.Total)
		if got != c.want {
			t.Fatalf("access of %s by %s = %q, want %q", c.subject, c.query, got, c.want)
		}
	}

	for _, path := range []string{
		"/api/dustpan/v1/me/access",
		"/api/dustpan/v1/me/access?object=acme&type=unit",
		"/api/dustpan/v1/me/access?type=unit",
		"/api/dustpan/v1/me/access/objects",
		"/api/dustpan/v1/me/access/objects?object=acme",
		"/api/dustpan/v1/me/access/objects?type=group",
		"/api/dustpan/v1/me/access/objects?type=unit&action=nope",
		"/api/dustpan/v1/me/access/objects?type=unit&pageSize=0",
		"/api/dustpan/v1/me/access/objects?type=unit&limit=1",
		"/api/dustpan/v1/me/access/objects?type=unit&cursor=x",
	} {
		f.as(t, "alice", apiCall{http.MethodGet, path, "", http.StatusBadRequest}, nil)
	}
}

// grantedByDoc, missingActionDoc and callerAccessFullDoc decode the access
// of the caller with the roles that give each missing action.
type grantedByDoc struct {
	BuiltInRoles []string `json:"builtInRoles"`
	CustomRoles  []string `json:"customRoles"`
}

type missingActionDoc struct {
	Action    string       `json:"action"`
	GrantedBy grantedByDoc `json:"grantedBy"`
}

type callerAccessFullDoc struct {
	Object         string             `json:"object"`
	Actions        []string           `json:"actions"`
	Grants         []grantDoc         `json:"grants"`
	MissingActions []missingActionDoc `json:"missingActions"`
}

// TestCallerAccessGrantedBy reads the access of a caller without grants on
// acme: the missing unit:read-secrets lists the built-in roles that give it
// and the custom role that gives it. The bootstrap admin holds every action
// and misses none.
func TestCallerAccessGrantedBy(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	var revealer roleDoc
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/roles", `{"name":"secret-revealer","actions":["unit:read-secrets"]}`,
		http.StatusCreated,
	}, &revealer)

	f.seed(t, "erin", "", identity.Object{})

	// unit:read-secrets is missing for the caller. The built-in roles
	// that hold it are secret-viewer, writer, maintainer, admin,
	// account-administrator and site-administrator, in catalog order.
	wantBuiltIn := []string{
		"secret-viewer", "writer", "maintainer", "admin",
		"account-administrator", "site-administrator",
	}

	got := callerMissing(t, f, "erin", "acme")
	if len(got.Actions) != 0 || len(got.Grants) != 0 || got.Object != "acme" {
		t.Fatalf("access of erin = %+v, want no action and no grant on acme", got)
	}

	checkGrantedBy(t, got, grantedByWant{
		action: "unit:read-secrets", builtIn: wantBuiltIn, custom: []string{revealer.ID},
	})

	var admin callerAccessFullDoc
	f.as(t, "admin", apiCall{http.MethodGet, "/api/dustpan/v1/me/access?object=acme", "", http.StatusOK}, &admin)

	if len(admin.MissingActions) != 0 {
		t.Fatalf("missing actions of the bootstrap admin = %+v, want none", admin.MissingActions)
	}
}

// callerMissing reads the access of subject on object.
func callerMissing(t *testing.T, f accessFixture, subject, object string) callerAccessFullDoc {
	t.Helper()

	var got callerAccessFullDoc
	f.as(t, subject, apiCall{
		http.MethodGet, "/api/dustpan/v1/me/access?object=" + object, "", http.StatusOK,
	}, &got)

	return got
}

// grantedByWant is one expected missing action: its built-in roles and its
// custom roles.
type grantedByWant struct {
	action  string
	builtIn []string
	custom  []string
}

// customOnlyActions returns the actions that no built-in role gives, so that
// an administrator gives them with a custom role on purpose.
func customOnlyActions() []string {
	return []string{
		string(identity.ActionNamespaceBreakGateError), string(identity.ActionInstallationBreakGateError),
	}
}

// checkGrantedBy checks the missing action of got against want. It also
// checks that every missing action is sorted and lists at least one built-in
// role, except the actions that only a custom role gives.
func checkGrantedBy(t *testing.T, got callerAccessFullDoc, want grantedByWant) {
	t.Helper()

	if len(got.MissingActions) == 0 {
		t.Fatalf("missing actions on %s = none, want %s", got.Object, want.action)
	}

	names := make([]string, 0, len(got.MissingActions))

	for i := range got.MissingActions {
		m := &got.MissingActions[i]
		names = append(names, m.Action)

		if none := len(m.GrantedBy.BuiltInRoles) == 0; none != slices.Contains(customOnlyActions(), m.Action) {
			t.Errorf("missing %s lists the built-in roles %q", m.Action, m.GrantedBy.BuiltInRoles)
		}

		if m.Action != want.action {
			continue
		}

		if !slices.Equal(m.GrantedBy.BuiltInRoles, want.builtIn) ||
			!slices.Equal(m.GrantedBy.CustomRoles, want.custom) {
			t.Errorf(
				"missing %s = built-in %q custom %q, want built-in %q custom %q",
				m.Action, m.GrantedBy.BuiltInRoles, m.GrantedBy.CustomRoles, want.builtIn, want.custom,
			)
		}
	}

	if !slices.IsSorted(names) {
		t.Errorf("missing actions = %q, want sorted", names)
	}

	for _, self := range []string{"caller:read", "role:read", "token:manage-own"} {
		if slices.Contains(names, self) {
			t.Errorf("missing actions = %q, want no self action %s", names, self)
		}
	}
}

// TestCallerGrants reads the grants of callers: bob holds a grant of his
// own and one through a group, read one row a page.
func TestCallerGrants(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	seedOpsGrants(t, f)

	var got []string

	path := "/api/dustpan/v1/me/grants?pageSize=1"

	for page := 0; path != ""; page++ {
		var doc callerGrantsDoc
		f.as(t, "bob", apiCall{http.MethodGet, path, "", http.StatusOK}, &doc)

		if (page == 0) != (doc.Total != nil) || (doc.Total != nil && *doc.Total != 2) || doc.AsOfMs == nil {
			t.Fatalf("page %d = %+v, want a total of 2 on the first page only, and a time", page, doc)
		}

		got = append(got, callerGrantRows(doc)...)

		path = ""
		if doc.NextPageToken != "" {
			path = "/api/dustpan/v1/me/grants?pageSize=1&pageToken=" + doc.NextPageToken
		}
	}

	want := []string{
		"principal:prn-bob bob viewer acme",
		"group:grp-ops#member ops installation-operator @server via group:grp-ops#member principal:prn-bob",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("grants of bob = %q, want %q", got, want)
	}
}

// TestCallerGrantsOfOtherCallers reads the grants of olga, who holds one,
// and of the bootstrap admin, who holds none.
func TestCallerGrantsOfOtherCallers(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	for subject, rows := range map[string]int{"olga": 1, "admin": 0} {
		var doc callerGrantsDoc
		f.as(t, subject, apiCall{http.MethodGet, "/api/dustpan/v1/me/grants", "", http.StatusOK}, &doc)

		if doc.Total == nil || *doc.Total != int64(rows) || len(doc.Grants) != rows || doc.NextPageToken != "" {
			t.Fatalf("grants of %s = %+v, want %d", subject, doc, rows)
		}
	}
}

// TestCallerGrantsRefusals sends the queries that the caller grants
// refuse. A cursor of one caller does not page the grants of another.
func TestCallerGrantsRefusals(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	seedOpsGrants(t, f)

	var first callerGrantsDoc
	f.as(t, "bob", apiCall{http.MethodGet, "/api/dustpan/v1/me/grants?pageSize=1", "", http.StatusOK}, &first)

	for _, c := range []struct{ subject, query string }{
		{"olga", "pageToken=" + first.NextPageToken},
		{"bob", "pageSize=0"},
		{"bob", "pageSize=201"},
		{"bob", "pageSize=x"},
		{"bob", "pageToken=%21"},
		{"bob", "limit=1"},
		{"bob", "cursor=" + first.NextPageToken},
	} {
		f.as(t, c.subject, apiCall{
			http.MethodGet, "/api/dustpan/v1/me/grants?" + c.query, "", http.StatusBadRequest,
		}, nil)
	}
}

// seedOpsGrants gives bob a viewer grant on acme and makes him a member of
// the group ops, which holds installation-operator on the installation.
func seedOpsGrants(t *testing.T, f accessFixture) {
	t.Helper()

	at := time.Date(2026, time.October, 13, 13, 0, 0, 0, time.UTC)

	group := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: "grp-ops", Name: "ops", Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := f.store.CreateGroup(t.Context(), group, storetest.ServerChange(at, "group:grp-ops")); err != nil {
		t.Fatalf("seed group: %v", err)
	}

	member := principal.Membership{
		AddedAt: at, SuspendedAt: time.Time{}, GroupID: "grp-ops", PrincipalID: "prn-bob",
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	joined := storetest.ServerChange(at, "group:grp-ops#member:prn-bob")
	allowCheck := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })
	if err := f.store.AddMember(t.Context(), member, joined, allowCheck, nil); err != nil {
		t.Fatalf("seed member: %v", err)
	}

	grants := []access.Grant{
		{
			ExpiresAt: nil,
			CreatedAt: at,
			Condition: nil,
			Object:    identity.NamespaceObject("acme"),
			ID:        "grt-bob-own",
			Role:      access.RoleViewer,
			CreatedBy: "admin",
			Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: "prn-bob"},
		},
		{
			ExpiresAt: nil,
			CreatedAt: at.Add(time.Second), Condition: nil, Object: identity.ServerObject(), ID: "grt-ops",
			Role: access.RoleInstallationOperator, CreatedBy: "admin",
			Subject: access.Subject{Kind: access.SubjectGroup, ID: "grp-ops"},
		},
	}

	for i := range grants {
		fence, e := storetest.GrantWrite(t, f.store, grants[i].Object, at, "grant:"+grants[i].ID)
		if err := f.store.CreateGrant(t.Context(), grants[i], fence, e, nil); err != nil {
			t.Fatalf("seed grant: %v", err)
		}
	}
}

// TestReviewMembershipFields checks the source and suspension fields in JSON.
func TestReviewMembershipFields(t *testing.T) {
	t.Parallel()

	for _, c := range []reviewMembershipCase{
		{subject: "bob", source: "local", sourceID: "", suspended: false},
		{subject: "olga", source: "scim", sourceID: "scim-token-1", suspended: true},
	} {
		t.Run(c.source, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			seedOpsGrants(t, f)
			seedSuspendedReviewMember(t, f)

			path := "/api/dustpan/v1/access-review?subject=principal:prn-" + c.subject
			rows := reviewRowsAsMap(t, f, "ann", path)
			checkReviewMembershipJSON(t, rows, c)
		})
	}
}

// reviewMembershipCase is one membership that the JSON of a review must show.
type reviewMembershipCase struct {
	subject   string
	source    string
	sourceID  string
	suspended bool
}

// checkReviewMembershipJSON checks that the membership fields are present, including empty and false values.
func checkReviewMembershipJSON(t *testing.T, rows []map[string]any, want reviewMembershipCase) {
	t.Helper()

	count := 0

	for _, row := range rows {
		if row["via"] == nil {
			continue
		}

		via, ok := row["via"].(map[string]any)
		if !ok {
			t.Fatalf("via = %v, want an object", row["via"])
		}

		count++
		if via["memberSource"] != want.source || via["memberSourceId"] != want.sourceID ||
			via["memberSuspended"] != want.suspended {
			t.Fatalf("via = %v, want source %q, source ID %q and suspended %t",
				via, want.source, want.sourceID, want.suspended)
		}
	}

	if count != 1 {
		t.Fatalf("review has %d membership rows, want 1", count)
	}
}

// seedSuspendedReviewMember makes olga a suspended member of ops from SCIM.
func seedSuspendedReviewMember(t *testing.T, f accessFixture) {
	t.Helper()

	at := time.Date(2026, time.October, 13, 13, 0, 0, 0, time.UTC)
	m := principal.Membership{
		AddedAt: at, SuspendedAt: at.Add(time.Minute), GroupID: "grp-ops", PrincipalID: "prn-olga",
		Source: principal.MembershipSourceSCIM, SourceID: "scim-token-1",
		State: principal.MembershipStateSuspended, Pinned: false,
	}
	joined := storetest.ServerChange(at, "group:grp-ops#member:prn-olga")
	allowCheck := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })
	if err := f.store.AddMember(t.Context(), m, joined, allowCheck, nil); err != nil {
		t.Fatalf("seed suspended member: %v", err)
	}
}

// callerGrantRows returns each row of doc as its subject, subject name,
// role, object and membership.
func callerGrantRows(doc callerGrantsDoc) []string {
	out := make([]string, 0, len(doc.Grants))

	for i := range doc.Grants {
		r := &doc.Grants[i]

		via := ""
		if r.Via != nil {
			via = " via " + r.Via.Group + " " + r.Via.Member
		}

		out = append(out, r.Subject+" "+r.SubjectName+" "+r.Role+" "+r.Object+via)
	}

	return out
}

// TestCallerAccessPaging walks the objects of a caller one page at a time.
// Grants on units, a collection and a namespace all cover units.
func TestCallerAccessPaging(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	at := time.Date(2026, time.October, 13, 13, 0, 0, 0, time.UTC)

	api := seedStack(t, f.store, "acme", "api", "prod")

	web, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	web = web.WithUnitID("stk-acme-web-prod")

	for i, o := range []identity.Object{identity.CollectionObject("acme", "payments").WithCollectionID("col-payments"), web, api} {
		g := access.Grant{
			ExpiresAt: nil,
			CreatedAt: at, Condition: nil, Object: o, ID: "grt-page-" + strconv.Itoa(i), Role: access.RoleViewer,
			CreatedBy: "admin", Subject: access.Subject{Kind: access.SubjectPrincipal, ID: "prn-bob"},
		}
		fence, e := storetest.GrantWrite(t, f.store, o, at, "grant:"+g.ID)
		if err := f.store.CreateGrant(t.Context(), g, fence, e, nil); err != nil {
			t.Fatalf("seed grant: %v", err)
		}
	}

	var got []string

	path := "/api/dustpan/v1/me/access/objects?type=unit&pageSize=2"

	for path != "" {
		var page accessObjectsDoc
		f.as(t, "bob", apiCall{http.MethodGet, path, "", http.StatusOK}, &page)

		if page.Total != 3 {
			t.Fatalf("total = %d, want 3", page.Total)
		}

		for _, o := range page.Objects {
			got = append(got, o.Object)
		}

		path = ""
		if page.NextPageToken != "" {
			path = "/api/dustpan/v1/me/access/objects?type=unit&pageSize=2&pageToken=" + page.NextPageToken
		}
	}

	want := []string{"acme/payments", "pulumi:acme/api/prod", "pulumi:acme/web/prod"}
	if !slices.Equal(got, want) {
		t.Fatalf("objects = %q, want %q", got, want)
	}

	for _, cursor := range []string{"%21", "AA", strings.Repeat("A", 513)} {
		path := "/api/dustpan/v1/me/access/objects?type=unit&pageToken=" + cursor
		f.as(t, "bob", apiCall{http.MethodGet, path, "", http.StatusBadRequest}, nil)
	}
}

// TestReviewCursorIsBoundToItsExport sends cursors of one export to
// another: each answers 400, so a page never reads an export that its audit
// entry does not name.
func TestReviewCursorIsBoundToItsExport(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	cursorOf := func(path string) string {
		var page reviewDoc
		f.as(t, "ann", apiCall{http.MethodGet, path, "", http.StatusOK}, &page)

		if page.NextCursor == "" {
			t.Fatalf("%s gave no next cursor", path)
		}

		return page.NextCursor
	}

	acme := cursorOf("/api/dustpan/v1/namespaces/acme/access-review?limit=1")
	snapshot := cursorOf("/api/dustpan/v1/access-review?limit=1")
	history := cursorOf("/api/dustpan/v1/access-review?limit=1&from=0&to=9999999999999")

	for _, c := range []struct{ name, path string }{
		{"a cursor of another object", "/api/dustpan/v1/access-review?limit=1&cursor=" + acme},
		{"a snapshot cursor on a history", "/api/dustpan/v1/access-review?limit=1&from=0&to=9999999999999&cursor=" + snapshot},
		{"a history cursor on a snapshot", "/api/dustpan/v1/access-review?limit=1&cursor=" + history},
		{"a history cursor on another window", "/api/dustpan/v1/access-review?limit=1&from=1&to=9999999999999&cursor=" + history},
		{"a cursor with a subject added", "/api/dustpan/v1/access-review?limit=1&subject=principal:prn-ann&cursor=" + snapshot},
		{"a cursor with expand added", "/api/dustpan/v1/access-review?limit=1&expand=members&cursor=" + snapshot},
		{"a hand-made cursor", "/api/dustpan/v1/access-review?limit=1&cursor=" + handMadeCursor()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f.as(t, "ann", apiCall{http.MethodGet, c.path, "", http.StatusBadRequest}, nil)
		})
	}

	f.as(
		t,
		"ann",
		apiCall{http.MethodGet, "/api/dustpan/v1/access-review?limit=1&cursor=" + snapshot, "", http.StatusOK},
		nil,
	)
}

// handMadeCursor returns a cursor of a snapshot at the Unix epoch with a
// binding that no export has.
func handMadeCursor() string {
	raw := strings.Join([]string{"0", "0", "", "0", "", "0", strings.Repeat("0", 16)}, "\x00")

	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// seedUsedToken stores a token of principalID used at used.
func seedUsedToken(t *testing.T, f accessFixture, principalID string, used time.Time) {
	t.Helper()

	tok := accesstoken.Token{
		CreatedAt:   used.Add(-time.Hour),
		ExpiresAt:   used.Add(24 * time.Hour),
		LastUsedAt:  time.Time{},
		RevokedAt:   time.Time{},
		DisabledAt:  time.Time{},
		ID:          "tok-" + principalID,
		PrincipalID: principalID,
		Name:        "token tok-" + principalID,
		Kind:        accesstoken.KindService,
		ReplacedBy:  "",
		CreatedBy:   "admin",
		MakerID:     "",
	}
	e := storetest.ServerChange(tok.CreatedAt, "token:"+tok.ID)

	createErr := f.store.CreateToken(
		t.Context(),
		tok,
		sha256.Sum256([]byte(principalID)),
		e,
		accesstokentest.AllowFixture,
	)
	if createErr != nil {
		t.Fatalf("create token: %v", createErr)
	}

	if err := f.store.TouchToken(t.Context(), tok.ID, used, time.Minute); err != nil {
		t.Fatalf("touch token: %v", err)
	}
}

// trackedOf reports whether the row says its last access is tracked.
func trackedOf(r map[string]any) bool {
	tracked, ok := r["lastAccessTracked"].(bool)

	return ok && tracked
}

// checkNeverJSON checks that every row of rows is tracked with no
// lastAccessAtMs key at all.
func checkNeverJSON(t *testing.T, rows []map[string]any) {
	t.Helper()

	for _, r := range rows {
		if !trackedOf(r) {
			t.Fatalf("row %+v: want lastAccessTracked true", r)
		}

		if _, ok := r["lastAccessAtMs"]; ok {
			t.Fatalf("row %+v: want no lastAccessAtMs key", r)
		}
	}
}

// TestReviewLastAccess checks the last access on the wire: a principal row
// with a used token answers lastAccessTracked true with lastAccessAtMs; a
// principal row never used answers tracked true with no lastAccessAtMs key
// at all; a group row and a bootstrap row carry neither key. The grants of
// the caller answer the same fields.
func TestReviewLastAccess(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	seedOpsGrants(t, f)

	used := time.Date(2026, time.October, 13, 14, 0, 0, 0, time.UTC)
	seedUsedToken(t, f, "prn-alice", used)

	rows := reviewRowsAsMap(t, f, "ann", "/api/dustpan/v1/access-review")

	checkUsedRow(t, rows, "principal:prn-alice", float64(used.UnixMilli()))
	checkNeverRow(t, rows, "principal:prn-bob")
	checkBareRow(t, rows, "group:grp-ops#member")
	checkBareRow(t, rows, "")

	checkFilteredLastAccess(t, f)

	grants := reviewRowsAsMap(t, f, "alice", "/api/dustpan/v1/me/grants")
	if len(grants) != 1 {
		t.Fatalf("grants of alice = %d rows, want her own row", len(grants))
	}

	checkUsedRow(t, grants, "principal:prn-alice", float64(used.UnixMilli()))

	bob := reviewRowsAsMap(t, f, "bob", "/api/dustpan/v1/me/grants")
	if len(bob) != 2 {
		t.Fatalf("grants of bob = %d rows, want the own row and the row through the group", len(bob))
	}

	checkNeverJSON(t, bob)
}

// checkFilteredLastAccess checks the export filtered to bob: his own row
// and his row through the group, both tracked with no lastAccessAtMs key.
func checkFilteredLastAccess(t *testing.T, f accessFixture) {
	t.Helper()

	rows := reviewRowsAsMap(t, f, "ann", "/api/dustpan/v1/access-review?subject=principal:prn-bob")

	own, through := false, false

	for _, r := range rows {
		switch {
		case r["subject"] == "principal:prn-bob" && r["via"] == nil:
			own = true
		case r["subject"] == "group:grp-ops#member" && r["via"] != nil:
			through = true
		default:
			continue
		}

		if !trackedOf(r) {
			t.Fatalf("filtered row %+v: want lastAccessTracked true", r)
		}

		if _, ok := r["lastAccessAtMs"]; ok {
			t.Fatalf("filtered row %+v: want no lastAccessAtMs key", r)
		}
	}

	if !own || !through {
		t.Fatal("filtered export has no own row and no row through the group")
	}
}

// reviewRowsAsMap reads path and returns its grant rows as maps, so a test
// can tell a missing key from a null one.
func reviewRowsAsMap(t *testing.T, f accessFixture, subject, path string) []map[string]any {
	t.Helper()

	var raw map[string]any
	f.as(t, subject, apiCall{http.MethodGet, path, "", http.StatusOK}, &raw)

	list, ok := raw["grants"].([]any)
	if !ok {
		t.Fatalf("%s grants = %v, want a list", path, raw["grants"])
	}

	out := make([]map[string]any, 0, len(list))

	for _, item := range list {
		row, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("%s row = %v, want an object", path, item)
		}

		out = append(out, row)
	}

	return out
}

// checkUsedRow checks the row of subject: tracked, with the last access at
// usedMs.
func checkUsedRow(t *testing.T, rows []map[string]any, subject string, usedMs float64) {
	t.Helper()

	for _, r := range rows {
		if r["subject"] == subject && r["holder"] == nil {
			if !trackedOf(r) || r["lastAccessAtMs"] != usedMs {
				t.Fatalf("row %+v: want lastAccessTracked true with lastAccessAtMs %v", r, usedMs)
			}

			return
		}
	}

	t.Fatalf("no row of %s", subject)
}

// checkNeverRow checks the row of subject: tracked, with no lastAccessAtMs
// key at all.
func checkNeverRow(t *testing.T, rows []map[string]any, subject string) {
	t.Helper()

	for _, r := range rows {
		if r["subject"] == subject && r["via"] == nil {
			if !trackedOf(r) {
				t.Fatalf("row %+v: want lastAccessTracked true", r)
			}

			if _, ok := r["lastAccessAtMs"]; ok {
				t.Fatalf("row %+v: want no lastAccessAtMs key", r)
			}

			return
		}
	}

	t.Fatalf("no row of %s", subject)
}

// checkBareRow checks that the row of subject, or the bootstrap row for an
// empty subject, carries neither last access key.
func checkBareRow(t *testing.T, rows []map[string]any, subject string) {
	t.Helper()

	for _, r := range rows {
		if matchBareRow(r, subject) {
			if _, ok := r["lastAccessTracked"]; ok {
				t.Fatalf("row %+v: want no lastAccessTracked key", r)
			}

			if _, ok := r["lastAccessAtMs"]; ok {
				t.Fatalf("row %+v: want no lastAccessAtMs key", r)
			}

			return
		}
	}

	t.Fatalf("no bare row of %q", subject)
}

// matchBareRow reports whether r is the bootstrap row for an empty subject,
// or the group row of subject with no membership.
func matchBareRow(r map[string]any, subject string) bool {
	if subject == "" {
		return r["holder"] != nil
	}

	return r["subject"] == subject && r["via"] == nil
}

// failingAudit refuses every append, as an audit store that is down does.
type failingAudit struct{}

func (failingAudit) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errAuditDown
}

func (failingAudit) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errAuditDown
}

func (failingAudit) List(context.Context, namespace.Name, audit.Page) (audit.Listing, error) {
	return audit.Listing{Entries: nil, More: false}, errAuditDown
}

func (failingAudit) Check(context.Context, namespace.Name) (audit.CheckResult, error) {
	return audit.CheckResult{}, errAuditDown
}

// errAuditDown is the error of failingAudit.
var errAuditDown = errors.New("audit store down")

// TestReviewFailsClosedWithoutItsEntry proves that an export whose audit
// entry fails answers 500 with no rows.
func TestReviewFailsClosedWithoutItsEntry(t *testing.T) {
	t.Parallel()

	f := newAccessFixtureWith(t, func(*sqlite.Store) auditStore { return failingAudit{} })

	for _, path := range []string{"/api/dustpan/v1/access-review", "/api/dustpan/v1/namespaces/acme/access-review"} {
		var answer map[string]any
		f.as(t, "ann", apiCall{http.MethodGet, path, "", http.StatusInternalServerError}, &answer)

		if _, ok := answer["grants"]; ok {
			t.Fatalf("%s with a failed audit entry = %v, want no rows", path, answer)
		}
	}
}

// reviewEntryCase is one request of TestReviewFailureWritesAnAuditEntry and
// the read-access entries that the request must write.
type reviewEntryCase struct {
	name        string
	entries     func(st *sqlite.Store) auditStore
	path        string
	wantStatus  int
	wantEntries int
	wantOutcome audit.Outcome
	wantObject  string
	// wantBodyWithout is text that the answer body must not hold.
	wantBodyWithout string
	// wantLogText is text that the handler log must hold, when set.
	wantLogText string
}

// TestReviewFailureWritesAnAuditEntry checks the audit entry of an export
// that fails: one entry of kind read-access with the failure outcome and
// the object of the export, as a success writes one with the success
// outcome. An export that fails and whose entry also fails answers the
// status of the error of the export.
func TestReviewFailureWritesAnAuditEntry(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	clock := &envClock{mu: sync.Mutex{}, now: at}

	tests := []reviewEntryCase{
		{
			name:       "a failed export writes one failure entry",
			entries:    nil,
			path:       "/api/dustpan/v1/access-review?cursor=" + handMadeCursor(),
			wantStatus: http.StatusBadRequest, wantEntries: 1,
			wantOutcome: audit.OutcomeFailure, wantObject: "access-review @server snapshot",
			wantBodyWithout: "", wantLogText: "",
		},
		{
			name:       "a successful export writes one success entry",
			entries:    nil,
			path:       "/api/dustpan/v1/access-review",
			wantStatus: http.StatusOK, wantEntries: 1,
			wantOutcome:     audit.OutcomeSuccess,
			wantObject:      "access-review @server snapshot asOf=" + strconv.FormatInt(at.UnixMilli(), 10),
			wantBodyWithout: "", wantLogText: "",
		},
		{
			name:       "a failed export whose entry fails answers the export error",
			entries:    func(*sqlite.Store) auditStore { return failingAudit{} },
			path:       "/api/dustpan/v1/access-review?cursor=" + handMadeCursor(),
			wantStatus: http.StatusBadRequest, wantEntries: 0,
			wantOutcome: "", wantObject: "",
			wantBodyWithout: errAuditDown.Error(), wantLogText: errAuditDown.Error(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			entries := tc.entries
			if entries == nil {
				entries = func(st *sqlite.Store) auditStore { return st }
			}

			var logBuf bytes.Buffer

			logger := slog.New(slog.DiscardHandler)
			if tc.wantLogText != "" {
				logger = slog.New(slog.NewTextHandler(&logBuf, nil))
			}

			f := newAccessFixtureClock(t, entries, clock.Now, logger)

			var body json.RawMessage
			f.as(t, "ann", apiCall{http.MethodGet, tc.path, "", tc.wantStatus}, &body)

			if tc.wantBodyWithout != "" && strings.Contains(string(body), tc.wantBodyWithout) {
				t.Fatalf("body = %s, want no text %q", body, tc.wantBodyWithout)
			}

			if tc.wantLogText != "" && !strings.Contains(logBuf.String(), tc.wantLogText) {
				t.Fatalf("log = %q, want text %q", logBuf.String(), tc.wantLogText)
			}

			checkReviewEntry(t, f, tc, at)
		})
	}
}

// checkReviewEntry checks the read-access entries that the request of tc
// wrote in @server.
func checkReviewEntry(t *testing.T, f accessFixture, tc reviewEntryCase, at time.Time) {
	t.Helper()

	listing, err := f.store.List(
		t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0},
	)
	if err != nil {
		t.Fatalf("list server entries: %v", err)
	}

	got := make([]audit.Entry, 0, 1)

	for i := range listing.Entries {
		if listing.Entries[i].Kind == audit.KindReadAccess {
			got = append(got, listing.Entries[i])
		}
	}

	if len(got) != tc.wantEntries {
		t.Fatalf("read-access entries = %+v, want %d", got, tc.wantEntries)
	}

	if tc.wantEntries == 0 {
		return
	}

	// The store never puts an entry before the entry that precedes it. The
	// install entries have the real time, so the entry is not before the
	// time of the fixture clock.
	e := got[0]
	if e.Outcome != tc.wantOutcome || e.Subject != "ann" ||
		e.Action != string(identity.ActionServerReadAccess) ||
		e.Object != tc.wantObject || e.At.Before(at) {
		t.Fatalf("entry = %+v, want %s by ann %q not before %s", e, tc.wantOutcome, tc.wantObject, at)
	}
}

// The errors of TestReviewExportErrorKeepsTheAuditErrorOutOfItsText.
var (
	errReviewDown   = errors.New("read the review: the store is down")
	errAuditRefused = errors.New("the audit entry was refused")
)

// TestReviewExportErrorKeepsTheAuditErrorOutOfItsText proves that the error
// of an export that failed and whose audit entry also failed names the
// export error only: its text is the text of the export error, it holds no
// text of the audit error, and errors.Is finds the export error.
func TestReviewExportErrorKeepsTheAuditErrorOutOfItsText(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		export error
		audit  error
	}{
		{
			name:   "an invalid request",
			export: fmt.Errorf("%w: the cursor is of another export", access.ErrInvalid),
			audit:  errAuditDown,
		},
		{
			name:   "a review that failed",
			export: errReviewDown,
			audit:  errAuditRefused,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := apiserver.ReviewExportErrorForTest(tc.export, tc.audit)

			if err.Error() != tc.export.Error() {
				t.Fatalf("Error() = %q, want %q", err.Error(), tc.export.Error())
			}

			if !errors.Is(err, tc.export) {
				t.Fatal("errors.Is(err, export) = false, want true")
			}

			if strings.Contains(err.Error(), tc.audit.Error()) {
				t.Fatalf("Error() = %q holds the audit error %q", err.Error(), tc.audit.Error())
			}
		})
	}
}
