package dustpan_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// addNamespace stores the namespace name.
func addNamespace(t *testing.T, st *sqlite.Store, name namespace.Name) {
	t.Helper()

	err := st.CreateNamespace(t.Context(), namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.Unix(0, 0), Name: name, PrimaryInstallation: installationName,
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	})
	if err != nil {
		t.Fatalf("create namespace %s: %v", name, err)
	}
}

// totalOf returns the total of a list answer, and -1 for an answer with none.
func totalOf(t *testing.T, body string) int64 {
	t.Helper()

	answer := struct {
		Total *int64 `json:"total"`
	}{Total: nil}

	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}

	if answer.Total == nil {
		return -1
	}

	return *answer.Total
}

// TestListsHideALimitedNamespace proves that no list of namespaces names a namespace
// whose read an access limit forbids, and that no total counts it. A grant on the
// namespace and a grant on the installation do not lift the limit.
func TestListsHideALimitedNamespace(t *testing.T) {
	t.Parallel()

	const policy = `forbid (principal, action == OpenDustpan::Action::"namespace:read", resource);`

	for _, tc := range []struct {
		name, path   string
		installation bool
		// before and after are the totals without the limit and with it.
		before, after int64
	}{
		{"namespaces, grants on each", "/api/server/namespaces", false, 2, 1},
		{"namespaces, a grant on the installation", "/api/server/namespaces", true, 2, 1},
		{"my namespaces", "/api/dustpan/v1/me/access/objects?type=namespace", false, 2, 1},
		{"my units", "/api/dustpan/v1/me/access/objects?type=unit", false, 2, 1},
		{
			"my administration", "/api/dustpan/v1/me/access/objects?type=namespace&action=namespace:read-settings",
			false, 2, 1,
		},
		{
			"my namespaces, a grant on the installation", "/api/dustpan/v1/me/access/objects?type=namespace",
			true, 0, 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv, st := discoveryServer(t, "")
			addNamespace(t, st, "globex")

			if tc.installation {
				grantRole(t, st, "alice", access.RoleSiteAdministrator, identity.ServerObject())
			} else {
				grantRole(t, st, "alice", access.RoleAdmin, identity.NamespaceObject("acme"))
				grantRole(t, st, "alice", access.RoleAdmin, identity.NamespaceObject("globex"))
			}

			code, body := discoveryTFEGet(t, srv, discoveryAliceToken, tc.path)
			if code != http.StatusOK || totalOf(t, body) != tc.before {
				t.Fatalf("with no limit: %d %s, want 200 and the total %d", code, body, tc.before)
			}

			putLimit(t, st, gate.NamespaceScope("acme"), policy)

			code, body = discoveryTFEGet(t, srv, discoveryAliceToken, tc.path)
			if code != http.StatusOK || strings.Contains(body, "acme") || totalOf(t, body) != tc.after {
				t.Errorf("under the limit: %d %s, want 200, no acme and the total %d", code, body, tc.after)
			}
		})
	}
}

// seedFollower stores a disabled trigger that starts the workspace b after the
// workspace a, and returns the stable ID of a.
func seedFollower(t *testing.T, st *sqlite.Store) string {
	t.Helper()

	ids := make(map[string]string, 2)

	for _, name := range []workspace.Name{"a", "b"} {
		w, err := st.GetWorkspace(t.Context(), workspace.Ref{Namespace: "acme", Name: name})
		if err != nil {
			t.Fatalf("get workspace %s: %v", name, err)
		}

		ids[name.String()] = w.ID.String()
	}

	fence, _ := storetest.GrantWrite(t, st, identity.NamespaceObject("acme"), time.Unix(0, 0), "trigger:test")

	err := st.Triggers().Put(t.Context(), trigger.Trigger{
		ID: "follow-a", Kind: trigger.KindFollows,
		Unit:    graph.Unit{Namespace: "acme", Tool: "opentofu", ID: ids["b"]},
		Source:  graph.Unit{Namespace: "acme", Tool: "opentofu", ID: ids["a"]},
		Enabled: false, Frequency: trigger.Frequency{Preset: "", Cron: ""},
		LastSaver: "operator", RunAsID: "", LastSaverID: "prn-alice", Paths: trigger.Paths{},
	}, fence, flowEntry("trigger:put"))
	if err != nil {
		t.Fatalf("put the trigger: %v", err)
	}

	return ids["a"]
}

// deleteDiscoveryWorkspaces deletes the workspaces a and b, so that both are deleted
// units that keep their collection.
func deleteDiscoveryWorkspaces(t *testing.T, st *sqlite.Store) {
	t.Helper()

	fence, _ := storetest.GrantWrite(t, st, identity.NamespaceObject("acme"), time.Unix(0, 0), "workspace:test")

	for _, name := range []workspace.Name{"a", "b"} {
		ref := workspace.Ref{Namespace: "acme", Name: name}
		w, err := st.GetWorkspace(t.Context(), ref)
		if err != nil {
			t.Fatalf("get workspace %s: %v", name, err)
		}

		checked, err := workspace.NewCheckedState(w.ID, "", workspace.ResourcesNone)
		if err != nil {
			t.Fatalf("checked state of workspace %s: %v", name, err)
		}

		err = st.DeleteWorkspace(
			t.Context(), ref, workspace.DeleteGuard{State: checked, Mode: workspace.DeleteSafe}, fence,
			inventory.Deletion{
				Entry: flowEntry("workspace:delete"), PurgeAfter: time.Unix(0, 0).Add(time.Hour),
			},
		)
		if err != nil {
			t.Fatalf("delete workspace %s: %v", name, err)
		}
	}
}

// TestInventoryListsHideALimitedObject proves that the lists of deleted units, of
// followers and of collections leave out an object whose read an access limit forbids,
// for a caller with a grant on the namespace.
func TestInventoryListsHideALimitedObject(t *testing.T) {
	t.Parallel()

	const (
		units = `forbid (principal, action == OpenDustpan::Action::"unit:read", resource)
when { context.unit.collection == "team-b" };`
		collections = `forbid (principal, action == OpenDustpan::Action::"collection:read", resource);`
		base        = "/api/dustpan/v1/namespaces/acme/"
	)

	for _, tc := range []struct {
		name   string
		list   func(t *testing.T, st *sqlite.Store) string
		scope  gate.Scope
		policy string
		// shown is in both answers, and hidden only in the answer with no limit.
		shown, hidden string
	}{
		{
			"deleted units", func(t *testing.T, st *sqlite.Store) string {
				t.Helper()
				deleteDiscoveryWorkspaces(t, st)

				return base + "deleted-units"
			},
			gate.NamespaceScope("acme"), units, `"name":"a"`, `"name":"b"`,
		},
		{
			"followers", func(t *testing.T, st *sqlite.Store) string {
				t.Helper()

				return base + "units/" + seedFollower(t, st) + "/dependents"
			},
			gate.NamespaceScope("acme"), units, `"complete":false`, `"name":"b"`,
		},
		{
			"collections", func(t *testing.T, _ *sqlite.Store) string {
				t.Helper()

				return base + "collections"
			},
			gate.CollectionScope("acme", "team-b"), collections, `"name":"team-a"`, `"name":"team-b"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv, st := discoveryServer(t, "")
			grantRole(t, st, "alice", access.RoleAdmin, identity.NamespaceObject("acme"))

			path := tc.list(t, st)

			code, body := discoveryTFEGet(t, srv, discoveryAliceToken, path)
			if code != http.StatusOK || !strings.Contains(body, tc.shown) || !strings.Contains(body, tc.hidden) {
				t.Fatalf("with no limit: %d %s, want 200, %s and %s", code, body, tc.shown, tc.hidden)
			}

			before := totalOf(t, body)

			putLimit(t, st, tc.scope, tc.policy)

			code, body = discoveryTFEGet(t, srv, discoveryAliceToken, path)
			if code != http.StatusOK || !strings.Contains(body, tc.shown) || strings.Contains(body, tc.hidden) {
				t.Errorf("under the limit: %d %s, want 200, %s and no %s", code, body, tc.shown, tc.hidden)
			}

			if after := totalOf(t, body); before >= 0 && after != before-1 {
				t.Errorf("total = %d, want %d", after, before-1)
			}
		})
	}
}

// TestChangeOrderListSurvivesAPurge proves, with the facts of the real store, that the
// purge of a unit does not fail the list of the change orders when a limit exists, also a
// limit of another namespace.
func TestChangeOrderListSurvivesAPurge(t *testing.T) {
	t.Parallel()

	const path = "/api/dustpan/v1/namespaces/acme/change-orders"

	srv, st := discoveryServer(t, "", func(st *sqlite.Store) dustpan.Option { return dustpan.WithChangeOrderStore(st) })
	addNamespace(t, st, "globex")
	grantRole(t, st, "alice", access.RoleAdmin, identity.NamespaceObject("acme"))

	ids := map[workspace.Name]workspace.ID{}

	for _, name := range []workspace.Name{"a", "b"} {
		w, err := st.GetWorkspace(t.Context(), workspace.Ref{Namespace: "acme", Name: name})
		if err != nil {
			t.Fatalf("workspace %s: %v", name, err)
		}

		ids[name] = w.ID
		body := `{"title":"order-` + name.String() + `","units":["` + w.ID.String() + `"]}`

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+discoveryAliceToken)
		req.Header.Set("Content-Type", "application/json")

		rec := httptest.NewRecorder()
		startedHandler(t, srv).ServeHTTP(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("create the change order of %s: %d %s", name, rec.Code, rec.Body)
		}
	}

	putLimit(t, st, gate.NamespaceScope("globex"),
		`forbid (principal, action == OpenDustpan::Action::"namespace:read", resource);`)
	deleteDiscoveryWorkspaces(t, st)

	fence, e := storetest.GrantWrite(t, st, identity.NamespaceObject("acme"), time.Unix(0, 0), "workspace:purge")
	if err := st.PurgeWorkspace(t.Context(), ids["b"], fence, time.Unix(1e9, 0), e); err != nil {
		t.Fatalf("purge b: %v", err)
	}

	code, body := discoveryTFEGet(t, srv, discoveryAliceToken, path)
	if code != http.StatusOK || !strings.Contains(body, "order-a") || strings.Contains(body, "order-b") ||
		!strings.Contains(body, `"leftOut":1`) {
		t.Errorf("after the purge of b: %d %s, want 200 with order-a and leftOut 1", code, body)
	}
}
