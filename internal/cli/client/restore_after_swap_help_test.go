package client_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli/client"
	"opendustpan.org/opendustpan/pkg/backup"
)

// TestRestoreRefusedAfterTheSwapNamesTheBackupBeforeIt proves that a restore
// that refused its backup after the swap tells the operator to restore the
// backup from before it, and not to run the same restore again. The test sets
// the admin token, so it cannot run in parallel.
func TestRestoreRefusedAfterTheSwapNamesTheBackupBeforeIt(t *testing.T) {
	t.Setenv(client.AdminTokenEnvVar, "test-token")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doc := map[string]string{"id": "rst-test"}

		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
		} else {
			doc["state"], doc["preBackupID"] = "failed", "bkp-before"
			doc["error"] = backup.ErrCorrupt.Error() + ": " + backup.AfterSwapText
		}

		if err := json.NewEncoder(w).Encode(doc); err != nil {
			t.Errorf("write the answer: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	var stdout, stderr bytes.Buffer

	err := client.RestoreCommand(t.Context(), []string{"--server", srv.URL, "--backup", "bkp-aaa"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("restore = nil, want the failure")
	}

	got, want := err.Error(), "run opendustpan restore --server "+srv.URL+" --backup bkp-before "
	if !strings.Contains(got, want) || strings.Contains(got, "--backup bkp-aaa again") {
		t.Fatalf("restore = %q, want it to hold %q and no hint to run the same restore again", got, want)
	}
}
