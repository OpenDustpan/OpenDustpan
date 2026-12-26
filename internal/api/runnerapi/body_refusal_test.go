package runnerapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Use a valid proof over a body the strict decoder must refuse. A parser
// error may contain the name of the repeated field, so it must not reach the log.
const invalidRunnerBody = `{"private-body-field":"private-body-value","private-body-field":1}`

func TestRunnerBodyDenials(t *testing.T) {
	t.Parallel()
	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			s, log := newAuditedSessionEnv(t, b, nil)
			r := s.runner
			status, body := r.send(protocol.PathJoin, []byte(invalidRunnerBody), "", r.release)
			log.checkBodyDenial(t, "runner.join.refused", "unverified-runner", status, body)

			for _, tc := range []struct{ path, action string }{
				{protocol.PathRotate, "runner.rotate.refused"},
				{protocol.PathHeartbeat, "runner.heartbeat.refused"},
				{protocol.PathPoll, "runner.poll.refused"},
				{opPath(s.work.Operation, "release"), "runner.claim.release.refused"},
			} {
				code, response := r.call(tc.path, json.RawMessage(invalidRunnerBody))
				log.checkBodyDenial(t, tc.action, r.id, code, response)
			}

			l := s.launch()
			for _, tc := range []struct{ path, action string }{
				{protocol.PathSessionPlanCommit, "runner.plan.commit.refused"},
				{protocol.PathSessionFinish, "runner.finish.refused"},
				{protocol.PathSessionCredentials, "runner.credentials.refused"},
			} {
				code, response := l.do(l.post(tc.path, json.RawMessage(invalidRunnerBody)))
				log.checkBodyDenial(t, tc.action, r.id, code, response)
			}
		})
	}
}

func (a *testAudit) checkBodyDenial(t *testing.T, action, subject string, status int, body []byte) {
	t.Helper()
	if status != http.StatusBadRequest || errorCode(t, body) != protocol.ErrorInvalid {
		t.Errorf("%s returned %d, want 400 invalid", action, status)
	}
	entries := a.entriesOf(action)
	if len(entries) != 1 {
		t.Errorf("%s entries = %d, want 1", action, len(entries))
		return
	}
	entry := entries[0]
	if entry.Outcome != audit.OutcomeDenied || entry.Subject != subject ||
		!strings.HasPrefix(entry.Reason, "invalid-body ") {
		t.Errorf("%s: wrong outcome, subject or reason", action)
	}
	if entry.Namespace != audit.ServerScope || entry.Object != identity.ServerObject().String() ||
		entry.ObjectID != "" {
		t.Errorf("%s: expected a denial on the server", action)
	}
	if strings.Contains(fmt.Sprint(entry), "private-body-") || strings.Contains(string(body), "private-body-") {
		t.Errorf("%s exposed request data", action)
	}
}

// The route wrapper reads the body before any handler or proof check. A body
// above the limit is refused there, and that refusal writes its own entry.
// Each route gets its own server: the limiter folds a repeat refusal of the
// same client into one entry.
func TestRunnerOversizedBodyDenials(t *testing.T) {
	t.Parallel()
	big := []byte(`{"private-body-field":"` + strings.Repeat("x", protocol.MaxBody) + `"}`)
	for _, b := range wiringBackends() {
		for _, path := range []string{protocol.PathJoin, protocol.PathHeartbeat} {
			t.Run(b.name+path, func(t *testing.T) {
				t.Parallel()
				s, log := newAuditedSessionEnv(t, b, nil)
				r := s.runner
				status, body := r.send(path, big, "", r.release)
				if status != http.StatusBadRequest || errorCode(t, body) != protocol.ErrorInvalid {
					t.Errorf("%s returned %d, want 400 invalid", path, status)
				}
				log.checkOversizedDenial(t)
			})
		}
	}
}

func (a *testAudit) checkOversizedDenial(t *testing.T) {
	t.Helper()
	entries := a.entriesOf("runner.body.refused")
	if len(entries) != 1 {
		t.Fatalf("runner.body.refused entries = %d, want 1", len(entries))
	}
	entry := entries[0]
	if entry.Outcome != audit.OutcomeDenied || entry.Subject != "unverified-caller" ||
		!strings.HasPrefix(entry.Reason, "body-too-large") || entry.Namespace != audit.ServerScope {
		t.Errorf("entry = %s %s %s %s, want a denied body-too-large entry on the server",
			entry.Outcome, entry.Subject, entry.Reason, entry.Namespace)
	}
	if strings.Contains(fmt.Sprint(entry), "private-body-") {
		t.Error("the entry exposed request data")
	}
}
