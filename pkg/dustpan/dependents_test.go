package dustpan_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/graph/unitfacts"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/trigger"
)

func TestDeclaredDependentsHTTP(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.createNamespace(t, "acme", installationName)
	createStack(t, f, "source")
	id := stackIDOf(t, f, "source")
	for _, ns := range []string{"acme", "-"} {
		path := "/api/dustpan/v1/namespaces/" + ns + "/units/" + id + "/dependents"
		code, data := f.do(t, http.MethodGet, path, adminToken, "")
		if code != http.StatusOK {
			t.Errorf("GET dependents in %s = %d, want 200", ns, code)
			continue
		}
		var result struct {
			Scope    string `json:"scope"`
			Complete *bool  `json:"complete"`
			Edges    []any  `json:"edges"`
		}
		decodeJSON(t, data, &result)
		if result.Scope != "declaredFollowers" || result.Complete == nil || *result.Complete || result.Edges == nil ||
			len(result.Edges) != 0 {
			t.Errorf("unexpected empty declaration result in %s", ns)
		}
	}
}

var errCanary = errors.New("hidden-canary")

type followerInventory interface {
	inventory.Reader
	inventory.DeletedReader
	inventory.ExpiredDeleted
	inventory.BlobPurges
	inventory.SweepLocker
	inventory.BlobPurgeCounter
}

type followerStore interface {
	stack.Store
	stack.PlacedStore
	graph.EdgeReader
	unitfacts.Store
	access.ReviewStore
	audit.ServerStore
	audit.Store
	Triggers() trigger.Store
}

type followerAuth struct {
	*identity.StaticToken

	probe *followerProbe
}

func (a followerAuth) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	p, err := a.StaticToken.AuthenticateToken(ctx, token)
	if mode, ok := a.probe.mode.Load().(string); ok {
		p.Subject = mode
		p.Admin = false
	}
	return p, err
}

type followerProbe struct {
	followerStore
	followerInventory

	authority  *access.Authorizer
	revoked    atomic.Bool
	replaced   atomic.Bool
	logs       requestLogSink
	hiddenRead atomic.Bool
	reviews    atomic.Int32
	reads      atomic.Int32
	lookups    atomic.Int32
	mode       atomic.Value
	ids        map[string]string
}

func (s *followerProbe) Edges(
	ctx context.Context,
	units []graph.Unit,
	dir graph.Direction,
	since time.Time,
	limit int,
) ([]graph.Edge, error) {
	s.reads.Add(1)
	edges, err := s.followerStore.Edges(ctx, units, dir, since, limit)
	if s.mode.Load() == "failure" {
		return edges, errCanary
	}
	if len(edges) > 0 {
		changeDeclaration(s.mode.Load(), &edges[0])
		if s.mode.Load() == "replacement" {
			for i := range edges {
				if edges[i].Dependent.ID == s.ids["hidden-canary"] {
					edges[i].Dependent.ID = "stk-replacement"
				}
			}
		}
	}
	return edges, err
}

func changeDeclaration(mode any, edge *graph.Edge) {
	switch mode {
	case "cross":
		edge.Dependent.Namespace = "other"
	case "foreign":
		edge.Source.ID = "other"
	case "self":
		edge.Dependent = edge.Source
	case "invalid":
		edge.Dependent.ID = "bad!"
	case "kind":
		edge.Kind = "unknown"
	case "evidence":
		edge.Evidence = "unknown"
	case "ambiguous":
		edge.Ambiguous = true
	case "undated":
		edge.LastSeen = time.Time{}
	default:
		return
	}
}

func (s *followerProbe) GetUnit(ctx context.Context, id string) (inventory.Entry, error) {
	e, err := s.followerInventory.GetUnit(ctx, id)
	if err != nil {
		return e, err
	}
	switch n := s.lookups.Add(1); s.mode.Load() {
	case "wrong-id":
		e.UnitID = "other"
	case "wrong-namespace":
		e.Namespace = "other"
	case "wrong-tool":
		e.Tool = "opentofu"
		e.Name = "source"
	case "changed-id", "changed-tool", "changed-namespace", "changed":
		if n == 2 {
			changeProjection(s.mode.Load(), &e)
		}
	case "lookup-failure":
		if n == 2 {
			return e, errCanary
		}
	case "stale":
		e.Name = "web/stale"
	default:
		return e, nil
	}
	return e, nil
}

func changeProjection(mode any, e *inventory.Entry) {
	switch mode {
	case "changed-id":
		e.UnitID = "other"
	case "changed-tool":
		e.Tool = "opentofu"
	case "changed-namespace":
		e.Namespace = "other"
	default:
		e.Name = "web/changed"
	}
}

func (s *followerProbe) Authorize(
	ctx context.Context,
	p identity.Principal,
	a identity.Action,
	obj identity.Object,
) error {
	switch p.Subject {
	case "membership", "role", "current":
		return s.authorizeConflict(ctx, p, a, obj)
	}
	if a == identity.ActionUnitRead && s.mode.Load() == "lost-source" && obj.UnitID() == s.ids["source"] &&
		s.reads.Load() > 0 {
		return identity.ErrDenied
	}
	if a == identity.ActionUnitRead && s.mode.Load() == "lost" && obj.UnitID() == s.ids["visible"] {
		return identity.ErrDenied
	}
	if a == identity.ActionUnitRead && s.mode.Load() == "denied" {
		return identity.ErrDenied
	}
	return nil
}

func (s *followerProbe) ListObjects(
	_ context.Context,
	p identity.Principal,
	a identity.Action,
) (identity.Scope, error) {
	if a != identity.ActionUnitRead || s.mode.Load() == nil || s.mode.Load() == "all" ||
		s.mode.Load() == "all-recovery" {
		return identity.Every(), nil
	}
	var scope identity.Scope
	if p.Subject != s.mode.Load() {
		return scope, errCanary
	}
	if s.mode.Load() == "revoked" {
		return scope, nil
	}
	for _, name := range []string{"source", "visible"} {
		obj, err := identity.UnitObject("pulumi", "acme", "web/"+name)
		if err != nil {
			return scope, err
		}
		id := s.ids[name]
		scope.Units = append(scope.Units, obj.WithUnitID(id))
	}
	return scope, nil
}

func TestDeclaredDependentsAccess(t *testing.T) {
	t.Parallel()
	for _, dialect := range []string{"sqlite", "postgres"} {
		for _, path := range []string{"acme", "-"} {
			t.Run(dialect+"/"+path, func(t *testing.T) {
				t.Parallel()
				runFollowers(t, dialect, path)
			})
		}
	}
}

func runFollowers(t *testing.T, dialect, path string) {
	t.Helper()
	opts, st := outputShareOptions(t, dialect)
	store, ok := st.(followerStore)
	if !ok {
		t.Fatal("missing graph ports")
	}
	probe := new(followerProbe)
	probe.followerStore = store
	setupFollowerAuthority(t, probe, st)
	reader, ok := st.(followerInventory)
	if !ok {
		t.Fatal("missing inventory ports")
	}
	probe.followerInventory = reader
	authn, err := identity.NewStaticToken("admin", adminToken)
	if err != nil {
		t.Fatal(err)
	}
	switch db := st.(type) {
	case *sqlite.Store:
		opts = append(opts, dustpan.WithSettings(db.SettingStore(), settingtest.Declarations(), nil))
	case *postgres.Store:
		opts = append(opts, dustpan.WithSettings(db.SettingStore(), settingtest.Declarations(), nil))
	default:
		t.Fatal("unknown store")
	}
	opts = append(
		opts,
		dustpan.WithInventoryReader(probe),
		dustpan.WithStackStore(probe),
		dustpan.WithLogger(slog.New(slog.NewTextHandler(&probe.logs, nil))),
		dustpan.WithClock(flowNow),
		dustpan.WithAuthenticator(followerAuth{StaticToken: authn, probe: probe}),
		dustpan.WithAuthorizer(probe),
	)
	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(startedHandler(t, srv))
	t.Cleanup(ts.Close)
	f := fixture{store: nil, server: ts, srv: srv}
	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           flowNow(),
		Name:                "acme",
		PrimaryInstallation: "test",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := st.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatal(err)
	}
	seedCatchAllPlacement(t, st, "acme")
	ids := map[string]string{}
	probe.ids = ids
	for _, name := range []string{"source", "visible", "hidden-canary"} {
		createStack(t, f, name)
		ids[name] = stackIDOf(t, f, name)
		if name == "source" {
			continue
		}
		addFollower(t, probe, ns, name)
	}
	checkFollowers(t, f, probe, ids, path)
	if path == "acme" {
		checkStackDelete(t, f, probe, ns)
	}
}

func checkFollowers(t *testing.T, f fixture, probe *followerProbe, ids map[string]string, path string) {
	t.Helper()
	const stale = "cannot read the current source"

	for _, tc := range []struct {
		mode, id string
		code     int
		reads    int32
		reason   string
	}{
		{"visible", ids["source"], 200, 1, ""},
		{"missing", "unknown", 404, 0, ""},
		{"denied", ids["source"], 404, 0, "denied by policy"},
		{"revoked", ids["source"], 404, 0, stale},
		{"stale", ids["source"], 404, 0, stale},
		{"wrong-id", ids["source"], 404, 0, ""},
		{"wrong-namespace", ids["source"], 404, 0, ""},
		{"wrong-tool", ids["source"], 404, 0, stale},
		{"changed-id", ids["source"], 404, 1, stale},
		{"changed-tool", ids["source"], 404, 1, stale},
		{"changed-namespace", ids["source"], 404, 1, stale},
		{"deleted", ids["source"], 404, 0, stale},
		{"changed", ids["source"], 404, 1, stale},
		{"malformed", "bad!", 404, 0, ""},
		{"foreign", ids["source"], 500, 1, ""},
		{"self", ids["source"], 500, 1, ""},
		{"invalid", ids["source"], 500, 1, ""},
		{"kind", ids["source"], 500, 1, ""},
		{"evidence", ids["source"], 500, 1, ""},
		{"ambiguous", ids["source"], 500, 1, ""},
		{"undated", ids["source"], 500, 1, ""},
		{"cross", ids["source"], 500, 1, ""},
		{"failure", ids["source"], 500, 1, ""},
		{"lookup-failure", ids["source"], 500, 1, ""},
	} {
		probe.mode.Store(tc.mode)
		probe.reads.Store(0)
		probe.lookups.Store(0)
		before := followerAudit(t, probe)
		code, data := f.do(
			t,
			http.MethodGet,
			"/api/dustpan/v1/namespaces/"+path+"/units/"+tc.id+"/dependents",
			adminToken,
			"",
		)
		if code != tc.code || probe.reads.Load() != tc.reads || leaksFollower(data, ids, code) {
			t.Errorf("%s: status %d, reads %d", tc.mode, code, probe.reads.Load())
		}
		checkFollowerBody(t, tc.mode, code, strings.TrimSpace(data), ids["visible"])
		checkFollowerAudit(t, probe, len(before), tc.reason, tc.mode)
	}
}

func checkFollowerBody(t *testing.T, mode string, code int, data, visible string) {
	t.Helper()
	var want string
	switch code {
	case 404:
		want = `{"message":"unit not found","code":404,"errorCode":"unit.not-found"}`
	case 500:
		want = `{"message":"internal error","code":500,"errorCode":"server.internal"}`
	case 200:
		want = `{"since":"2026-08-03T12:00:00Z","resourceCount":null,"scope":"declaredFollowers","edges":[{"lastSeen":"2026-11-01T12:00:00Z","kind":"follows","evidence":"declared","tool":"Pulumi","namespace":"acme","unitID":"` + visible + `","name":"web/visible","blocking":true}],"hidden":1,"truncated":false,"complete":false}`
	default:
		t.Fatalf("%s: unexpected status %d", mode, code)
	}
	if data != want {
		t.Errorf("%s: unexpected response body for %d", mode, code)
	}
}

func checkFollowerAudit(t *testing.T, probe *followerProbe, before int, reason, mode string) {
	t.Helper()
	after := followerAudit(t, probe)
	if reason == "" {
		if len(after) != before {
			t.Errorf("%s: unexpected audit", mode)
		}
		return
	}
	if len(after) != before+1 {
		t.Errorf("%s: audit count %d want %d", mode, len(after), before+1)
		return
	}
	e := after[0]
	if e.Subject != mode || e.Action != "unit:read" || e.Outcome != audit.OutcomeDenied || e.Namespace != "acme" ||
		e.Reason != reason+" on GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/dependents" ||
		strings.Contains(e.Object, "hidden-canary") {
		t.Errorf("%s: wrong denial, action %q reason %q", mode, e.Action, e.Reason)
	}
}

func followerAudit(t *testing.T, probe *followerProbe) []audit.Entry {
	t.Helper()
	listing, err := probe.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	return listing.Entries
}

func leaksFollower(data string, ids map[string]string, code int) bool {
	return strings.Contains(data, "hidden-canary") || strings.Contains(data, ids["hidden-canary"]) ||
		(code != 200 && (strings.Contains(data, "visible") || strings.Contains(data, ids["visible"])))
}

func (s *followerProbe) ReviewUnits(
	ctx context.Context,
	refs []access.UnitRef,
) (map[access.UnitRef]access.UnitState, error) {
	states, err := s.followerStore.ReviewUnits(ctx, refs)
	if err != nil {
		return nil, err
	}
	s.reviews.Add(1)
	for _, ref := range refs {
		if ref.ID == s.ids["hidden-canary"] {
			s.hiddenRead.Store(true)
		}
		if ref.ID == s.ids["source"] && s.mode.Load() == "renamed" {
			states[ref] = changeFollower("renamed", states[ref])
		}
		if ref.ID == s.ids["visible"] {
			if s.mode.Load() == "facts-failure" {
				return states, errCanary
			}
			states[ref] = changeFollower(s.mode.Load(), states[ref])
		}
	}
	if s.mode.Load() == "deleted" {
		for ref := range states {
			state := states[ref]
			state.Deleted = true
			states[ref] = state
		}
	}
	return states, nil
}

func changeFollower(mode any, state access.UnitState) access.UnitState {
	obj := state.Object
	ns, tool, name, id := obj.Namespace(), obj.Tool(), obj.UnitName(), obj.UnitID()
	switch mode {
	case "renamed":
		name = "web/renamed"
	case "bad-id":
		id = "stk-other"
	case "bad-ns":
		ns = "other"
	case "bad-tool":
		tool = "opentofu"
		name = "visible"
	case "unsafe":
		name = "web/unsafe!"
	case "gone":
		state.Deleted = true
		return state
	default:
		return state
	}
	changed, err := identity.UnitObject(tool, ns, name)
	if err != nil {
		panic(err)
	}
	state.Object = changed.WithUnitID(id)
	return state
}

func addFollower(t *testing.T, probe *followerProbe, ns namespace.Namespace, name string) {
	t.Helper()
	tr := trigger.Trigger{
		ID:          trigger.ID("follow-" + name),
		Kind:        trigger.KindFollows,
		Unit:        graph.Unit{Namespace: "acme", Tool: "pulumi", ID: probe.ids[name]},
		Source:      graph.Unit{Namespace: "acme", Tool: "pulumi", ID: probe.ids["source"]},
		Enabled:     false,
		Frequency:   trigger.Frequency{Preset: "", Cron: ""},
		Paths:       trigger.StoredPaths(""),
		LastSaver:   "operator",
		RunAsID:     "",
		LastSaverID: "prn-alice",
	}
	if err := probe.Triggers().Put(t.Context(), tr, ns.Fence(), flowEntry("trigger:put")); err != nil {
		t.Fatal(err)
	}
}

func checkStackDelete(t *testing.T, f fixture, probe *followerProbe, ns namespace.Namespace) {
	t.Helper()
	const path = "/api/stacks/acme/web/source"
	for _, mode := range []string{
		"current", "membership", "role", "late-replacement", "mixed", "lost-source", "renamed", "denied", "revoked", "lost", "replacement", "failure",
		"facts-failure", "bad-id", "bad-ns", "bad-tool", "unsafe", "gone", "deleted",
		"foreign", "kind", "evidence", "ambiguous", "undated",
	} {
		checkConflict(t, f, probe, path, mode)
	}
	probe.mode.Store("all")
	for _, name := range []string{"third", "fourth"} {
		createStack(t, f, name)
		probe.ids[name] = stackIDOf(t, f, name)
		addFollower(t, probe, ns, name)
	}
	checkNameLimit(t, f, probe, path, "")
	// A follower in its recovery window still counts. The other names stay.
	// Another subject, because the audit log counts repeated denials of one.
	probe.mode.Store("all-recovery")
	code, _ := f.do(t, http.MethodDelete, "/api/stacks/acme/web/visible", adminToken, "")
	if code != http.StatusNoContent {
		t.Fatalf("delete a follower: status %d", code)
	}
	checkNameLimit(t, f, probe, path, "web/visible")
	probe.mode.Store("forced")
	probe.reads.Store(0)
	code, _ = f.do(t, http.MethodDelete, path+"?force=true", adminToken, "")
	if code != http.StatusNoContent || probe.reads.Load() != 0 {
		t.Errorf("force status %d, reads %d", code, probe.reads.Load())
	}
}

func checkDeleteAudit(t *testing.T, probe *followerProbe, before int, mode string) {
	t.Helper()
	after := followerAudit(t, probe)
	if len(after) != before+1 {
		t.Fatalf("%s: expected one refusal, got %d", mode, len(after)-before)
	}
	e := after[0]
	if e.Namespace != "acme" || e.Object != "pulumi:acme/web/source" || e.Action != "unit:manage" ||
		e.Subject != mode || e.ObjectID != probe.ids["source"] || e.Kind != audit.KindChange || e.Outcome != audit.OutcomeDenied || len(e.Changes) != 0 ||
		e.Reason != "trigger.dependents on DELETE /api/stacks/{namespace}/{project}/{stack}" {
		t.Errorf("%s: incorrect refusal", mode)
	}
}

func checkNameLimit(t *testing.T, f fixture, probe *followerProbe, path, deleted string) {
	t.Helper()
	before := len(followerAudit(t, probe))
	code, data := f.do(t, http.MethodDelete, path, adminToken, "")
	const prefix = `{"message":"Dependent stacks and workspaces: 4. To delete this stack, use pulumi stack rm --force. Readable dependents: `
	const suffix = `.","code":409,"errorCode":"trigger.dependents"}`
	names := strings.Split(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(data), prefix), suffix), ", ")
	if code != http.StatusConflict || len(names) != 3 {
		t.Fatal("expected three names")
	}
	seen := map[string]bool{}
	for _, name := range names {
		if !strings.HasPrefix(name, "web/") || name == "web/source" || name == deleted || seen[name] ||
			probe.ids[strings.TrimPrefix(name, "web/")] == "" {
			t.Fatal("unexpected follower")
		}
		seen[name] = true
	}
	mode, ok := probe.mode.Load().(string)
	if !ok {
		t.Fatal("missing mode")
	}
	checkDeleteAudit(t, probe, before, mode)
}

func checkConflict(t *testing.T, f fixture, probe *followerProbe, path, mode string) {
	t.Helper()
	probe.mode.Store(mode)
	probe.revoked.Store(false)
	probe.replaced.Store(false)
	probe.reads.Store(0)
	probe.reviews.Store(0)
	probe.hiddenRead.Store(false)
	before := len(followerAudit(t, probe))
	start := len(probe.logs.String())
	code, data := f.do(t, http.MethodDelete, path, adminToken, "")
	suffix := ""
	if mode == "mixed" || mode == "current" {
		suffix = " Readable dependents: web/visible."
	}
	want := `{"message":"Dependent stacks and workspaces: 2. To delete this stack, use pulumi stack rm --force.` + suffix + `","code":409,"errorCode":"trigger.dependents"}`
	if code != 409 || strings.TrimSpace(data) != want || probe.hiddenRead.Load() {
		t.Errorf(
			"%s: unexpected conflict or hidden lookup, status %d, reviews %d, edges %d",
			mode,
			code,
			probe.reviews.Load(),
			probe.reads.Load(),
		)
	}
	checkConflictReads(t, probe, mode)
	checkDeleteAudit(t, probe, before, mode)
	checkFollowerLogs(t, probe, mode, probe.logs.String()[start:])
}

func checkConflictReads(t *testing.T, probe *followerProbe, mode string) {
	t.Helper()
	if (mode == "role" || mode == "membership") && !probe.revoked.Load() {
		t.Errorf("%s: did not revoke access", mode)
	}
	if mode == "late-replacement" && !probe.replaced.Load() {
		t.Error("missing final stack lookup")
	}
	if (mode == "membership" || mode == "denied" || mode == "revoked") &&
		(probe.reads.Load() != 0 || probe.reviews.Load() != 0) {
		t.Errorf("%s: protected read", mode)
	}
}

func checkFollowerLogs(t *testing.T, probe *followerProbe, mode, logs string) {
	t.Helper()
	if strings.Contains(logs, "web/visible") || strings.Contains(logs, "hidden-canary") ||
		strings.Contains(logs, probe.ids["visible"]) ||
		strings.Contains(logs, probe.ids["hidden-canary"]) {
		t.Errorf("%s: follower in logs", mode)
	}
}

func (s *followerProbe) SubjectsOf(_ context.Context, subject string) ([]access.Subject, error) {
	members := make([]access.Subject, 1, 2)
	members[0] = access.Subject{Kind: access.SubjectPrincipal, ID: "prn-reader"}
	if subject == "membership" && s.revoked.Load() {
		return members, nil
	}
	return append(members, access.Subject{Kind: access.SubjectGroup, ID: "grp-reader"}), nil
}

type followerRoles struct {
	access.Store

	probe *followerProbe
}

func (s *followerRoles) GrantsOn(
	_ context.Context,
	subjects []access.Subject,
	_ []identity.Object,
) ([]access.Grant, error) {
	if len(subjects) != 2 {
		return nil, nil
	}
	return []access.Grant{
		{
			Subject:   subjects[1],
			Object:    identity.NamespaceObject("acme"),
			Role:      "rol-test",
			ID:        "grt-test",
			CreatedAt: flowNow(),
			CreatedBy: "admin",
			Condition: nil,
			ExpiresAt: nil,
		},
	}, nil
}

func (s *followerRoles) GetRoles(_ context.Context, _ []string) ([]access.Role, error) {
	actions := []identity.Action{identity.ActionUnitManage, identity.ActionUnitRead}
	if s.probe.mode.Load() == "role" && s.probe.revoked.Load() {
		actions = actions[:1]
	}
	return []access.Role{
		{
			ID:          "rol-test",
			Name:        "reader",
			Actions:     actions,
			CreatedAt:   flowNow(),
			UpdatedAt:   flowNow(),
			BuiltIn:     false,
			Description: "",
		},
	}, nil
}

func (s *followerProbe) GetStack(ctx context.Context, ref stack.Ref) (stack.Stack, error) {
	live, err := s.followerStore.GetStack(ctx, ref)
	if err == nil && s.mode.Load() == "late-replacement" && s.reviews.Load() >= 2 {
		live.ID = stack.ID(s.ids["visible"])
		s.replaced.Store(true)
	}
	return live, err
}

// Use the real request cache and authorizer. Keep the scope narrow and
// unchanged so a stale point check alone would disclose the visible name.
func (s *followerProbe) authorizeConflict(
	ctx context.Context,
	p identity.Principal,
	a identity.Action,
	obj identity.Object,
) error {
	if err := s.authority.Authorize(ctx, p, a, obj); err != nil {
		return err
	}
	if a == identity.ActionUnitManage && p.Subject == "membership" {
		s.revoked.Store(true)
		// The manage check primed this request. A cached read still succeeds.
		return s.authority.Authorize(ctx, p, identity.ActionUnitRead, obj)
	}
	if p.Subject == "role" && a == identity.ActionUnitRead && obj.UnitID() == s.ids["visible"] {
		s.revoked.Store(true)
	}
	return nil
}

func setupFollowerAuthority(t *testing.T, probe *followerProbe, st any) {
	t.Helper()
	store, ok := st.(interface {
		access.Store
		access.PrincipalNamespaces
	})
	if !ok {
		t.Fatal("missing access ports")
	}
	authority, err := access.NewAuthorizer(access.AuthorizerConfig{
		Store: &followerRoles{
			Store: store,
			probe: probe,
		},
		Callers:     probe,
		Principals:  store,
		Units:       nil,
		Collections: nil,
		Now:         flowNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	probe.authority = authority
}
