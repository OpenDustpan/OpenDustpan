package client_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli/client"
	"opendustpan.org/opendustpan/pkg/backup"
)

// serveBackupRow answers a backup start with an ID and every read of the
// backup with row.
func serveBackupRow(t *testing.T, row string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)

			_, _ = w.Write([]byte(`{"id":"b1"}`)) //nolint:errcheck // The client may close early.

			return
		}

		_, _ = w.Write([]byte(row)) //nolint:errcheck // The client may close early on an oversized body.
	}))
	t.Cleanup(srv.Close)

	return srv
}

// TestBackupReadsTheManifestWithItsOwnCap proves the cap of the backup row
// read: the row embeds the full manifest, so it may go above
// MaxClientBodyBytes, up to MaxManifestAnswerBytes, and a larger answer is
// refused. The test sets the admin token, so it cannot run in parallel.
func TestBackupReadsTheManifestWithItsOwnCap(t *testing.T) {
	const head = `{"id":"b1","state":"succeeded","manifest":{"pad":"`

	// rowOf makes a backup row of exactly size bytes.
	rowOf := func(size int) string {
		return head + strings.Repeat("x", size-len(head)-len(`"}}`)) + `"}}`
	}

	tests := []struct {
		name    string
		size    int
		wantErr bool
	}{
		{name: "above the small cap", size: 2 * client.MaxClientBodyBytes, wantErr: false},
		{name: "exactly the manifest cap", size: client.MaxManifestAnswerBytes, wantErr: false},
		{name: "manifest cap plus one byte", size: client.MaxManifestAnswerBytes + 1, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row := rowOf(tt.size)

			srv := serveBackupRow(t, row)

			t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

			var stdout, stderr bytes.Buffer

			err := client.BackupCommand(t.Context(), []string{"--server", srv.URL}, &stdout, &stderr)

			tooLarge := errors.Is(err, client.ErrResponseTooLarge) && errors.Is(err, client.ErrBackupRead)
			if tooLarge != tt.wantErr || (err != nil) != tt.wantErr {
				t.Fatalf("backup = %.200v; want too large = %v", err, tt.wantErr)
			}
		})
	}
}

// TestBackupReportRegistryFiles proves the registry file report of the
// backup command: the row holds the registry file sections of the manifest,
// and the command prints the count of the copied files and their total bytes.
// A manifest with no section prints the report of zero files. The test sets
// the admin token, so it cannot run in parallel.
func TestBackupReportRegistryFiles(t *testing.T) {
	tests := []struct {
		name string
		row  string
		want string
	}{
		{
			name: "one file",
			row: `{"id":"b1","state":"succeeded","manifest":{"sqlSize":10,` +
				`"registryFiles":{"ns-1":{"version":1,"files":[` +
				`{"sha256":"a","size":7,"release":"net","version":"1.0.0"}]}}}}`,
			want: "registry files: 1 files, 7 bytes\n",
		},
		{
			name: "shared and empty namespaces",
			row: `{"id":"b1","state":"succeeded","manifest":{"sqlSize":10,` +
				`"registryFiles":{"ns-1":{"version":1,"files":[` +
				`{"sha256":"a","size":7,"release":"net","version":"1.0.0"},` +
				`{"sha256":"b","size":3,"release":"net","version":"1.0.0"}]},` +
				`"ns-2":{"version":1,"files":[]}}}}`,
			want: "registry files: 2 files, 10 bytes\n",
		},
		{
			name: "no section",
			row:  `{"id":"b1","state":"succeeded","manifest":{"sqlSize":10}}`,
			want: "registry files: 0 files, 0 bytes\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := serveBackupRow(t, tt.row)

			t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

			var stdout, stderr bytes.Buffer

			if err := client.BackupCommand(t.Context(), []string{"--server", srv.URL}, &stdout, &stderr); err != nil {
				t.Fatalf("backup: %v\n%s", err, stderr.String())
			}

			if !strings.Contains(stdout.String(), tt.want) {
				t.Errorf("backup output %q lacks %q", stdout.String(), tt.want)
			}
		})
	}
}

// TestBackupReadFailureSaysTheBackupContinues proves that a backup command
// that started a backup and then cannot read it does not tell the operator to
// run the backup again: the server continues the backup, and a second start
// answers 409 while it runs. The text names the read of its state. The test
// sets the admin token, so it cannot run in parallel.
func TestBackupReadFailureSaysTheBackupContinues(t *testing.T) {
	tests := map[string]http.HandlerFunc{
		"connection closed": closeConnection,
		"server error": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		},
		"not JSON": func(w http.ResponseWriter, _ *http.Request) {
			if _, err := w.Write([]byte("not json")); err != nil {
				return
			}
		},
	}

	for name, read := range tests {
		t.Run(name, func(t *testing.T) {
			srv := serveStartThenRead(t, read)

			t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

			var stdout, stderr bytes.Buffer

			err := client.BackupCommand(t.Context(), []string{"--server", srv.URL}, &stdout, &stderr)
			if err == nil || !errors.Is(err, client.ErrBackupRead) {
				t.Fatalf("backup = %v, want ErrBackupRead", err)
			}

			text := err.Error()
			if !strings.Contains(text, "continues backup bkp-run1 on its own") ||
				!strings.Contains(text, "/api/dustpan/v1/backups/bkp-run1") || strings.Contains(text, "again") {
				t.Errorf("error = %q, want the text that the server continues the backup, with no rerun", text)
			}
		})
	}
}

// closeConnection closes the connection of a request with no answer.
func closeConnection(w http.ResponseWriter, _ *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return
	}

	if conn, _, err := hj.Hijack(); err == nil {
		if err := conn.Close(); err != nil {
			return
		}
	}
}

// serveStartThenRead answers a backup start with the ID bkp-run1 and every
// read of the backup with read.
func serveStartThenRead(t *testing.T, read http.HandlerFunc) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			read(w, r)

			return
		}

		w.WriteHeader(http.StatusAccepted)

		if _, err := w.Write([]byte(`{"id":"bkp-run1"}`)); err != nil {
			return
		}
	}))
	t.Cleanup(srv.Close)

	return srv
}

// The commands read the admin token from the environment, so this test runs in order.
func TestBackupExpiryCount(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")
	srv := serveBackupRow(t, `{"id":"bkp-test00000000000001","state":"succeeded","complete":true,"expiryCount":2}`)
	var out, stderr bytes.Buffer
	args := []string{"--server", srv.URL}
	if err := client.BackupCommand(t.Context(), args, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "claim expiries: 2\n") {
		t.Errorf("backup report lacks the claim expiries: %s", out.String())
	}
	out.Reset()
	checkArgs := []string{"--server", srv.URL, "--backup", "bkp-test00000000000001"}
	if err := client.BackupCheck(t.Context(), checkArgs, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "claim expiries: 2\n") {
		t.Errorf("backup check lacks the claim expiries: %s", out.String())
	}
}

// A failed check keeps the verdict and the reason when the count is zero.
func TestBackupExpiryCountOnFailure(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")
	srv := serveBackupRow(t, `{"complete":false,"error":"missing object","expiryCount":0}`)
	var out, stderr bytes.Buffer
	args := []string{"--server", srv.URL, "--backup", "bkp-test00000000000001"}
	err := client.BackupCheck(t.Context(), args, &out, &stderr)
	if err == nil {
		t.Fatal("incomplete backup passed the check")
	}
	if !errors.Is(err, backup.ErrCorrupt) || !strings.Contains(err.Error(), "missing object") ||
		strings.Contains(err.Error(), "\n") {
		t.Fatalf("backup check error = %q, want one line with the missing object", err)
	}
	if out.String() != "claim expiries: 0\n" {
		t.Fatalf("backup check stdout = %q, want the claim expiries before the verdict", out.String())
	}
}

// TestBackupStartConflictNamesTheRunningBackup proves that a 409 with the code
// backup.already-running gives the text that the server continues the named
// backup and the read of its state, and no advice to run the backup again. A
// 409 with an ID outside the ID alphabet gets no such text: the ID goes to a
// terminal and into a URL. The test sets the admin token, so it cannot run in
// parallel.
func TestBackupStartConflictNamesTheRunningBackup(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantFields bool
	}{
		{
			"valid ID",
			`{"message":"x","code":409,"errorCode":"backup.already-running","errorArgs":{"backup":"bkp-run1"}}`,
			true,
		},
		{
			"hostile ID",
			`{"message":"x","code":409,"errorCode":"backup.already-running","errorArgs":{"backup":"bkp-a\u001b[31m/../"}}`,
			false,
		},
		{
			"other code",
			`{"message":"x","code":409,"errorCode":"restore.already-running","errorArgs":{"backup":"bkp-run1"}}`,
			false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")

			text := conflictText(t, tt.body)
			got := strings.Contains(text, "continues backup bkp-run1 on its own") &&
				strings.Contains(text, "/api/dustpan/v1/backups/bkp-run1")

			if got != tt.wantFields || strings.Contains(text, "\x1b") {
				t.Errorf("error = %q, names the running backup = %v, want %v", text, got, tt.wantFields)
			}

			if tt.wantFields && strings.Contains(text, "again") {
				t.Errorf("error = %q, want no advice to run the backup again", text)
			}
		})
	}
}

// conflictText answers a backup start with the 409 body and returns the text
// of the error of the command. The caller sets the admin token.
func conflictText(t *testing.T, body string) string {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)

		if _, err := w.Write([]byte(body)); err != nil {
			return
		}
	}))
	t.Cleanup(srv.Close)

	var stdout, stderr bytes.Buffer

	err := client.BackupCommand(t.Context(), []string{"--server", srv.URL}, &stdout, &stderr)
	if err == nil || !errors.Is(err, client.ErrBackupStart) {
		t.Fatalf("backup = %v, want ErrBackupStart", err)
	}

	return err.Error()
}

// TestBackupCheckErrorNamesOneCommand proves that the check of a broken
// backup and of an unknown one names the command that helps, and that a text
// of another cause gets no help of a broken backup. The test sets the admin
// token, so it cannot run in parallel.
func TestBackupCheckErrorNamesOneCommand(t *testing.T) {
	const newBackup = "run opendustpan backup to make a new backup"

	cases := []struct {
		name   string
		status int
		body   string
		want   string
		not    string
	}{
		{
			name: "broken", status: http.StatusOK,
			body: `{"complete":false,"error":"backup is incomplete: backup data is corrupt"}`,
			want: newBackup, not: "backup check again",
		},
		{
			name: "still running", status: http.StatusOK,
			body: `{"complete":false,"error":"backup is still running: then run the command again"}`,
			want: "run the command again", not: newBackup,
		},
		{
			name: "failed", status: http.StatusOK,
			body: `{"complete":false,"error":"backup ended with an error: use a backup that succeeded"}`,
			want: "use a backup that succeeded", not: newBackup,
		},
		{
			name: "unknown", status: http.StatusNotFound,
			body: `{"message":"backup not found","code":404}`,
			want: "set --backup to an ID that opendustpan backup printed", not: newBackup,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(client.AdminTokenEnvVar, "test-token")

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				if _, err := io.WriteString(w, tc.body); err != nil {
					t.Errorf("write the answer: %v", err)
				}
			}))
			t.Cleanup(srv.Close)

			var out, stderr bytes.Buffer

			args := []string{"--server", srv.URL, "--backup", "bkp-aaa"}
			err := client.BackupCheck(t.Context(), args, &out, &stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), tc.not) {
				t.Fatalf("backup check = %v, want %q and not %q", err, tc.want, tc.not)
			}
		})
	}
}
