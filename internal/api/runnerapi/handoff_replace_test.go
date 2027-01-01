package runnerapi_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// handoffReplacements returns the entries of a replaced handoff token in the
// store of s.
func handoffReplacements(t *testing.T, s *sessionEnv) []audit.Entry {
	t.Helper()

	list, err := s.store.audit.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	var out []audit.Entry

	for i := range list.Entries {
		e := &list.Entries[i]
		if v, ok := refusalChange(e, "event"); ok && v == string(runner.EventHandoffReplaced) {
			out = append(out, *e)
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

				s := newSessionEnvWith(t, b, func(*runnerapi.Config) {})
				first := s.runner.handoff(s.work.Operation)

				if got := handoffReplacements(t, s); len(got) != 0 {
					t.Fatalf("entries of the first token = %+v, want none", got)
				}

				s.clock.advance(tc.advance)
				second := s.runner.handoff(s.work.Operation)

				checkReplacementEntry(t, s, tc.state, first, second)
			})
		}
	}
}

// checkReplacementEntry checks that the store holds one entry of a replaced
// handoff token of the work of s, with the state of that token, and that the
// entry holds no secret of secrets and no hash of one.
func checkReplacementEntry(t *testing.T, s *sessionEnv, state runner.HandoffTokenState, secrets ...string) {
	t.Helper()

	got := handoffReplacements(t, s)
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

	text := fmt.Sprintf("%+v", got[0])
	for _, secret := range secrets {
		if strings.Contains(text, secret) || strings.Contains(text, sha256Hex(secret)) {
			t.Error("the entry holds a token or its hash")
		}
	}
}

// badReplacementEntry makes each entry of a replacement not valid, so the store
// cannot append it.
type badReplacementEntry struct {
	runner.SessionStore
}

func (b badReplacementEntry) IssueHandoffToken(
	ctx context.Context, tok runner.HandoffToken, c durable.Claim, fence namespace.Fence, audited runner.HandoffAudit,
) error {
	err := b.SessionStore.IssueHandoffToken(ctx, tok, c, fence, func(old runner.HandoffReplacement) []audit.Entry {
		e := audited(old)
		for i := range e {
			e[i].Action = ""
		}

		return e
	})
	if err != nil {
		return fmt.Errorf("issue with a bad entry: %w", err)
	}

	return nil
}

func (b badReplacementEntry) CheckHandoffToken(
	ctx context.Context, sum string, kind runner.SessionKind, now time.Time,
) error {
	return forwardHandoffCheck(ctx, b.SessionStore, sum, kind, now)
}

// TestHandoffReplacementWithoutRecordChangesNothing proves that the answer holds
// no token when the entry of the replacement cannot be written, and that the
// first token still opens a session.
func TestHandoffReplacementWithoutRecordChangesNothing(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			var faults atomic.Int64

			s := newSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
				cfg.OnAuditFailure = func() { faults.Add(1) }
				cfg.Handoffs = badReplacementEntry{SessionStore: cfg.Handoffs}
			})
			first := s.runner.handoff(s.work.Operation)

			status, body := s.runner.call(opPath(s.work.Operation, "handoff"), nil)
			if status != http.StatusInternalServerError || strings.Contains(string(body), runner.HandoffTokenPrefix) {
				t.Fatalf("handoff = %d %s, want 500 with no token", status, body)
			}

			if faults.Load() != 1 || !strings.Contains(s.logs.String(), "runnerapi.handoff-replaced") {
				t.Errorf("replacement audit failures = %d, want one and its fault log", faults.Load())
			}

			if got := handoffReplacements(t, s); len(got) != 0 {
				t.Fatalf("entries = %+v, want none", got)
			}

			if status, body = s.sendExchange(s.newExchange(first)); status != http.StatusOK {
				t.Fatalf("exchange of the first token = %d %s, want 200", status, body)
			}
		})
	}
}

// refusedHandoffs checks that each extra request is rate limited.
func refusedHandoffs(t *testing.T, s *sessionEnv, requests int) {
	t.Helper()

	for range requests {
		status, body := s.runner.call(opPath(s.work.Operation, "handoff"), nil)
		if status != http.StatusTooManyRequests || errorCode(t, body) != protocol.ErrorRateLimited {
			t.Fatalf("handoff = %d, want 429 rate-limited", status)
		}
	}
}

// TestHandoffRequestsOfOneClaimHaveALimit sends 50 handoff requests for one claim
// in one second. Two get a token, each other one gets 429 before the server writes
// a token, and no replacement is without its entry.
func TestHandoffRequestsOfOneClaimHaveALimit(t *testing.T) {
	t.Parallel()

	const requests, limit = 50, 2

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			s.clock.hold()

			s.runner.handoff(s.work.Operation)
			second := s.runner.handoff(s.work.Operation)
			refusedHandoffs(t, s, requests-limit)

			if replaced := len(handoffReplacements(t, s)); replaced != 1 {
				t.Fatalf("replacement entries = %d, want one", replaced)
			}

			denied := log.entriesOf("runner.handoff.refused")
			if len(denied) != 1 || denied[0].Subject != s.runner.id || denied[0].Outcome != audit.OutcomeDenied {
				t.Fatalf("denied entries = %+v, want one of the runner %s", denied, s.runner.id)
			}

			if status, _ := s.sendExchange(s.newExchange(second)); status != http.StatusOK {
				t.Fatalf("exchange of the second token = %d, want 200", status)
			}
		})
	}
}

// TestHandoffRollingLimit checks that each token frees its own place one
// second later, and that a proxy token has its own limit.
func TestHandoffRollingLimit(t *testing.T) {
	t.Parallel()

	p := newProxyEnv(t)
	p.clock.hold()
	p.clock.advance(time.Second - time.Duration(p.clock.now().Nanosecond()))

	p.runner.handoff(p.work.Operation)
	p.clock.advance(500 * time.Millisecond)
	p.runner.handoff(p.work.Operation)
	refusedHandoffs(t, p.sessionEnv, 1)
	p.proxyHandoff()

	p.clock.advance(500 * time.Millisecond)
	p.runner.handoff(p.work.Operation)
	refusedHandoffs(t, p.sessionEnv, 1)
	p.clock.advance(500 * time.Millisecond)
	p.runner.handoff(p.work.Operation)
}

// TestHandoffConflictIsNotAnAuditFault tries to issue a token after the session opened.
func TestHandoffConflictIsNotAnAuditFault(t *testing.T) {
	t.Parallel()

	var faults atomic.Int64

	s := newSessionEnvWith(t, wiringBackends()[0], func(cfg *runnerapi.Config) {
		cfg.OnAuditFailure = func() { faults.Add(1) }
	})
	first := s.runner.handoff(s.work.Operation)

	if status, _ := s.sendExchange(s.newExchange(first)); status != http.StatusOK {
		t.Fatalf("exchange = %d, want 200", status)
	}

	status, _ := s.runner.call(opPath(s.work.Operation, "handoff"), nil)
	if status != http.StatusConflict || faults.Load() != 0 {
		t.Fatalf("handoff = %d, audit faults = %d, want 409 with no audit fault", status, faults.Load())
	}
}
