//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestRestoreIssuerKeys makes an emergency rotation of the signing keys after a
// backup, and restores that backup with both kinds of restore. The key set must
// stay the one from before the restore, and the answer of the restore counts
// the keys that ended.
func TestRestoreIssuerKeys(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			restoreIssuerScenario(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

func restoreIssuerScenario(t *testing.T, env *e2e.Env) {
	t.Helper()

	if env.InProcess() {
		t.Skip("needs E2E_SERVER=binary: the restore worker runs in the server binary")
	}

	ctx := t.Context()
	operator := makeOperatorToken(ctx, t, env, "operator")
	path := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/issuer/keys"

	issuerKeyCall(t, env, http.MethodPost, path, "")

	leaked := signingKeyIDs(t, env, path)
	backupID := haStartBackup(ctx, t, env)
	waitBackupSucceeded(ctx, t, env, backupID)

	issuerKeyCall(
		t,
		env,
		http.MethodPost,
		path+"/rotate",
		`{"emergency":true,"reason":"a copy of the database leaked"}`,
	)

	trusted := signingKeyIDs(t, env, path)
	if len(trusted) == 0 || slices.ContainsFunc(trusted, func(id string) bool { return slices.Contains(leaked, id) }) {
		t.Fatalf("keys after the rotation = %q, want new keys and none of %q", trusted, leaked)
	}

	restoreKeepsIssuerKeys(
		t,
		issuerKeysRun{env: env, operator: operator, backupID: backupID, path: path, trusted: trusted},
	)

	// The second kind of restore takes the access tables from the backup too.
	read, _ := settingsRead(ctx, t, env, settingsRoute)

	status, body := env.FreshAdminMergePatch(
		ctx, t, settingsRoute, read.Header.Get("ETag"), `{"restore.replace-access-tables":true}`,
	)
	if status != http.StatusOK {
		t.Fatalf("set the kind of the restore = %d %s", status, body)
	}

	restoreKeepsIssuerKeys(
		t,
		issuerKeysRun{env: env, operator: operator, backupID: backupID, path: path, trusted: trusted},
	)
}

// issuerKeysRun holds the input of restoreKeepsIssuerKeys.
type issuerKeysRun struct {
	env      *e2e.Env
	operator string
	backupID string
	path     string
	trusted  []string
}

func restoreKeepsIssuerKeys(t *testing.T, c issuerKeysRun) {
	t.Helper()

	ctx := t.Context()
	restoreID := startRestoreAs(ctx, t, c.env, c.operator, c.backupID)
	waitRestoreSucceeded(ctx, t, c.env, restoreID)

	status, answer, err := c.env.ServerAPIStatus(ctx, http.MethodGet, "/api/dustpan/v1/restores/"+restoreID, "")
	want := `"issuerKeys":{"endedKeys":2,"keptKeys":2,"newKeyNamespaces":0,"activeKeys":0}`

	if err != nil || status != http.StatusOK || !strings.Contains(answer, want) {
		t.Errorf("restore %s = %d, %v: %s; want %s", restoreID, status, err, answer, want)
	}

	if got := signingKeyIDs(t, c.env, c.path); !slices.Equal(got, c.trusted) {
		t.Errorf("signing keys after the restore = %q, want %q", got, c.trusted)
	}
}

func issuerKeyCall(t *testing.T, env *e2e.Env, method, path, body string) string {
	t.Helper()

	status, answer, err := env.ServerAPIStatus(t.Context(), method, path, body)
	if err != nil || status < http.StatusOK || status >= http.StatusMultipleChoices {
		t.Fatalf("%s %s = %d, %v: %s", method, path, status, err, answer)
	}

	return answer
}

// issuerKeysDoc is the answer of the issuer keys route.
type issuerKeysDoc struct {
	Keys []issuerKeyDoc `json:"keys"`
}

// issuerKeyDoc is one signing key of the issuer.
type issuerKeyDoc struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

// signingKeyIDs returns the sorted IDs of the active and the next key.
func signingKeyIDs(t *testing.T, env *e2e.Env, path string) []string {
	t.Helper()

	var doc issuerKeysDoc

	answer := issuerKeyCall(t, env, http.MethodGet, strings.TrimSuffix(path, "/keys"), "")
	if err := json.Unmarshal([]byte(answer), &doc); err != nil {
		t.Fatalf("decode the issuer: %v", err)
	}

	var ids []string

	for _, k := range doc.Keys {
		if k.State == "active" || k.State == "next" {
			ids = append(ids, k.ID)
		}
	}

	slices.Sort(ids)

	return ids
}
