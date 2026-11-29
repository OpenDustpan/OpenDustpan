package runnerapi_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// lostEnd sends an exit report of the step init under the session of l.
func lostEnd(l *launcher) lcall {
	return l.post(stepPath(protocol.PathSessionStepEnd, "init"), protocol.StepEnd{
		ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
	})
}

// checkUnverifiedEndRefusal checks that e is the entry of an exit report that
// the session layer refused before the proof: installation scope, denied,
// reason claim-lost, the session as a hash of 16 hex, the unverified mark, and
// no runner, claim, job or session ID.
func checkUnverifiedEndRefusal(t *testing.T, s *sessionEnv, l *launcher, e *audit.Entry) {
	t.Helper()

	if e.Namespace != audit.ServerScope || e.Outcome != audit.OutcomeDenied || e.Reason != "claim-lost" ||
		e.Action != "runner.step.end-refused" || e.JobID != "" || e.Subject == s.runner.id {
		t.Errorf("entry = %+v, want a denied claim-lost entry in the installation scope with no runner and no job", e)
	}

	hash := sha256Hex(l.id)[:16]
	if !holdsChange(*e, "session", hash) {
		t.Errorf("entry = %+v, want the change session = %s", e, hash)
	}

	if !holdsChange(*e, "sessionVerified", "false") {
		t.Errorf("entry = %+v, want the change sessionVerified = false", e)
	}

	text := fmt.Sprintf("%+v", *e)

	for _, secret := range []string{l.id, s.runner.id, s.work.Operation} {
		if secret != "" && containsText(text, secret) {
			t.Errorf("entry holds %q: %s", secret, text)
		}
	}
}

// containsText reports whether text holds part.
func containsText(text, part string) bool {
	for i := 0; i+len(part) <= len(text); i++ {
		if text[i:i+len(part)] == part {
			return true
		}
	}

	return false
}

// TestStepEndLostClaimAuditedUnverified proves that an exit report under a
// claim that a takeover ended, or whose lease passed, answers 409 claim-lost
// and writes one unverified entry. With the call of recordUnverifiedEndRefusal
// removed, no entry exists.
func TestStepEndLostClaimAuditedUnverified(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		lose func(s *sessionEnv)
	}{
		{name: "takeover", lose: func(s *sessionEnv) { s.takeOver() }},
		{name: "expired lease", lose: func(s *sessionEnv) { s.lapse(s.work.Operation) }},
	}

	for _, b := range wiringBackends() {
		for _, tc := range cases {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, nil)
				l := s.launch()

				tc.lose(s)

				l.expect(t, "end under a lost claim", lostEnd(l), http.StatusConflict, protocol.ErrorClaimLost)

				entries := log.endRefusals()
				if len(entries) != 1 {
					t.Fatalf("end refusal entries = %+v, want 1", entries)
				}

				checkUnverifiedEndRefusal(t, s, l, &entries[0])
			})
		}
	}
}

// TestStepEndRefusalEntryHasNoTokenText proves that the entry of a refusal
// before the proof holds the session ID only as a hash and holds no token
// text. With the raw ID in the entry, the test fails. A session ID that is
// empty or longer than the bound gets no entry, because the check of the proof
// subject refuses it before the lookup of the session.
func TestStepEndRefusalEntryHasNoTokenText(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			s.takeOver()

			c := lostEnd(l)
			l.expect(t, "end under a lost claim", c, http.StatusConflict, protocol.ErrorClaimLost)

			entries := log.endRefusals()
			if len(entries) != 1 {
				t.Fatalf("end refusal entries = %+v, want 1", entries)
			}

			text := fmt.Sprintf("%+v", entries[0])
			for _, secret := range []string{l.id, hostileToken} {
				if containsText(text, secret) {
					t.Errorf("entry holds %q: %s", secret, text)
				}
			}
		})

		runRefusedSubjects(t, b)
	}
}

// runRefusedSubjects runs the cases of TestStepEndRefusalEntryHasNoTokenText
// with a session ID that is empty or longer than the bound: each answers 401
// bad-proof and writes no entry.
func runRefusedSubjects(t *testing.T, b backend) {
	t.Helper()

	subjects := []struct {
		name    string
		subject string
	}{
		{name: "empty session ID", subject: ""},
		{name: "session ID over the bound", subject: overBoundSessionID()},
	}

	for _, sc := range subjects {
		t.Run(b.name+"/"+sc.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			l := s.launch()

			s.takeOver()

			c := lostEnd(l)
			c.subject = sc.subject

			status, body := l.do(c)
			if status != http.StatusUnauthorized || errorCode(t, body) != protocol.ErrorBadProof {
				t.Fatalf("end with the %s = %d %s, want 401 bad-proof", sc.name, status, body)
			}

			if entries := log.endRefusals(); len(entries) != 0 {
				t.Fatalf("end refusal entries = %+v, want none", entries)
			}
		})
	}
}

// overBoundSessionID returns a session ID of one byte more than the bound of 128 bytes.
func overBoundSessionID() string {
	return runner.SessionIDPrefix + strings.Repeat("a", 129-len(runner.SessionIDPrefix))
}

// TestStepEndLostClaimFloodBounded proves the denial limiter: many reports from
// one client in one window answer 409 each and write one entry, and the next
// window writes one entry with the count of the others. With the limiter
// removed, each report writes an entry.
func TestStepEndLostClaimFloodBounded(t *testing.T) {
	t.Parallel()

	const (
		window = time.Minute
		floods = 12
	)

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			clock := newFakeClock()
			limiter := denylimit.New(denylimit.Config{
				Window: window, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: clock.Now,
			})

			s, log := newAuditedSessionEnv(t, b, limiter)
			l := s.launch()

			s.takeOver()

			for range floods {
				l.expect(t, "end under a lost claim", lostEnd(l), http.StatusConflict, protocol.ErrorClaimLost)
			}

			if entries := log.endRefusals(); len(entries) != 1 {
				t.Fatalf("entries after %d reports in one window = %d, want 1", floods, len(entries))
			}

			clock.Advance(window + time.Second)
			l.expect(t, "end in the next window", lostEnd(l), http.StatusConflict, protocol.ErrorClaimLost)

			entries := log.endRefusals()
			if len(entries) < 2 {
				t.Fatalf("entries after the next window = %d, want at least 2", len(entries))
			}

			if !slices.ContainsFunc(entries, func(e audit.Entry) bool {
				return holdsChange(e, "suppressed", strconv.Itoa(floods-1))
			}) {
				t.Fatalf("entries = %+v, want one that counts %d suppressed reports", entries, floods-1)
			}
		})
	}
}

// failingServerAudit refuses each installation-scope append.
type failingServerAudit struct{ *testAudit }

func (failingServerAudit) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errStoreDown
}

// failServerAppends wraps the test audit log a so that each installation-scope
// append fails.
func failServerAppends(t *testing.T, a audit.Store) failingServerAudit {
	t.Helper()

	inner, ok := a.(*testAudit)
	if !ok {
		t.Fatal("the handler has no test audit log")
	}

	return failingServerAudit{inner}
}

// TestStepEndRefusalStandsWhenAuditFails proves that a failed append does not
// change the answer (409 claim-lost, no panic), is counted, and does not put
// the text of the store error in the response.
func TestStepEndRefusalStandsWhenAuditFails(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			failures := new(atomic.Int32)

			s, log := newAuditedSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
				cfg.Audit = failServerAppends(t, cfg.Audit)
				cfg.OnAuditFailure = func() { failures.Add(1) }
			})
			l := s.launch()

			s.takeOver()

			status, body := l.do(lostEnd(l))
			if status != http.StatusConflict || errorCode(t, body) != protocol.ErrorClaimLost {
				t.Fatalf("end under a lost claim = %d %s, want 409 claim-lost", status, body)
			}

			if containsText(string(body), hostileToken) {
				t.Errorf("response holds the text of the store error: %s", body)
			}

			if entries := log.endRefusals(); len(entries) != 0 {
				t.Fatalf("entries = %+v, want none after a failed append", entries)
			}

			if n := failures.Load(); n != 1 {
				t.Fatalf("failures counted = %d, want 1", n)
			}
		})
	}
}
