package runnerapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

func handoffReplacements(log *testAudit) []audit.Entry {
	var out []audit.Entry

	all := log.entriesOf(string(job.ActionRunnerClaim))
	for i := range all {
		if v, ok := refusalChange(&all[i], "event"); ok && v == string(runner.EventHandoffReplaced) {
			out = append(out, all[i])
		}
	}

	return out
}

// TestHandoffReplacementIsRecorded proves that a second handoff token of a
// claim writes one entry with the state of the first, that a first token writes
// none, and that no entry holds a token or its hash.
func TestHandoffReplacementIsRecorded(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		for _, tc := range []struct {
			name    string
			state   runner.HandoffTokenState
			advance time.Duration
		}{
			{"a good token", runner.HandoffTokenGood, 0},
			{"an expired token", runner.HandoffTokenExpired, runner.HandoffTokenTTL},
		} {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				checkHandoffReplacement(t, b, tc.state, tc.advance)
			})
		}
	}
}

func checkHandoffReplacement(t *testing.T, b backend, state runner.HandoffTokenState, advance time.Duration) {
	t.Helper()

	s, log := newAuditedSessionEnv(t, b, nil)
	first := s.runner.handoff(s.work.Operation)

	if got := handoffReplacements(log); len(got) != 0 {
		t.Fatalf("entries of the first token = %+v, want none", got)
	}

	s.clock.advance(advance)
	second := s.runner.handoff(s.work.Operation)

	got := handoffReplacements(log)
	if len(got) != 1 || got[0].Subject != s.runner.id || got[0].Outcome != audit.OutcomeSuccess {
		t.Fatalf("entries = %+v, want one entry of the runner %s", got, s.runner.id)
	}

	for key, want := range map[string]string{
		"operation": s.work.Operation, "sessionKind": "launcher", "replacedState": string(state),
	} {
		if v := changeOf(&got[0], key); v != want {
			t.Errorf("change %s = %q, want %q", key, v, want)
		}
	}

	for _, secret := range []string{first, second, sha256Hex(first), sha256Hex(second)} {
		if strings.Contains(fmt.Sprintf("%+v", got[0]), secret) {
			t.Error("the entry holds a token or its hash")
		}
	}
}

var errReplaceAppend = errors.New("append failed")

// failingReplaceAudit refuses each append after the test arms it.
type failingReplaceAudit struct {
	*testAudit

	armed atomic.Bool
}

func (a *failingReplaceAudit) Append(
	ctx context.Context, fence namespace.Fence, e audit.Entry,
) (audit.Entry, error) {
	if a.armed.Load() {
		return audit.Entry{}, errReplaceAppend
	}

	return a.testAudit.Append(ctx, fence, e)
}

// TestHandoffReplacementWithoutRecordGivesNoToken proves that the answer holds
// no token when the entry of the replacement cannot be written.
func TestHandoffReplacementWithoutRecordGivesNoToken(t *testing.T) {
	t.Parallel()

	log := &failingReplaceAudit{testAudit: newTestAudit(), armed: atomic.Bool{}}
	s := newSessionEnvWith(t, wiringBackends()[0], func(cfg *runnerapi.Config) { cfg.Audit = log })
	s.runner.handoff(s.work.Operation)
	log.armed.Store(true)

	status, body := s.runner.call(opPath(s.work.Operation, "handoff"), nil)
	if status < http.StatusInternalServerError || strings.Contains(string(body), runner.HandoffTokenPrefix) {
		t.Fatalf("handoff = %d %s, want an error with no token", status, body)
	}
}
