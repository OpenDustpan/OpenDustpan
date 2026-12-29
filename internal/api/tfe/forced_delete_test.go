package tfe_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/placementtest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type forcedDeleteStore interface {
	workspaceFixtureStore
	workspace.ClaimDeleted
	audit.Store
	Triggers() trigger.Store
}

func TestForcedWorkspaceDelete(t *testing.T) {
	t.Parallel()
	t.Run("SQLite", func(t *testing.T) {
		t.Parallel()
		store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if closeErr := store.Close(); closeErr != nil {
				t.Error(closeErr)
			}
		})
		checkForcedDelete(t, store)
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		t.Parallel()
		base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
		if base == "" {
			t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run")
		}
		// This package has no migrated template. Migrate the public schema of a fresh clone.
		u, err := url.Parse(pgtest.MigratedURLWithTimeout(t, base, "template0", time.Minute))
		if err != nil {
			t.Fatal("invalid clone URL")
		}
		q := u.Query()
		q.Set("search_path", "public")
		u.RawQuery = q.Encode()
		store, err := postgres.Open(t.Context(), u.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(store.Close)
		checkForcedDelete(t, store)
	})
}

func checkForcedDelete(t *testing.T, store forcedDeleteStore) {
	t.Helper()
	ctx := t.Context()
	namespaces, workspaces, ws := newWorkspaceServices(t, store, newRepeatClock())
	tr := declareFollower(t, store, workspaces, ws)
	probe := &deleteProbe{WorkspaceService: workspaces, calls: 0}
	auth := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitManage: true}}
	newHandler := func() http.Handler {
		t.Helper()
		handler, err := tfe.NewHandler(tfe.Config{
			Registry:       nil,
			Authenticator:  storedTokenAuthenticator{},
			Authorizer:     auth,
			AddressGate:    nil,
			Logger:         slog.New(slog.DiscardHandler),
			Namespaces:     namespaces,
			Workspaces:     probe,
			OutputChecker:  nil,
			BaseURL:        baseurl.Resolver{},
			Audit:          store,
			Gate:           nil,
			MaxStateBytes:  0,
			OnAuditFailure: nil,
			DenialLimiter:  nil,
			Sessions:       nil,
			SessionPolicy:  nil,
			StateGuard:     stategate.Off("the test keeps no gates"),
			Placer:         testPlacer(),
			Pools:          nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		return handler
	}
	handler := newHandler()
	before, readErr := store.GetWorkspace(ctx, ws.Ref)
	if readErr != nil {
		t.Fatal(readErr)
	}
	checkDenial := func(objectID string) {
		t.Helper()
		calls := probe.calls
		denied := sendForcedDelete(t, handler, store, tr, http.StatusForbidden)
		const reason = "denied by policy on DELETE /api/v2/organizations/{organization}/workspaces/{workspace}"
		if probe.calls != calls || denied.ObjectID != objectID ||
			denied.Outcome != audit.OutcomeDenied || denied.Reason != reason || len(denied.Changes) != 0 {
			t.Fatal("refusal called the workspace service or recorded an incorrect denial")
		}
	}
	checkDenial(ws.ID.String())
	live, readErr := store.GetWorkspace(ctx, ws.Ref)
	if readErr != nil || !reflect.DeepEqual(live, before) {
		t.Fatalf("refusal changed the workspace: %v", readErr)
	}
	checkFollowerKept(t, store, tr)
	delete(auth.deny, identity.ActionUnitManage)
	success := sendForcedDelete(t, handler, store, tr, http.StatusNoContent)
	checkDeletedWorkspace(t, store, ws, success)
	// The forced delete removes only the source. The follower and its
	// declaration stay.
	checkFollowerKept(t, store, tr)

	// A refused request gives the same answer when the workspace is gone.
	auth.deny[identity.ActionUnitManage] = true
	// Use a fresh denial limiter so it does not combine the two refusals.
	handler = newHandler()
	checkDenial("")
}

type deleteProbe struct {
	tfe.WorkspaceService

	calls int
}

func (p *deleteProbe) Get(ctx context.Context, ref workspace.Ref) (workspace.Workspace, error) {
	p.calls++
	return p.WorkspaceService.Get(ctx, ref)
}

func (p *deleteProbe) ForceDelete(
	ctx context.Context, ref workspace.Ref, checked workspace.CheckedState, e audit.Entry,
) error {
	p.calls++
	return p.WorkspaceService.ForceDelete(ctx, ref, checked, e)
}

func declareFollower(
	t *testing.T,
	store forcedDeleteStore,
	workspaces *workspace.Service,
	ws workspace.Workspace,
) trigger.Trigger {
	t.Helper()
	ctx := t.Context()
	ns, err := store.GetNamespace(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	follower, err := workspaces.Create(
		ctx,
		workspace.Ref{Namespace: "acme", Name: "private-follower"},
		placementtest.Workspace(t, store, ns.Fence()),
	)
	if err != nil {
		t.Fatal(err)
	}
	tr := trigger.Trigger{
		ID:        "private-trigger",
		Kind:      trigger.KindFollows,
		Unit:      graph.Unit{Namespace: "acme", Tool: "opentofu", ID: follower.ID.String()},
		Source:    graph.Unit{Namespace: "acme", Tool: "opentofu", ID: ws.ID.String()},
		Enabled:   true,
		Frequency: trigger.Frequency{Preset: "", Cron: ""},
		LastSaver: "alice",
		RunAsID:   "",
		Paths:     trigger.StoredPaths(""), LastSaverID: "prn-alice",
	}
	entry := placementtest.Entry(ns.Name)
	entry.Action = "trigger:put"
	if putErr := store.Triggers().Put(ctx, tr, ns.Fence(), entry); putErr != nil {
		t.Fatal(putErr)
	}
	return tr
}

func sendForcedDelete(
	t *testing.T,
	handler http.Handler,
	store audit.Store,
	tr trigger.Trigger,
	status int,
) audit.Entry {
	t.Helper()
	ctx := t.Context()
	before := deleteAudit(t, store, "acme")
	server := deleteAudit(t, store, audit.ServerScope)
	req := httptest.NewRequestWithContext(
		ctx,
		http.MethodDelete,
		"/api/v2/organizations/acme/workspaces/web",
		http.NoBody,
	)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	after := deleteAudit(t, store, "acme")
	if len(deleteAudit(t, store, audit.ServerScope)) != len(server) {
		t.Fatal("workspace delete wrote a server audit entry")
	}
	if len(after) != len(before)+1 {
		t.Fatalf("status %d, added %d entries", rec.Code, len(after)-len(before))
	}
	e := after[0]
	checkDeleteScope(t, rec, e, tr)
	const refusal = `{"errors":[{"status":"403","code":"access.denied","title":"forbidden",` +
		`"detail":"forbidden: the action unit:manage on opentofu:acme/web was refused"}]}` + "\n"
	body := ""
	if status == http.StatusForbidden {
		body = refusal
	}
	if rec.Code != status || rec.Body.String() != body {
		t.Fatalf("got %d %q, want %d %q", rec.Code, rec.Body.String(), status, body)
	}
	return e
}

func checkDeleteScope(t *testing.T, rec *httptest.ResponseRecorder, e audit.Entry, tr trigger.Trigger) {
	t.Helper()
	data, err := json.Marshal([]any{rec.Header(), rec.Body.String(), e})
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"private-follower", string(tr.ID), tr.Unit.ID} {
		if strings.Contains(string(data), value) {
			t.Fatal("response or audit contains follower details")
		}
	}
	if e.Kind != audit.KindChange || e.Action != string(identity.ActionUnitManage) ||
		e.Object != "opentofu:acme/web" || e.Namespace != "acme" || e.Subject != "tester" || e.TokenID != storedTokenID {
		t.Fatal("wrong delete audit scope or caller")
	}
}

func checkDeletedWorkspace(t *testing.T, store forcedDeleteStore, ws workspace.Workspace, success audit.Entry) {
	t.Helper()
	ctx := t.Context()
	want := audit.Change{Key: "dependents", New: "1", Old: nil, Layer: "", TakesEffect: ""}
	if success.Outcome != audit.OutcomeSuccess || success.ObjectID != ws.ID.String() || len(success.Changes) != 1 ||
		success.Changes[0] != want {
		t.Fatal("wrong outcome, workspace ID or dependent count")
	}
	if _, err := store.GetWorkspace(ctx, ws.Ref); !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("live lookup: %v", err)
	}
	gone, ok, err := store.DeletedWorkspace(ctx, ws.ID)
	if err != nil || !ok || gone.Ref != ws.Ref || gone.ID != ws.ID {
		t.Fatalf("missing deleted workspace: %v", err)
	}
}

func checkFollowerKept(t *testing.T, store forcedDeleteStore, tr trigger.Trigger) {
	t.Helper()
	ctx := t.Context()
	follower, err := store.GetWorkspace(ctx, workspace.Ref{Namespace: "acme", Name: "private-follower"})
	if err != nil || follower.ID.String() != tr.Unit.ID {
		t.Fatalf("follower workspace: %v", err)
	}
	got, err := store.Triggers().Get(ctx, "acme", tr.ID)
	if err != nil || got.Unit != tr.Unit || got.Source != tr.Source || got.Kind != tr.Kind || !got.Enabled {
		t.Fatalf("follower trigger: %v", err)
	}
}

func deleteAudit(t *testing.T, store audit.Store, scope namespace.Name) []audit.Entry {
	t.Helper()
	list, err := store.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	return list.Entries
}
