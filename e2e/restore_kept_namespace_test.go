//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// keptNamespace is the name that two owners use one after the other.
const keptNamespace = "team-a"

// keptOwner is a principal that may make a namespace, with its token.
type keptOwner struct {
	id, secret string
}

// keptRestoreDoc decodes the end of a restore.
type keptRestoreDoc struct {
	State       string `json:"state"`
	Error       string `json:"error"`
	PreBackupID string `json:"preBackupID"`
}

// TestRestoreKeptNamespaceID proves that a restore that keeps the access
// tables never gives the owner of a new namespace the older namespace that had
// the same name. A restore of an older backup removes the first namespace, and
// another person makes a namespace with its name. The restore of the backup
// from before that is refused to an installation operator, in the preview and
// in the run, and works for a site administrator.
func TestRestoreKeptNamespaceID(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			keptNamespaceScenario(t, store)
		})
	}
}

// keptNamespaceScenario runs the steps of TestRestoreKeptNamespaceID on store.
func keptNamespaceScenario(t *testing.T, store e2e.Store) {
	t.Helper()

	ctx := t.Context()
	env := e2e.NewEnvWithSignIn(ctx, t, e2e.NoCLI(), store)

	if env.InProcess() {
		t.Skip("needs E2E_SERVER=binary: the restore worker runs in the server binary")
	}

	var role e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/roles",
		`{"name":"namespace-maker","actions":["server:create-namespace"]}`, http.StatusCreated,
	}, &role)

	operator := makeOperatorToken(ctx, t, env, "operator")
	first := makeKeptOwner(ctx, t, env, "first-owner", role.ID)
	second := makeKeptOwner(ctx, t, env, "second-owner", role.ID)

	older := haStartBackup(ctx, t, env)
	waitBackupSucceeded(ctx, t, env, older)

	firstID := makeKeptNamespace(ctx, t, env, first)

	removed := endKeptRestore(ctx, t, env, env.TokenA(), `{"backupID":"`+older+`"}`)
	if removed.State != "succeeded" || removed.PreBackupID == "" {
		t.Fatalf("restore of the older backup = %+v, want succeeded with a pre-backup", removed)
	}

	secondID := makeKeptNamespace(ctx, t, env, second)
	if secondID == firstID {
		t.Fatalf("the new namespace has the ID %s of the old one", firstID)
	}

	full := `{"backupID":"` + removed.PreBackupID + `"}`
	preview := `{"backupID":"` + removed.PreBackupID + `","checkOnly":true}`

	for name, body := range map[string]string{"preview": preview, "run": full} {
		got := endKeptRestore(ctx, t, env, operator, body)

		for _, want := range []string{keptNamespace, firstID, secondID, "server:restore-access"} {
			if got.State != "failed" || !strings.Contains(got.Error, want) {
				t.Fatalf("operator %s = %+v, want failed with %q", name, got, want)
			}
		}
	}

	checkKeptState(ctx, t, env, secondID, map[string]bool{first.secret: false, second.secret: true})

	// The step that the refusal names: a site administrator restores the same
	// backup with its access tables, and the first owner has the access again.
	back := endKeptRestore(ctx, t, env, env.TokenA(), full)
	if back.State != "succeeded" || back.PreBackupID == "" {
		t.Fatalf("site administrator restore = %+v, want succeeded with a pre-backup", back)
	}

	checkKeptState(ctx, t, env, firstID, map[string]bool{first.secret: true, second.secret: false})

	// Back to the second namespace. With no grant left on the name, the
	// operator restore runs. The first namespace comes back with no holder:
	// only the installation administers it.
	again := `{"backupID":"` + back.PreBackupID + `"}`
	if got := endKeptRestore(ctx, t, env, env.TokenA(), again); got.State != "succeeded" {
		t.Fatalf("restore of the second namespace = %+v, want succeeded", got)
	}

	checkKeptState(ctx, t, env, secondID, map[string]bool{first.secret: false, second.secret: true})
	revokeKeptGrants(ctx, t, env)

	if got := endKeptRestore(ctx, t, env, operator, full); got.State != "succeeded" {
		t.Fatalf("operator restore with no grant on the namespace = %+v, want succeeded", got)
	}

	checkKeptState(ctx, t, env, firstID, map[string]bool{first.secret: false, second.secret: false})
	env.NoteStep(t, "a restore that keeps access refuses another namespace with the same name",
		"the operator was refused and the site administrator brought the first namespace back")
}

// makeKeptOwner makes a principal with the role that lets it make a namespace.
func makeKeptOwner(ctx context.Context, t *testing.T, env *e2e.Env, name, role string) keptOwner {
	t.Helper()

	var owner e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals", `{"subject":"` + e2e.SignInSubject(name) + `","kind":"person"}`,
		http.StatusCreated,
	}, &owner)

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/grants",
		`{"subject":"principal:` + owner.ID + `","role":"` + role + `"}`, http.StatusCreated,
	}, nil)

	return keptOwner{id: owner.ID, secret: env.PersonalToken(ctx, t, owner.ID, name).Secret}
}

// makeKeptNamespace makes the namespace as owner and returns its ID.
func makeKeptNamespace(ctx context.Context, t *testing.T, env *e2e.Env, owner keptOwner) string {
	t.Helper()

	status, body, err := env.ServerAPIStatusAs(
		ctx, owner.secret, http.MethodPost, "/api/server/namespaces", `{"name":"`+keptNamespace+`"}`,
	)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("create the namespace as %s = %d, %v (%s), want 201", owner.id, status, err, body)
	}

	var doc restoreStartDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.ID == "" {
		t.Fatalf("decode the namespace %q: %v", body, err)
	}

	return doc.ID
}

// endKeptRestore starts a restore with the token secret, waits for its end and
// returns it. The caller of the restore reads it.
func endKeptRestore(ctx context.Context, t *testing.T, env *e2e.Env, secret, request string) keptRestoreDoc {
	t.Helper()

	status, body, err := env.ServerAPIStatusAs(ctx, secret, http.MethodPost, "/api/dustpan/v1/restores", request)
	if err != nil || status != http.StatusAccepted {
		t.Fatalf("start restore %s = %d, %v (%s), want 202", request, status, err, body)
	}

	var started restoreStartDoc
	if err := json.Unmarshal([]byte(body), &started); err != nil {
		t.Fatalf("decode the restore start %q: %v", body, err)
	}

	deadline, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		// The restored access tables can lack the token of the caller, so the
		// bootstrap administrator reads the end.
		status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/dustpan/v1/restores/"+started.ID, "")
		if err != nil || status != http.StatusOK {
			t.Fatalf("get restore %s = %d, %v (%s), want 200", started.ID, status, err, body)
		}

		var doc keptRestoreDoc
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatalf("decode restore %s: %v", started.ID, err)
		}

		if doc.State == "succeeded" || doc.State == "failed" {
			return doc
		}

		select {
		case <-deadline.Done():
			t.Fatalf("restore %s stays in %q", started.ID, doc.State)
		case <-ticker.C:
		}
	}
}

// keptGrantsPath is the route of the grants of the namespace. Only its
// administrators and those of the installation read it.
const keptGrantsPath = "/api/server/namespaces/" + keptNamespace + "/grants"

// checkKeptState proves that the live namespace has the ID id, and which
// tokens administer it.
func checkKeptState(ctx context.Context, t *testing.T, env *e2e.Env, id string, access map[string]bool) {
	t.Helper()

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/server/namespaces", "")
	if err != nil || status != http.StatusOK || !strings.Contains(body, `"id":"`+id+`"`) {
		t.Fatalf("list the namespaces = %d, %v (%s), want the ID %s", status, err, body, id)
	}

	for secret, want := range access {
		status, body, err := env.ServerAPIStatusAs(ctx, secret, http.MethodGet, keptGrantsPath, "")
		if err != nil || (status == http.StatusOK) != want {
			t.Fatalf("read the grants of %s = %d, %v (%s), want access %t", id, status, err, body, want)
		}
	}
}

// revokeKeptGrants revokes every grant on the namespace as the site
// administrator.
func revokeKeptGrants(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, keptGrantsPath, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list the grants = %d, %v (%s), want 200", status, err, body)
	}

	var doc struct {
		Grants []restoreStartDoc `json:"grants"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil || len(doc.Grants) == 0 {
		t.Fatalf("decode the grants %q: %v", body, err)
	}

	for _, g := range doc.Grants {
		status, body, err := env.ServerAPIStatus(ctx, http.MethodDelete, keptGrantsPath+"/"+g.ID, "")
		if err != nil || status != http.StatusNoContent {
			t.Fatalf("revoke %s = %d, %v (%s), want 204", g.ID, status, err, body)
		}
	}
}
