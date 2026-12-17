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
// error may contain the unknown field name, so it must not reach the log.
const invalidRunnerBody = `{"private-body-field":"private-body-value"}`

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
