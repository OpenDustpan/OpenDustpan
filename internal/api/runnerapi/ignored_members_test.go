package runnerapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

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
	l.expect(t, "finish", l.post(protocol.PathSessionFinish,
		newMembers(t, protocol.Finish{Succeeded: true, Message: ""})), http.StatusNoContent, "")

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
