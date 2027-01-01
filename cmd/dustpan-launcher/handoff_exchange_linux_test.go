package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	sessionCanary = "test-session"
	pipeCanary    = "dph_" + "0123456789abcdefPipeCanary"
)

func TestBinaryHandoffExchange(t *testing.T) {
	t.Parallel()

	needMemory(t)

	bin := buildLauncher(t)

	t.Run("used token", func(t *testing.T) {
		t.Parallel()

		work := t.TempDir()
		calls, stderr := exchangeRun(t, bin, work, http.StatusUnauthorized, 65)
		if !slices.Equal(calls, []string{"POST " + protocol.PathSession}) {
			t.Errorf("got requests %q, want only one session exchange", calls)
		}

		checkExchangeFailure(t, work, stderr)
	})

	t.Run("accepted", func(t *testing.T) {
		t.Parallel()

		work := t.TempDir()
		calls, _ := exchangeRun(t, bin, work, http.StatusOK, 0)
		want := []string{
			"POST " + protocol.PathSession,
			"POST " + protocol.PathSessionRenew,
			"POST " + session.StepPath(protocol.PathSessionStepBegin, "prepare", 0),
			"PUT " + session.StepPath(protocol.PathSessionLog, "prepare", 0),
			"POST " + session.StepPath(protocol.PathSessionStepEnd, "prepare", 0),
			"POST " + session.StepPath(protocol.PathSessionStepBegin, "apply", 0),
			"PUT " + session.StepPath(protocol.PathSessionLog, "apply", 0),
			"POST " + session.StepPath(protocol.PathSessionStepEnd, "apply", 0),
			"POST " + protocol.PathSessionFinish,
		}
		if !slices.Equal(calls, want) {
			t.Errorf("got requests %q, want %q", calls, want)
		}

		got, err := fs.ReadFile(os.DirFS(work), "checkout/order")
		if err != nil || string(got) != "prepare\napply\n" {
			t.Errorf("step order file = %q, %v; want each step once in assignment order", got, err)
		}
	})
}

func checkExchangeFailure(t *testing.T, work, stderr string) {
	t.Helper()
	const warning = `level=WARN msg="open the job session"`
	if strings.Count(stderr, warning) != 1 || !strings.Contains(stderr, "401 "+protocol.ErrorTokenUsed) {
		t.Error("want one warning for a used handoff token")
	}
	for _, field := range []string{"success", "succeeded", "step=", "claim=", "session="} {
		if strings.Contains(stderr, field) {
			t.Errorf("unexpected %q in refusal log", field)
		}
	}

	if _, err := os.Stat(filepath.Join(work, "checkout", "order")); !errors.Is(err, os.ErrNotExist) {
		t.Error("expected no step marker")
	}

	entries, err := os.ReadDir(filepath.Join(work, "steps"))
	if err != nil || len(entries) != 0 {
		t.Error("want an empty step state directory")
	}
}

func exchangeRun(t *testing.T, bin, work string, status, code int) ([]string, string) {
	t.Helper()

	var mu sync.Mutex
	var calls []string

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		calls = append(calls, r.Method+" "+r.RequestURI)

		switch r.URL.Path {
		case protocol.PathSession:
			answerExchange(t, w, r, status)
		case protocol.PathSessionRenew:
			answerRenewal(t, w)
		case protocol.PathSessionFinish:
			var finish protocol.Finish
			if json.NewDecoder(r.Body).Decode(&finish) != nil || !finish.Succeeded {
				t.Error("want a successful finish")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)

	stderr := runWithPipe(t, srv, bin, work, code)
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(calls), stderr
}

func runWithPipe(t *testing.T, srv *httptest.Server, bin, work string, code int) string {
	t.Helper()

	ca := filepath.Join(t.TempDir(), "ca.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(ca, cert, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer

	cmd := command(
		bin,
		"run",
		"--server",
		srv.URL,
		"--handoff",
		"pipe",
		"--work-dir",
		work,
		"--secrets-dir",
		"/dev/shm",
	)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "SSL_CERT_FILE=" + ca}
	cmd.ExtraFiles = []*os.File{handoffPipe(t, pipeCanary)}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}

	if got := cmd.ProcessState.ExitCode(); got != code {
		t.Errorf("exit %d, want %d", got, code)
	}

	if stdout.Len() != 0 || strings.Contains(stderr.String(), pipeCanary) ||
		strings.Contains(stderr.String(), sessionCanary) {
		t.Error("unexpected stdout or token in stderr")
	}

	return stderr.String()
}

func answerExchange(t *testing.T, w http.ResponseWriter, r *http.Request, status int) {
	t.Helper()

	server := "https://" + r.Host
	var req protocol.SessionRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.HandoffToken != pipeCanary ||
		len(req.PublicKey) != ed25519.PublicKeySize {
		t.Error("invalid handoff request")
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	challenge := runner.SessionChallenge(server, pipeCanary, runner.Key{Public: req.PublicKey, CreatedAt: time.Time{}})
	if !ed25519.Verify(req.PublicKey, challenge, req.Proof) {
		t.Error("invalid handoff proof")
	}

	var body any = protocol.Error{Code: protocol.ErrorTokenUsed, Message: "used", Supported: ""}
	if status == http.StatusOK {
		body = exchangeAssignment(server)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Error("write session response")
	}
}

// answerRenewal gives the launcher a new lease. The launcher asks for one before
// its first step.
func answerRenewal(t *testing.T, w http.ResponseWriter) {
	t.Helper()

	w.Header().Set("Content-Type", "application/json")

	err := json.NewEncoder(w).Encode(protocol.RenewResponse{
		ExpiresAt:   time.Date(2099, time.January, 1, 0, 0, 0, 0, time.UTC),
		Lease:       protocol.FromStd(time.Minute),
		Canceled:    false,
		SessionOpen: false,
	})
	if err != nil {
		t.Error("write the renewal response")
	}
}

func exchangeAssignment(server string) protocol.SessionResponse {
	step := func(name string) protocol.Step {
		return protocol.Step{
			Name:             name,
			Role:             "hook",
			Args:             []string{"/bin/sh", "-c", `echo "$0" >> order`, name},
			Env:              nil,
			Dir:              "",
			Timeout:          0,
			AllowFailure:     false,
			ChangesResources: false,
			CountResources:   false,
			TakesValues:      false,
			Outputs:          nil,
		}
	}

	return protocol.SessionResponse{
		Session:           sessionCanary,
		ExpiresAt:         time.Date(2099, time.January, 1, 0, 0, 0, 0, time.UTC),
		Lease:             protocol.FromStd(time.Minute),
		AssignmentVersion: 1,
		Assignment: protocol.Assignment{
			Namespace:      "acme",
			Unit:           "opentofu/acme/net",
			Tool:           "opentofu",
			Job:            "job-1",
			Phase:          "plan",
			Sweep:          "",
			ServerURL:      server,
			Source:         nil,
			Steps:          []protocol.Step{step("prepare"), step("apply")},
			TimeLimit:      0,
			Plan:           nil,
			Profiles:       nil,
			GitCredentials: "none",
			GitHelper:      "",
			Profile:        "",
			FileSet:        nil,
			Variables:      false,
		},
	}
}
