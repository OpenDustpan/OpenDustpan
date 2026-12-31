package cli_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
)

func writeTestAnswer(t *testing.T, w io.Writer, text string) {
	t.Helper()
	if _, err := io.WriteString(w, text); err != nil {
		t.Errorf("write answer: %v", err)
	}
}

const (
	unstoredJobID      = "job-0123456789abcdefghij"
	unstoredAttempt    = "att-0123456789abcdef0123456789abcdef"
	unstoredInvocation = "inv-0123456789abcdef0123456789abcdef"
	unstoredFileBody   = "{\"version\":4,\"serial\":2}"
)

func unstoredArgs(server string, more ...string) []string {
	args := make([]string, 0, 8+len(more))
	args = append(args,
		"--server", server, "--namespace", "acme", "--attempt", unstoredAttempt,
		"--invocation", unstoredInvocation,
	)
	return append(args, more...)
}

func runUnstoredCommand(t *testing.T, action string, args ...string) commandResult {
	t.Helper()
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")
	var stdout, stderr bytes.Buffer
	var err error
	switch action {
	case "show":
		err = cli.JobUnstored("show")(t.Context(), args, &stdout, &stderr)
	case "read":
		err = cli.JobUnstored("read")(t.Context(), args, &stdout, &stderr)
	case "store":
		err = cli.JobUnstored("store")(t.Context(), args, &stdout, &stderr)
	default:
		t.Fatalf("unknown action %q", action)
	}
	result := commandResult{Output: stdout.String(), Error: stderr.String()}
	if err != nil {
		result.Error = err.Error()
	}
	return result
}

//nolint:cyclop,gocognit // The test covers the show, store and argument checks.
func TestJobUnstoredShowAndStore(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	var (
		mu       sync.Mutex
		requests []string
		storeReq map[string]string
	)
	jobDoc := `{"id":"` + unstoredJobID + `","unstoredState":[` +
		`{"attempt":"` + unstoredAttempt + `","invocation":"` + unstoredInvocation + `","step":"apply",` +
		`"result":"kept","lastDurableVersion":"sv-old","size":25,"sha256":"` + strings.Repeat("ab", 32) + `",` +
		`"limit":33554432,"late":false,"receivedAt":"2026-12-31T10:00:00Z"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs/"+unstoredJobID):
			w.Header().Set("Content-Type", "application/json")
			writeTestAnswer(t, w, jobDoc)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/unstored-state/store"):
			if derr := json.NewDecoder(r.Body).Decode(&storeReq); derr != nil {
				t.Errorf("decode store body: %v", derr)
			}
			writeTestAnswer(t, w, `{"id":"`+unstoredJobID+`"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	got := runUnstoredCommand(t, "show", unstoredArgs(srv.URL, unstoredJobID)...)
	if got.Error != "" {
		t.Fatalf("show error = %q", got.Error)
	}
	if !strings.Contains(got.Output, `"attempt": "`+unstoredAttempt+`"`) ||
		!strings.Contains(got.Output, `"lastDurableVersion": "sv-old"`) {
		t.Fatalf("show output = %q", got.Output)
	}

	sha := strings.Repeat("ab", 32)
	got = runUnstoredCommand(t, "store", unstoredArgs(srv.URL,
		"--sha256", sha, "--version", "sv-old", unstoredJobID)...)
	if got.Error != "" {
		t.Fatalf("store error = %q", got.Error)
	}
	if storeReq["sha256"] != sha || storeReq["version"] != "sv-old" {
		t.Fatalf("store body = %+v", storeReq)
	}
	if !strings.Contains(got.Output, unstoredJobID) {
		t.Fatalf("store output = %q", got.Output)
	}

	// Flags after the job operand are refused as a usage error, as for the
	// other commands.
	got = runUnstoredCommand(t, "show", "--server", srv.URL, "--namespace", "acme",
		unstoredJobID, "--attempt", unstoredAttempt, "--invocation", unstoredInvocation)
	if got.Error == "" {
		t.Fatal("flags after the job operand were accepted")
	}
}

func TestJobUnstoredReadCreatesFile(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	var status int
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet ||
			!strings.HasSuffix(
				r.URL.Path,
				"/attempts/"+unstoredAttempt+"/invocations/"+unstoredInvocation+"/unstored-state",
			) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(status)
		writeTestAnswer(t, w, body)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	out := filepath.Join(dir, "errored.tfstate")
	status, body = http.StatusOK, unstoredFileBody
	got := runUnstoredCommand(t, "read", unstoredArgs(srv.URL, "--out", out, unstoredJobID)...)
	if got.Error != "" {
		t.Fatalf("read error = %q", got.Error)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatalf("stat output: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(out) //nolint:gosec // Test temp file.
	if err != nil || string(raw) != unstoredFileBody {
		t.Fatalf("output = %q, %v", raw, err)
	}

	// The command refuses to overwrite an existing file.
	got = runUnstoredCommand(t, "read", unstoredArgs(srv.URL, "--out", out, unstoredJobID)...)
	if got.Error == "" {
		t.Fatal("read overwrote an existing file")
	}

	// A server refusal creates no file.
	second := filepath.Join(dir, "second.tfstate")
	status, body = http.StatusNotFound, `{"code":"unstored-state.none"}`
	got = runUnstoredCommand(t, "read", unstoredArgs(srv.URL, "--out", second, unstoredJobID)...)
	if got.Error == "" {
		t.Fatal("read succeeded on 404")
	}
	if _, statErr := os.Stat(second); !os.IsNotExist(statErr) {
		t.Fatalf("file exists after refusal: %v", statErr)
	}
}

//nolint:paralleltest // The test sets the process token environment for each case.
func TestJobUnstoredUsageErrors(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	for _, tc := range []struct {
		name   string
		action string
		args   []string
	}{
		{"missing job", "show", []string{"--namespace", "acme", "--attempt", unstoredAttempt, "--invocation", unstoredInvocation}},
		{"bad attempt", "show", []string{"--namespace", "acme", "--attempt", "att-1", "--invocation", unstoredInvocation, unstoredJobID}},
		{"bad invocation", "show", []string{"--namespace", "acme", "--attempt", unstoredAttempt, "--invocation", "inv-x", unstoredJobID}},
		{"read without out", "read", unstoredArgs("http://127.0.0.1:1", unstoredJobID)},
		{"store bad digest", "store", unstoredArgs("http://127.0.0.1:1", "--sha256", "00", "--version", "", unstoredJobID)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runUnstoredCommand(t, tc.action, tc.args...)
			if got.Error == "" {
				t.Fatal("command accepted invalid arguments")
			}
		})
	}
}
