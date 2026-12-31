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

type unstoredCLIRecorder struct {
	t        *testing.T
	mu       sync.Mutex
	requests []string
	storeReq map[string]string
	jobDoc   string
}

func (r *unstoredCLIRecorder) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.requests = append(r.requests, req.Method+" "+req.URL.Path)
		if req.Header.Get("Authorization") != "Bearer test-token" {
			r.t.Errorf("authorization = %q", req.Header.Get("Authorization"))
		}
		switch {
		case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/jobs/"+unstoredJobID):
			w.Header().Set("Content-Type", "application/json")
			writeTestAnswer(r.t, w, r.jobDoc)
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/unstored-state/store"):
			if derr := json.NewDecoder(req.Body).Decode(&r.storeReq); derr != nil {
				r.t.Errorf("decode store body: %v", derr)
			}
			writeTestAnswer(r.t, w, `{"id":"`+unstoredJobID+`"}`)
		default:
			r.t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func TestJobUnstoredShowAndStore(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")
	rec := &unstoredCLIRecorder{
		t: t, mu: sync.Mutex{}, requests: nil, storeReq: map[string]string{},
		jobDoc: `{"id":"` + unstoredJobID + `","unstoredState":[` +
			`{"attempt":"` + unstoredAttempt + `","invocation":"` + unstoredInvocation + `","step":"apply",` +
			`"result":"kept","lastDurableVersion":"sv-old","size":25,"sha256":"` + strings.Repeat("ab", 32) + `",` +
			`"limit":33554432,"late":false,"receivedAt":"2026-12-31T10:00:00Z"}]}`,
	}
	srv := httptest.NewServer(rec.handler())
	t.Cleanup(srv.Close)
	unstoredShowAndStoreCommands(t, srv.URL, rec)
	unstoredShowRejectsFlagsAfterJob(t)
}

func unstoredShowAndStoreCommands(t *testing.T, serverURL string, rec *unstoredCLIRecorder) {
	t.Helper()
	got := runUnstoredCommand(t, "show", unstoredArgs(serverURL, unstoredJobID)...)
	if got.Error != "" {
		t.Fatalf("show error = %q", got.Error)
	}
	if !strings.Contains(got.Output, `"attempt": "`+unstoredAttempt+`"`) ||
		!strings.Contains(got.Output, `"lastDurableVersion": "sv-old"`) {
		t.Fatalf("show output = %q", got.Output)
	}
	sha := strings.Repeat("ab", 32)
	got = runUnstoredCommand(t, "store", unstoredArgs(serverURL,
		"--sha256", sha, "--version", "sv-old", unstoredJobID)...)
	if got.Error != "" {
		t.Fatalf("store error = %q", got.Error)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.storeReq["sha256"] != sha || rec.storeReq["version"] != "sv-old" {
		t.Fatalf("store body = %+v", rec.storeReq)
	}
	if !strings.Contains(got.Output, unstoredJobID) {
		t.Fatalf("store output = %q", got.Output)
	}
}

func unstoredShowRejectsFlagsAfterJob(t *testing.T) {
	t.Helper()
	got := runUnstoredCommand(t, "show", "--server", "http://127.0.0.1:1", "--namespace", "acme",
		unstoredJobID, "--attempt", unstoredAttempt, "--invocation", unstoredInvocation)
	if got.Error == "" {
		t.Fatal("flags after the job operand were accepted")
	}
}

type unstoredReadAnswer struct {
	mu     sync.Mutex
	status int
	body   string
}

func (a *unstoredReadAnswer) set(status int, body string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status, a.body = status, body
}

func unstoredReadServer(t *testing.T, answer *unstoredReadAnswer) *httptest.Server {
	t.Helper()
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
		answer.mu.Lock()
		status, body := answer.status, answer.body
		answer.mu.Unlock()
		w.WriteHeader(status)
		writeTestAnswer(t, w, body)
	}))
	t.Cleanup(srv.Close)

	return srv
}

func TestJobUnstoredReadCreatesFile(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")
	answer := &unstoredReadAnswer{mu: sync.Mutex{}, status: 0, body: ""}
	srv := unstoredReadServer(t, answer)
	dir := t.TempDir()
	out := filepath.Join(dir, "errored.tfstate")
	answer.set(http.StatusOK, unstoredFileBody)
	unstoredReadCheckOutput(t, srv.URL, dir, out)
	unstoredReadRejectsOverwrite(t, srv.URL, out)
	unstoredReadRefusalCreatesNoFile(t, srv.URL, dir, answer)
}

func unstoredReadCheckOutput(t *testing.T, serverURL, dir, out string) {
	t.Helper()
	got := runUnstoredCommand(t, "read", unstoredArgs(serverURL, "--out", out, unstoredJobID)...)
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
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open output dir: %v", err)
	}
	raw, readErr := root.ReadFile(filepath.Base(out))
	if closeErr := root.Close(); closeErr != nil {
		t.Errorf("close output dir: %v", closeErr)
	}
	if readErr != nil || string(raw) != unstoredFileBody {
		t.Fatalf("output = %q, %v", raw, readErr)
	}
}

func unstoredReadRejectsOverwrite(t *testing.T, serverURL, out string) {
	t.Helper()
	got := runUnstoredCommand(t, "read", unstoredArgs(serverURL, "--out", out, unstoredJobID)...)
	if got.Error == "" {
		t.Fatal("read overwrote an existing file")
	}
}

func unstoredReadRefusalCreatesNoFile(t *testing.T, serverURL, dir string, answer *unstoredReadAnswer) {
	t.Helper()
	second := filepath.Join(dir, "second.tfstate")
	answer.set(http.StatusNotFound, `{"code":"unstored-state.none"}`)
	got := runUnstoredCommand(t, "read", unstoredArgs(serverURL, "--out", second, unstoredJobID)...)
	if got.Error == "" {
		t.Fatal("read succeeded on 404")
	}
	if _, statErr := os.Stat(second); !os.IsNotExist(statErr) {
		t.Fatalf("file exists after refusal: %v", statErr)
	}
}

func TestJobUnstoredReadRefusesOversizedAnswer(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")
	chunk := bytes.Repeat([]byte("x"), 1<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range 32 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
		if _, err := w.Write([]byte("x")); err != nil {
			return
		}
	}))
	t.Cleanup(srv.Close)
	out := filepath.Join(t.TempDir(), "errored.tfstate")
	got := runUnstoredCommand(t, "read", unstoredArgs(srv.URL, "--out", out, unstoredJobID)...)
	if got.Error == "" {
		t.Fatal("read accepted an oversized recovery file")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("file exists after oversized refusal: %v", err)
	}
}

func TestJobUnstoredUsageErrors(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			got := runUnstoredCommand(t, tc.action, tc.args...)
			if got.Error == "" {
				t.Fatal("command accepted invalid arguments")
			}
		})
	}
}
