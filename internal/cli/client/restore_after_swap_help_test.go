package client_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli/client"
	"opendustpan.org/opendustpan/pkg/backup"
)

// errTargetDown is an error that the backup package does not know.
var errTargetDown = errors.New("the backup target does not answer")

// TestRestoreFailedAfterTheSwapShowsOneCommand proves that the error of a
// restore that failed after its swap has one command, with the server address,
// for the texts that the server stores. The test sets the admin token, so it
// cannot run in parallel.
func TestRestoreFailedAfterTheSwapShowsOneCommand(t *testing.T) {
	t.Setenv(client.AdminTokenEnvVar, "test-token")

	for name, tc := range map[string]struct {
		cause error
		args  string
	}{
		"corrupt backup": {cause: backup.ErrCorrupt, args: "bkp-before to restore the data from before this restore"},
		"unknown kind":   {cause: backup.ErrManifestKindInvalid, args: "bkp-before to restore the data"},
		"live blob": {
			cause: &backup.LiveBlobDiffersError{Key: "namespaces/ns-a/x", Backup: "bkp-aaa"}, args: "bkp-aaa again",
		},
		"target down": {cause: errTargetDown, args: "bkp-aaa again"},
	} {
		text := backup.AfterSwapErrorText("bkp-aaa", "bkp-before", tc.cause)
		server, err := failedRestoreLine(t, text)
		got, want := fmt.Sprint(err), ", then run opendustpan restore --server "+server+" --backup "+tc.args

		if !strings.Contains(got, want) {
			t.Errorf("%s: restore = %q, want it to hold %q", name, got, want)
		}

		if n := strings.Count(got, "run opendustpan "); n != 1 {
			t.Errorf("%s: restore = %q has %d commands, want 1", name, got, n)
		}
	}
}

// TestRestoreWithAnUnknownSwapShowsOneCommand proves that the error of a restore
// whose swap could not be read has only the command of the server text.
//
// Removal test: remove UnknownSwapText from the texts that keep their command.
func TestRestoreWithAnUnknownSwapShowsOneCommand(t *testing.T) {
	t.Setenv(client.AdminTokenEnvVar, "test-token")

	text := "restore failed: " + backup.UnknownSwapText + ": find the cause in the server log, then " +
		backup.AfterSwapCommand + "bkp-before to restore the data from before this restore"
	server, err := failedRestoreLine(t, text)
	got := fmt.Sprint(err)
	want := "then run opendustpan restore --server " + server + " --backup bkp-before to restore the data"

	if !strings.Contains(got, want) || strings.Count(got, "run opendustpan ") != 1 {
		t.Errorf("restore = %q, want only the command %q", got, want)
	}
}

// TestRestoreStoppedAtALiveBlobNamesTheBackupCheck proves the help of a
// restore that stopped before its swap at a live blob that differs.
func TestRestoreStoppedAtALiveBlobNamesTheBackupCheck(t *testing.T) {
	t.Setenv(client.AdminTokenEnvVar, "test-token")

	differs := &backup.LiveBlobDiffersError{Key: "namespaces/ns-a/x", Backup: "bkp-aaa"}
	server, err := failedRestoreLine(t, differs.Error())

	want := "run opendustpan backup check --server " + server + " --backup bkp-aaa "
	if !strings.Contains(fmt.Sprint(err), want) {
		t.Errorf("restore = %q, want it to hold %q", err, want)
	}
}

// failedRestoreLine runs a restore of the backup bkp-aaa whose row fails with
// text, and returns the server address and the error of the command.
func failedRestoreLine(t *testing.T, text string) (string, error) {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doc := map[string]string{"id": "rst-test"}

		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
		} else {
			doc["state"], doc["preBackupID"], doc["error"] = "failed", "bkp-before", text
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

	return srv.URL, err
}
