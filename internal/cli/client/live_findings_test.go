package client_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli/client"
)

// lostFilesJSON is what an answer says about a lost state and a lost file of
// a release. The text of the second file tries to write a line of its own.
const lostFilesJSON = `{"named":7,"missing":2,"damaged":1,"keys":[],"files":[
{"kind":"state","state":"missing","key":"namespaces/ns-a/tofu/ws-1/sv-1/a","text":"state of workspace \"net\"",
"reason":"absent","restoredBackup":"held"},
{"kind":"plan","state":"damaged","key":"k-plan","text":"plan of a job","reason":"size","restoredBackup":"not-held"},
{"kind":"registry","state":"missing","key":"namespaces/ns-a/registry/sha256/00","text":"file of a release\nbackup is complete"}]}`

// serveJSON returns a server that answers each path of docs with its text.
func serveJSON(t *testing.T, docs map[string]string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doc, ok := docs[r.Method+" "+r.URL.Path]
		if !ok {
			http.NotFound(w, r)

			return
		}

		if !json.Valid([]byte(doc)) {
			t.Errorf("answer of %s is not JSON", r.URL.Path)
		}

		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
		}

		if _, err := w.Write([]byte(doc)); err != nil {
			t.Errorf("write the answer: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	return srv
}

// mustPrintLostFiles checks that out names both files of lostFilesJSON, the
// state first, with the help for a lost state about backup id, and that the
// server wrote no line of its own.
func mustPrintLostFiles(t *testing.T, out, id string) {
	t.Helper()

	state := strings.Index(
		out,
		`  missing state of workspace "net": namespaces/ns-a/tofu/ws-1/sv-1/a (the backup that you restore holds a copy)`,
	)
	release := strings.Index(out, "  missing file of a releasebackup is complete: namespaces/ns-a/registry/sha256/00")

	if state < 0 || release < state {
		t.Fatalf("output %q does not name the lost state first, then the file of the release", out)
	}

	for _, want := range []string{
		"warning: backup " + id + " holds no copy of 3 of 7 live files: it found 2 missing and 1 damaged",
		"  damaged (size) plan of a job: k-plan (the backup that you restore holds no copy)\n",
		"Put the lost state back at its key from a copy of the blob store before you restore backup " + id,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output %q misses %q", out, want)
		}
	}
}

// TestRestoreNamesTheLostFiles proves that the restore command names each file
// that the backup before the restore holds no copy of. The test sets the admin
// token, so it cannot run in parallel.
func TestRestoreNamesTheLostFiles(t *testing.T) {
	t.Setenv(client.AdminTokenEnvVar, "test-token")

	srv := serveJSON(t, map[string]string{
		"POST /api/dustpan/v1/restores": `{"id":"rst-1","warnings":[]}`,
		"GET /api/dustpan/v1/restores/rst-1": `{"id":"rst-1","state":"succeeded","backupID":"bkp-aaa",` +
			`"preBackupID":"bkp-pre","warnings":[],"preBackupFound":` + lostFilesJSON + `}`,
	})

	var stdout, stderr bytes.Buffer

	err := client.RestoreCommand(
		t.Context(), []string{"--server", srv.URL, "--backup", "bkp-aaa"}, &stdout, &stderr,
	)
	if err != nil {
		t.Fatalf("restore = %v, want nil", err)
	}

	mustPrintLostFiles(t, stdout.String(), "bkp-pre")
}

// TestBackupCheckNamesTheLostFiles proves that backup check does not call a
// backup complete when the backup holds no copy of files that its data names.
// The test sets the admin token, so it cannot run in parallel.
func TestBackupCheckNamesTheLostFiles(t *testing.T) {
	t.Setenv(client.AdminTokenEnvVar, "test-token")

	srv := serveJSON(t, map[string]string{
		"GET /api/dustpan/v1/backups/bkp-pre/check": `{"id":"bkp-pre","complete":false,"notHeld":` + lostFilesJSON +
			`,"leftOutJobs":{"count":1,"jobs":[{"id":"job-dmg1","unit":"pulumi:acme/web/prod","reason":"left out"}]}}`,
	})

	var stdout, stderr bytes.Buffer

	err := client.BackupCheck(t.Context(), []string{"--server", srv.URL, "--backup", "bkp-pre"}, &stdout, &stderr)
	if err == nil || !errors.Is(err, client.ErrBackupNotFull) {
		t.Fatalf("check = %v, want ErrBackupNotFull", err)
	}

	if strings.Contains(stdout.String(), "backup bkp-pre is complete") {
		t.Fatalf("output %q calls the backup complete", stdout.String())
	}

	mustPrintLostFiles(t, stdout.String(), "bkp-pre")

	// The backup can leave out jobs too, and the check names both.
	if !strings.Contains(stdout.String(), "job-dmg1") {
		t.Fatalf("output %q does not name the job that the backup left out", stdout.String())
	}
}
