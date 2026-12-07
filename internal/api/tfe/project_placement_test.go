package tfe_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// orderedRules places a new workspace by the first rule of its list that
// matches it, as the store does, and records the project of each lookup.
type orderedRules struct {
	mu       sync.Mutex
	rules    []collection.Rule
	projects []string
}

func (r *orderedRules) Place(
	_ context.Context, ns namespace.Name, tool, project, name string,
) (collection.Rule, error) {
	r.mu.Lock()
	r.projects = append(r.projects, project)
	r.mu.Unlock()

	rule, ok := collection.FirstMatch(r.rules, tool, project, name)
	if !ok {
		return collection.Rule{}, &collection.PlacementError{Namespace: ns, Tool: tool, Project: project, Stack: name}
	}

	return rule, nil
}

// namedCollections answers the stable ID of the collections of its map.
type namedCollections struct {
	ids map[string]string
}

func (c namedCollections) CollectionID(_ context.Context, obj identity.Object) (string, bool, error) {
	id, ok := c.ids[obj.CollectionName()]

	return id, ok, nil
}

func (c namedCollections) CollectionOf(context.Context, identity.Object) (string, bool, error) {
	return "", false, nil
}

// recordingWorkspaces is stubWorkspaces whose Create records the placement of
// each workspace that the handler makes.
type recordingWorkspaces struct {
	stubWorkspaces

	mu         sync.Mutex
	placements []workspace.Placement
	names      []string
}

func (w *recordingWorkspaces) Create(
	ctx context.Context, ref workspace.Ref, p workspace.Placement,
) (workspace.Workspace, error) {
	w.mu.Lock()
	w.placements = append(w.placements, p)
	w.names = append(w.names, ref.Name.String())
	w.mu.Unlock()

	return w.stubWorkspaces.Create(ctx, ref, p)
}

// workspaceRule returns an OpenTofu rule that matches the workspace name and
// places it in the named collection.
func workspaceRule(id, name, collectionID, collectionName string, position int) collection.Rule {
	return collection.Rule{
		CreatedAt: time.Unix(1, 0), ID: id, Namespace: "acme", Tool: collection.ToolOpenTofu,
		Project: collection.Pattern("*"), Stack: collection.Pattern(name),
		CollectionID: collectionID, CollectionName: collection.Name(collectionName),
		CreatedBy: "tester", Position: position,
	}
}

// projectPlacer returns the Placer that the server wires: the resolver of the
// TFE adapter over rules and collections, as the Placer of the workspaces.
func projectPlacer(rules tofuunit.PlacementRules, collections tofuunit.PlacementCollections) *tofuunit.Placer {
	return &tofuunit.Placer{
		Rules:       tfe.NewPlacementResolver(rules, collections),
		Collections: collections,
	}
}

// postWorkspaceWithProject sends the workspace create that the TFE protocol
// sends, with the project in the attributes of the body.
func postWorkspaceWithProject(t *testing.T, h http.Handler, name, project string) *httptest.ResponseRecorder {
	t.Helper()

	body := `{"data":{"type":"workspaces","attributes":{"name":"` + name + `"`
	if project != "" {
		body += `,"project":"` + project + `"`
	}
	body += `}}}`

	req := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/api/v2/organizations/acme/workspaces", strings.NewReader(body),
	)
	req.Header.Set("Authorization", "Bearer test-token")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// newPlacedHandlerAudit returns a production Handler whose audit store is
// log, for the tests that read the entries of a refusal.
func newPlacedHandlerAudit(
	t *testing.T, placer *tofuunit.Placer, workspaces tfe.WorkspaceService, log audit.Store,
) *tfe.Handler {
	t.Helper()

	handler, err := tfe.NewHandler(tfe.Config{
		Registry:       nil,
		Authenticator:  tokenAuthenticator{},
		Authorizer:     allowAll(),
		AddressGate:    nil,
		Logger:         slog.New(slog.DiscardHandler),
		Namespaces:     newTestNamespaces(t),
		Workspaces:     workspaces,
		OutputChecker:  nil,
		BaseURL:        baseurl.Resolver{},
		Audit:          log,
		Gate:           nil,
		MaxStateBytes:  0,
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		Sessions:       nil,
		SessionPolicy:  nil,
		StateGuard:     stategate.Off("the test keeps no gates"),
		Placer:         placer,
		Pools:          nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return handler
}

// placementErrorItem is one error of a JSON:API error document.
type placementErrorItem struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// placementErrorDoc is the error document of a refused workspace create.
type placementErrorDoc struct {
	Errors []placementErrorItem `json:"errors"`
}

// projectRules returns the rules and collections of the project tests: one
// rule that matches web* in from-rules, and the collections payments and
// from-rules.
func projectRules() (*orderedRules, namedCollections) {
	rules := &orderedRules{
		mu:       sync.Mutex{},
		rules:    []collection.Rule{workspaceRule("rule-1", "web*", "col-rules", "from-rules", 1)},
		projects: nil,
	}
	collections := namedCollections{ids: map[string]string{"payments": "col-pay", "from-rules": "col-rules"}}

	return rules, collections
}

// newRecordingWorkspaces returns a workspace store that records placements.
func newRecordingWorkspaces() *recordingWorkspaces {
	return &recordingWorkspaces{
		stubWorkspaces: stubWorkspaces{},
		mu:             sync.Mutex{},
		placements:     nil,
		names:          nil,
	}
}

// TestWorkspaceProjectWins proves that the project of a workspace create
// names the collection of the workspace and wins over the rules.
func TestWorkspaceProjectWins(t *testing.T) {
	t.Parallel()

	rules, collections := projectRules()
	workspaces := newRecordingWorkspaces()
	h := newPlacedHandler(t, projectPlacer(rules, collections), workspaces)

	rec := postWorkspaceWithProject(t, h, "payments-web", "payments")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %s, want 201", rec.Code, rec.Body.String())
	}

	if got := workspaces.placements[0]; got.Collection.String() != "acme/payments" ||
		got.CollectionID != "col-pay" {
		t.Fatalf("the workspace went into %s (%s), want acme/payments (col-pay)", got.Collection, got.CollectionID)
	}

	if !strings.Contains(workspaces.placements[0].Entry.Version, "project=payments") {
		t.Fatalf(
			"audit entry %q does not name the project",
			workspaces.placements[0].Entry.Version,
		)
	}

	if !strings.Contains(workspaces.placements[0].Entry.Version, "to=col-pay") {
		t.Fatalf("audit entry %q does not name the collection ID", workspaces.placements[0].Entry.Version)
	}
}

// TestWorkspaceRulePlacesName proves that the rules place the workspace when
// no project is set.
func TestWorkspaceRulePlacesName(t *testing.T) {
	t.Parallel()

	rules, collections := projectRules()
	workspaces := newRecordingWorkspaces()
	h := newPlacedHandler(t, projectPlacer(rules, collections), workspaces)

	rec := postWorkspaceWithProject(t, h, "web-prod", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %s, want 201", rec.Code, rec.Body.String())
	}

	got := workspaces.placements[0]
	if got.Collection.String() != "acme/from-rules" || got.CollectionID != "col-rules" {
		t.Fatalf(
			"the workspace went into %s (%s), want acme/from-rules (col-rules)",
			got.Collection,
			got.CollectionID,
		)
	}

	if !strings.Contains(got.Entry.Version, "rule=rule-1") {
		t.Fatalf("audit entry %q does not name the rule", got.Entry.Version)
	}
}

// TestWorkspaceProjectPlacement proves that a workspace with no collection is
// refused with the fixes and an audit entry that names the unit.
func TestWorkspaceProjectPlacement(t *testing.T) {
	t.Parallel()

	_, collections := projectRules()
	log := newTestAudit()
	none := &orderedRules{mu: sync.Mutex{}, rules: nil, projects: nil}
	workspaces := newRecordingWorkspaces()
	h := newPlacedHandlerAudit(t, projectPlacer(none, collections), workspaces, log)

	rec := postWorkspaceWithProject(t, h, "orphan", "missing")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d %s, want 422", rec.Code, rec.Body.String())
	}

	var doc placementErrorDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Errors) != 1 {
		t.Fatalf("decode the answer %s: %v", rec.Body.String(), err)
	}

	if doc.Errors[0].Code != errcode.PlacementNoMatch {
		t.Fatalf("errorCode = %q, want %s", doc.Errors[0].Code, errcode.PlacementNoMatch)
	}

	for _, want := range []string{`set "project"`, "make the collection"} {
		if !strings.Contains(doc.Errors[0].Detail, want) {
			t.Fatalf("answer %s does not name %q", doc.Errors[0].Detail, want)
		}
	}

	if len(workspaces.placements) != 0 {
		t.Fatal("a refused create made a workspace")
	}

	entries, err := log.List(t.Context(), "acme", audit.Page{Size: 0, Before: 0})
	if err != nil || len(entries.Entries) != 1 {
		t.Fatalf("refusal audit has %d entries, %v, want 1", len(entries.Entries), err)
	}

	e := entries.Entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Object != "opentofu:acme/orphan" {
		t.Errorf("refusal audit = %+v, want a denial that names the unit", e)
	}
}
