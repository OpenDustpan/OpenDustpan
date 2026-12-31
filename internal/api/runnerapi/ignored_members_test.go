//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package runnerapi_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// newMembers returns the JSON object of body with two more members, as a client of a
// later release sends it.
func newMembers(t *testing.T, body any) map[string]any {
	t.Helper()

	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal the body: %v", err)
	}

	var members map[string]any
	if err := json.Unmarshal(raw, &members); err != nil {
		t.Fatalf("read the body: %v", err)
	}

	members["private-body-field"] = "private-body-value"
	members["private-body-other"] = map[string]any{"private-body-inner": 1}

	return members
}

// TestRunnerRequestsWithNewFields proves that the server accepts a request of a later
// release of the runner or the launcher. It writes one debug line for the runner with
// the number of the fields, and no name and no value of one.
func TestRunnerRequestsWithNewFields(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			sendNewFields(t, newSessionEnv(t, b))
		})
	}
}

func sendNewFields(t *testing.T, s *sessionEnv) {
	t.Helper()

	line := "runner=" + s.runner.id + " fields="
	if strings.Contains(s.logs.String(), line) {
		t.Fatal("the server wrote the line before a request with new fields")
	}

	var heartbeat protocol.Heartbeat

	for range 2 {
		if status, raw := s.runner.call(protocol.PathHeartbeat, newMembers(t, heartbeat)); status != http.StatusOK {
			t.Fatalf("heartbeat = %d %s, want 200", status, raw)
		}
	}

	l := s.launch()
	s.jobs.endPlan()
	l.expect(t, "finish", l.post(
		protocol.PathSessionFinish,
		newMembers(
			t,
			protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false},
		),
	), http.StatusNoContent, "")

	if out := s.claimer.outcome.Load(); out == nil || !out.Succeeded {
		t.Fatalf("outcome = %+v, want the success of the known field", out)
	}

	logs := s.logs.String()
	if n := strings.Count(logs, line); n != 1 || !strings.Contains(logs, line+"2\n") {
		t.Fatalf("lines of the runner = %d, want one with 2 fields", n)
	}

	if strings.Contains(logs, "private-body-") {
		t.Fatal("the log holds text of an ignored field")
	}
}

// TestUnverifiedRunnerGetsNoLine proves that a request whose proof is not valid
// writes no line about its fields, so a caller cannot fill the memory of the server.
func TestUnverifiedRunnerGetsNoLine(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)

			var heartbeat protocol.Heartbeat

			body := newMembers(t, heartbeat)

			status, raw := s.runner.callWith(s.launch().priv, protocol.PathHeartbeat, body)
			if status != http.StatusUnauthorized {
				t.Fatalf("heartbeat with another key = %d %s, want 401", status, raw)
			}

			if strings.Contains(s.logs.String(), "fields=") {
				t.Fatal("the server wrote the line for a caller that it did not verify")
			}
		})
	}
}

// TestJoinWithNewFieldsWritesALine proves that a join of a later release is accepted,
// and that the line names the runner that joined.
func TestJoinWithNewFieldsWritesALine(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			r := s.newRunner("builder-2")
			token := s.joinToken(s.pool)

			status, raw := r.raw(protocol.PathJoin, newMembers(t, protocol.JoinRequest{
				Token: token, Pool: s.pool, Name: r.name, Kind: string(runner.KindMachine),
				Isolation: string(runner.IsolationGVisor), Labels: nil, PublicKey: r.pub,
				Proof: ed25519.Sign(r.priv, runner.JoinChallenge(serverURL, s.pool, r.name, token)),
			}), r.release)
			if status != http.StatusOK {
				t.Fatalf("join = %d %s, want 200", status, raw)
			}

			var joined protocol.JoinResponse

			decode(t, raw, &joined)

			if !strings.Contains(s.logs.String(), "runner="+joined.Runner+" fields=2\n") {
				t.Fatal("the server wrote no line for the runner that joined")
			}
		})
	}
}

// TestClaimWithNewFieldsWritesALine proves that a workspace claim of a later release is
// accepted, and that the line names the workspace.
func TestClaimWithNewFieldsWritesALine(t *testing.T) {
	t.Parallel()

	logs := &syncBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	w := newClaimWorldWith(t, allowAllAuthorizer{}, func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b },
		func(cfg *runnerapi.Config) {
			cfg.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		})

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer("job-1"),
		newMembers(t, registerBody(w, "job-1", "a.b")))
	if status != http.StatusCreated {
		t.Fatalf("register = %d %s, want 201", status, raw)
	}

	if !strings.Contains(logs.String(), "workspace="+w.wsID+" fields=2\n") {
		t.Fatal("the server wrote no line for the workspace of the claim")
	}
}

// TestStepEndWithNoExitCode proves that the route refuses a step end whose exit code
// has a wrong name, and records no end.
func TestStepEndWithNoExitCode(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			l := s.launch()

			l.expect(t, "step end", l.post(strings.Replace(protocol.PathSessionStepEnd, "{step}", "plan", 1),
				map[string]any{"exit_code": 1, "cleanupMode": "process-group"}), http.StatusBadRequest, "invalid")

			s.jobs.mu.Lock()
			defer s.jobs.mu.Unlock()

			if len(s.jobs.ended) != 0 {
				t.Fatalf("ended steps = %v, want none", s.jobs.ended)
			}
		})
	}
}
