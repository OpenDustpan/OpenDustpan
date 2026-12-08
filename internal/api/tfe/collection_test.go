package tfe_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// newPlacedHandler returns a production Handler over stubWorkspaces whose
// Placer is placer and whose workspace service is workspaces.
func newPlacedHandler(t *testing.T, placer *tofuunit.Placer, workspaces tfe.WorkspaceService) *tfe.Handler {
	t.Helper()

	return newPlacedHandlerEntries(t, placer, workspaces, newTestAudit())
}

// newPlacedHandlerEntries is newPlacedHandler with the audit store of the test.
func newPlacedHandlerEntries(
	t *testing.T, placer *tofuunit.Placer, workspaces tfe.WorkspaceService, entries *testAudit,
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
		Audit:          entries,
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

// noCollectionWorkspaces is stubWorkspaces with the answer of the real service
// for a workspace in no collection: a lock and a declare return
// collection.ErrNoCollection. The service tests prove that the service gives
// that answer; this stub proves that the handler maps it.
type noCollectionWorkspaces struct{ stubWorkspaces }

func (noCollectionWorkspaces) LockForJobInCollection(
	_ context.Context, _ workspace.ID, _, _, _ string,
) (workspace.Workspace, error) {
	return workspace.Workspace{}, collection.ErrNoCollection
}

func (noCollectionWorkspaces) BeginStateInCollection(
	_ context.Context, _ workspace.ID, _ string, _ workspace.NewState, _ workspace.Authority,
) (workspace.PendingState, error) {
	return workspace.PendingState{}, collection.ErrNoCollection
}

// TestWriteToAWorkspaceInNoCollectionIsRefused proves that a lock and a state
// version create on an existing workspace that no collection holds answer 409
// with the code unit.no-collection and name the move command. A Placer that
// cannot check the workspace refuses the same writes with 501.
func TestWriteToAWorkspaceInNoCollectionIsRefused(t *testing.T) {
	t.Parallel()

	noCollection := &tofuunit.Placer{
		Rules: fixedRules{none: false}, Collections: fixedCollections{missing: true},
	}

	requests := []struct {
		name   string
		target string
		body   string
	}{
		{"lock", "/api/v2/workspaces/ws-test123/actions/lock", `{"data":{}}`},
		{
			"state version create", "/api/v2/workspaces/ws-test123/state-versions",
			stateCreateBody(4, stateCreateOutputs()),
		},
	}

	cases := []struct {
		name       string
		placer     *tofuunit.Placer
		wantStatus int
		wantText   string
	}{
		{"unit in no collection", noCollection, http.StatusConflict, "unit.no-collection"},
		{"no placer", nil, http.StatusNotImplemented, "placement.unavailable"},
	}

	for _, tc := range cases {
		for _, rq := range requests {
			t.Run(tc.name+"/"+rq.name, func(t *testing.T) {
				t.Parallel()

				req := httptest.NewRequestWithContext(
					t.Context(), http.MethodPost, rq.target, strings.NewReader(rq.body),
				)
				req.Header.Set("Authorization", "Bearer test-token")

				rec := httptest.NewRecorder()
				newPlacedHandler(
					t,
					tc.placer,
					noCollectionWorkspaces{stubWorkspaces: stubWorkspaces{}},
				).ServeHTTP(rec, req)

				if rec.Code != tc.wantStatus || !strings.Contains(rec.Body.String(), tc.wantText) {
					t.Fatalf(
						"%s = %d %s, want %d with %q",
						rq.name,
						rec.Code,
						rec.Body.String(),
						tc.wantStatus,
						tc.wantText,
					)
				}

				if tc.placer != nil && !strings.Contains(rec.Body.String(), "unit-collection") {
					t.Fatalf("%s answer %s does not name the move command", rq.name, rec.Body.String())
				}
			})
		}
	}
}

// acceptingWorkspaces is stubWorkspaces with a service that lets every lock and
// every declare through, and whose GetByID reports a workspace that no
// collection holds. Only the handler can refuse a write to it.
type acceptingWorkspaces struct{ stubWorkspaces }

func (acceptingWorkspaces) GetByID(ctx context.Context, id workspace.ID) (workspace.Workspace, error) {
	w, err := stubWorkspaces{}.GetByID(ctx, id)
	if err != nil {
		return workspace.Workspace{}, err
	}

	w.InCollection = false

	return w, nil
}

func (acceptingWorkspaces) LockForJobInCollection(
	ctx context.Context, id workspace.ID, holder, reason, jobID string,
) (workspace.Workspace, error) {
	return stubWorkspaces{}.LockForJobInCollection(ctx, id, holder, reason, jobID)
}

// TestHandlerRefusesAWorkspaceInNoCollectionWhenTheServiceDoesNot proves the
// handler layer alone: the service accepts the write, the read of the workspace
// reports no collection, and the handler answers 409 with unit.no-collection.
func TestHandlerRefusesAWorkspaceInNoCollectionWhenTheServiceDoesNot(t *testing.T) {
	t.Parallel()

	placer := &tofuunit.Placer{
		Rules: fixedRules{none: false}, Collections: fixedCollections{missing: false},
	}

	requests := []struct {
		name   string
		target string
		body   string
	}{
		{"lock", "/api/v2/workspaces/ws-test123/actions/lock", `{"data":{}}`},
		{
			"state version create", "/api/v2/workspaces/ws-test123/state-versions",
			stateCreateBody(4, stateCreateOutputs()),
		},
	}

	for _, rq := range requests {
		t.Run(rq.name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequestWithContext(
				t.Context(), http.MethodPost, rq.target, strings.NewReader(rq.body),
			)
			req.Header.Set("Authorization", "Bearer test-token")

			rec := httptest.NewRecorder()
			entries := newTestAudit()
			newPlacedHandlerEntries(
				t, placer, acceptingWorkspaces{stubWorkspaces: stubWorkspaces{}}, entries,
			).ServeHTTP(rec, req)

			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "unit.no-collection") {
				t.Fatalf("%s = %d %s, want 409 with unit.no-collection", rq.name, rec.Code, rec.Body.String())
			}

			denied := deniedEntriesWithReason(entries, "workspace is in no collection")
			if len(denied) != 1 || denied[0].Action != string(identity.ActionUnitWrite) {
				t.Fatalf("%s entries = %+v, want one denied unit:write entry with the reason", rq.name, denied)
			}
		})
	}
}

// TestServiceRefusalForNoCollectionIsAudited proves the audit entry of the
// race: the read of the handler reports a collection, the check of the handler
// passes, and the service then refuses with collection.ErrNoCollection. The
// answer is 409, and the handler writes exactly one denied entry. The entry
// does not rely on the check of the handler, which the service refusal
// bypasses.
func TestServiceRefusalForNoCollectionIsAudited(t *testing.T) {
	t.Parallel()

	placer := &tofuunit.Placer{
		Rules: fixedRules{none: false}, Collections: fixedCollections{missing: false},
	}

	requests := []struct {
		name   string
		target string
		body   string
	}{
		{"lock", "/api/v2/workspaces/ws-test123/actions/lock", `{"data":{}}`},
		{
			"state version create", "/api/v2/workspaces/ws-test123/state-versions",
			stateCreateBody(4, stateCreateOutputs()),
		},
	}

	for _, rq := range requests {
		t.Run(rq.name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequestWithContext(
				t.Context(), http.MethodPost, rq.target, strings.NewReader(rq.body),
			)
			req.Header.Set("Authorization", "Bearer test-token")

			rec := httptest.NewRecorder()
			entries := newTestAudit()
			newPlacedHandlerEntries(
				t, placer, noCollectionWorkspaces{stubWorkspaces: stubWorkspaces{}}, entries,
			).ServeHTTP(rec, req)

			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "unit.no-collection") {
				t.Fatalf("%s = %d %s, want 409 with unit.no-collection", rq.name, rec.Code, rec.Body.String())
			}

			denied := deniedEntriesWithReason(entries, "workspace is in no collection")
			if len(denied) != 1 || denied[0].Action != string(identity.ActionUnitWrite) {
				t.Fatalf("%s entries = %+v, want one denied unit:write entry with the reason", rq.name, denied)
			}
		})
	}
}

// TestPlacementOffRefusalIsAudited proves that a write that the Placer cannot
// check writes one denied entry with the unit and the reason. The call stays
// refused: the answer is 501.
func TestPlacementOffRefusalIsAudited(t *testing.T) {
	t.Parallel()

	requests := []struct {
		name   string
		target string
		body   string
	}{
		{"lock", "/api/v2/workspaces/ws-test123/actions/lock", `{"data":{}}`},
		{
			"state version create", "/api/v2/workspaces/ws-test123/state-versions",
			stateCreateBody(4, stateCreateOutputs()),
		},
	}

	for _, rq := range requests {
		t.Run(rq.name, func(t *testing.T) {
			t.Parallel()

			entries := newTestAudit()
			req := httptest.NewRequestWithContext(
				t.Context(), http.MethodPost, rq.target, strings.NewReader(rq.body),
			)
			req.Header.Set("Authorization", "Bearer test-token")

			rec := httptest.NewRecorder()
			newPlacedHandlerEntries(
				t, nil, noCollectionWorkspaces{stubWorkspaces: stubWorkspaces{}}, entries,
			).ServeHTTP(rec, req)

			if rec.Code != http.StatusNotImplemented {
				t.Fatalf("%s = %d %s, want 501", rq.name, rec.Code, rec.Body.String())
			}

			denied := placementOffEntries(entries)
			if len(denied) != 1 || denied[0].Action != string(identity.ActionUnitWrite) {
				t.Fatalf("entries = %+v, want one denied unit:write entry with the reason", denied)
			}
		})
	}
}

// placementOffEntries returns the denied entries of a placement that is off.
func placementOffEntries(entries *testAudit) []audit.Entry {
	return deniedEntriesWithReason(entries, "workspace placement is not enabled")
}

// deniedEntriesWithReason returns the denied entries whose reason starts with
// reason. The recorder appends the route to the reason.
func deniedEntriesWithReason(entries *testAudit, reason string) []audit.Entry {
	entries.mu.Lock()
	defer entries.mu.Unlock()

	var denied []audit.Entry

	for i := range entries.entries {
		e := &entries.entries[i]
		if e.Outcome == audit.OutcomeDenied && strings.HasPrefix(e.Reason, reason) {
			denied = append(denied, *e)
		}
	}

	return denied
}

// createRefusingWorkspaces is stubWorkspaces whose create returns
// collection.ErrNoCollection, as the service does when a defect of the Placer
// lets a create through with no complete placement.
type createRefusingWorkspaces struct{ stubWorkspaces }

func (createRefusingWorkspaces) Create(
	_ context.Context, _ workspace.Ref, _ workspace.Placement,
) (workspace.Workspace, error) {
	return workspace.Workspace{}, collection.ErrNoCollection
}

// internalErrorWorkspaces is stubWorkspaces whose create returns a plain
// internal error, not a refusal for no collection.
type internalErrorWorkspaces struct{ stubWorkspaces }

func (internalErrorWorkspaces) Create(
	_ context.Context, _ workspace.Ref, _ workspace.Placement,
) (workspace.Workspace, error) {
	return workspace.Workspace{}, errStoreDown
}

// createFreshWorkspace sends the create of the workspace "fresh" in the
// namespace acme to a handler with placer and workspaces, and returns the
// answer and the audit entries.
func createFreshWorkspace(
	t *testing.T, placer *tofuunit.Placer, workspaces tfe.WorkspaceService,
) (*httptest.ResponseRecorder, *testAudit) {
	t.Helper()

	rec := httptest.NewRecorder()
	entries := newTestAudit()
	newPlacedHandlerEntries(t, placer, workspaces, entries).ServeHTTP(rec, workspaceRequest(
		t, http.MethodPost, "/api/v2/organizations/acme/workspaces", createBody("fresh"),
	))

	return rec, entries
}

// entriesWithAction returns the denied entries with the action.
func entriesWithAction(entries *testAudit, action identity.Action) []audit.Entry {
	entries.mu.Lock()
	defer entries.mu.Unlock()

	var found []audit.Entry

	for i := range entries.entries {
		e := &entries.entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == string(action) {
			found = append(found, *e)
		}
	}

	return found
}

// TestCreateRefusalForNoCollectionIsAudited proves that a refusal of the
// service for a create with collection.ErrNoCollection answers 409 and writes
// exactly one denied unit:write entry for the new unit. The entry does not
// rely on the Placer: the test passes a Placer that places the workspace, so
// only the handler can write the entry.
func TestCreateRefusalForNoCollectionIsAudited(t *testing.T) {
	t.Parallel()

	rec, entries := createFreshWorkspace(
		t, testPlacer(), createRefusingWorkspaces{stubWorkspaces: stubWorkspaces{}},
	)

	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "unit.no-collection") {
		t.Fatalf("create = %d %s, want 409 with unit.no-collection", rec.Code, rec.Body.String())
	}

	obj, err := tofuunit.Object(workspace.Ref{Namespace: "acme", Name: "fresh"})
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	denied := deniedEntriesWithReason(entries, "workspace is in no collection")
	if len(denied) != 1 || denied[0].Action != string(identity.ActionUnitWrite) ||
		denied[0].Object != obj.String() {
		t.Fatalf("entries = %+v, want one denied unit:write entry for %s", denied, obj)
	}
}

// TestCreateInternalErrorWritesNoNoCollectionEntry proves that the entry of a
// refusal for no collection depends on the error: a create that fails with
// any other error writes no such entry.
func TestCreateInternalErrorWritesNoNoCollectionEntry(t *testing.T) {
	t.Parallel()

	rec, entries := createFreshWorkspace(
		t, testPlacer(), internalErrorWorkspaces{stubWorkspaces: stubWorkspaces{}},
	)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("create = %d %s, want 500", rec.Code, rec.Body.String())
	}

	if denied := deniedEntriesWithReason(entries, "workspace is in no collection"); len(denied) != 0 {
		t.Fatalf("entries = %+v, want none for an internal error", denied)
	}
}

// TestCreatePlacerRefusalWritesOnlyThePlacerEntry proves that a refusal of the
// Placer on create writes exactly one denied collection:create-unit entry and
// no unit:write entry: the handler does not add an entry of its own for a
// refusal that the Placer recorded.
func TestCreatePlacerRefusalWritesOnlyThePlacerEntry(t *testing.T) {
	t.Parallel()

	placer := &tofuunit.Placer{Rules: fixedRules{none: true}, Collections: fixedCollections{missing: false}}

	rec, entries := createFreshWorkspace(t, placer, stubWorkspaces{})

	if rec.Code == http.StatusCreated {
		t.Fatalf("create = %d %s, want a refusal", rec.Code, rec.Body.String())
	}

	if got := entriesWithAction(entries, identity.ActionCollectionCreateUnit); len(got) != 1 {
		t.Fatalf("collection:create-unit entries = %+v, want exactly one", got)
	}

	if got := entriesWithAction(entries, identity.ActionUnitWrite); len(got) != 0 {
		t.Fatalf("unit:write entries = %+v, want none", got)
	}
}
