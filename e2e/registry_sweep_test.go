//go:build e2e

package e2e_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
)

// TestRegistrySweep publishes a plugin, uploads a file that no publish uses and
// sends a publish that the server refuses. The scheduled sweep of the server
// keeps the young files. When the files are older than 24 hours it deletes the
// unused upload, and the published plugin still downloads.
func TestRegistrySweep(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary: the in-process server runs no schedule")
	}

	if e2e.UseS3Blobs(t) {
		t.Skip("the test changes the age of files, and an object of S3 has a fixed time")
	}

	ctx := t.Context()
	env := newPluginEnv(t, e2e.StoreSQLite)
	api := pluginAPI(env)
	signer := pgpfixture.NewSigner(t)
	api.addKey(ctx, t, signer)

	good := buildPlugin(t, signer, "1.0.0", "linux_amd64")
	if resp := api.publishPlugin(ctx, t, good, good.files()); resp.Status != http.StatusOK {
		t.Fatalf("publish = %d %s", resp.Status, resp.Body)
	}

	bad := buildPlugin(t, pgpfixture.NewSigner(t), "1.1.0", "linux_amd64")
	if resp := api.publishPlugin(ctx, t, bad, bad.files()); resp.Status != http.StatusUnprocessableEntity {
		t.Fatalf("publish with an untrusted key = %d %s", resp.Status, resp.Body)
	}

	unused := "staging/" + api.stage(ctx, t, []byte("no publish uses this file"))

	env.SweepRegistry(ctx, t, 23*time.Hour)

	before := env.RegistryFiles(t)
	if !strings.Contains(strings.Join(before, "\n"), unused) {
		t.Fatalf("files after a sweep of young files = %v, want %s", before, unused)
	}

	env.SweepRegistry(ctx, t, 25*time.Hour)

	after := env.RegistryFiles(t)
	if len(after) == 0 {
		t.Fatal("the sweep deleted the files of the published plugin")
	}

	for _, f := range after {
		if strings.HasPrefix(f, "staging/") {
			t.Errorf("the sweep kept the unused upload %s", f)
		}
	}

	downloadPlugin(ctx, t, api, good)

	entries, err := env.APIStatusHeaders(ctx, http.MethodGet, "/api/audit/entries?organization="+e2e.Namespace, "")
	if err != nil || !strings.Contains(entries.Body, "registry:sweep-delete") ||
		!strings.Contains(entries.Body, "housekeeping:registry-sweep") {
		t.Errorf("the audit log does not name the delete: %d %s, %v", entries.Status, entries.Body, err)
	}
}
