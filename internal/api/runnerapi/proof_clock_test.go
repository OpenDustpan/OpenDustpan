package runnerapi_test

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// proofSkew is the difference between the clock of an instance and the clock
// of the database in these tests.
const proofSkew = 10 * time.Minute

const sessionExchange = "session exchange"

// proofPath is a path that needs a nonce.
type proofPath struct {
	name string
	// prepare returns a function that sends one proof to the server at url.
	// Each call sends the same request with the nonce and the time of st.
	prepare func(s *sessionEnv) func(url string, st stamp) (int, []byte)
	// first is the status of the first use of a proof.
	first int
}

func proofPaths() []proofPath {
	return []proofPath{
		{name: "rotation", first: http.StatusNoContent, prepare: func(s *sessionEnv) func(string, stamp) (int, []byte) {
			pub, priv := newKeyPair(s.t)
			next := runner.Key{Public: pub, CreatedAt: time.Time{}}

			return s.runnerCall(s.runner, protocol.PathRotate, protocol.RotateRequest{
				PublicKey: pub, NextProof: ed25519.Sign(priv, runner.RotateChallenge(s.runner.id, next)),
			})
		}},
		{name: "poll", first: http.StatusNoContent, prepare: func(s *sessionEnv) func(string, stamp) (int, []byte) {
			return s.runnerCall(s.runner, protocol.PathPoll,
				protocol.PollRequest{Wait: 0, AssignmentVersion: runner.AssignmentVersion})
		}},
		{name: "handoff", first: http.StatusOK, prepare: func(s *sessionEnv) func(string, stamp) (int, []byte) {
			return s.runnerCall(s.runner, opPath(s.work.Operation, "handoff"), nil)
		}},
		{
			// The step user is not valid, so the first exchange keeps the nonce
			// and the handoff token stays live. A replay after a session opened
			// fails at the token, before the nonce.
			name: sessionExchange, first: http.StatusBadRequest,
			prepare: func(s *sessionEnv) func(string, stamp) (int, []byte) {
				x := s.newExchange(s.runner.handoff(s.work.Operation))
				x.stepUser = json.RawMessage(`"not a step user"`)

				return func(url string, st stamp) (int, []byte) {
					x.nonce, x.at = st.nonce, st.at

					return s.exchangeAt(url, x)
				}
			},
		},
	}
}

// runnerCall returns a function that sends the request to path with a proof of
// the key that r has now.
func (s *sessionEnv) runnerCall(r *fakeRunner, path string, body any) func(url string, st stamp) (int, []byte) {
	raw, key := encodeBody(s.t, body), r.priv

	return func(url string, st stamp) (int, []byte) {
		return s.sendSigned(http.MethodPost, path, raw, sum(raw), signing{
			subject: r.id, key: key, at: st.at, nonce: st.nonce, release: r.release,
			contentHash: "", server: url,
		})
	}
}

// skewed serves a second instance over the same store, with a clock that
// differs by d. It returns its URL and its audit log.
func (s *sessionEnv) skewed(d time.Duration) (string, *testAudit) {
	s.t.Helper()

	return s.auditedReplica(func(cfg *runnerapi.Config) { cfg.Now = func() time.Time { return fresh(s.t).at.Add(d) } })
}

func wantProofRefusal(t *testing.T, status int, body []byte, cause error) {
	t.Helper()

	if status != http.StatusUnauthorized || errorCode(t, body) != protocol.ErrorBadProof ||
		!strings.Contains(errorMessage(t, body), cause.Error()) {
		t.Fatalf("answer = %d %s, want 401 bad-proof with %q", status, body, cause)
	}
}

// wantProofDenial checks that log holds one denied entry with the reason code.
// A session exchange names no runner before its session opens.
func wantProofDenial(t *testing.T, log *testAudit, runnerID string, tc proofPath, reason string) {
	t.Helper()

	action, subject := "runner.request.refused", runnerID
	if tc.name == sessionExchange {
		action, subject = sessionRefusedAction, "unverified-launcher"
	}

	var found []audit.Entry

	all := log.entriesOf(action)
	for i := range all {
		if strings.Contains(all[i].Reason, reason) {
			found = append(found, all[i])
		}
	}

	if len(found) != 1 || found[0].Outcome != audit.OutcomeDenied || found[0].Subject != subject {
		t.Fatalf("%s entries with %s = %+v of %+v, want one denial of %s", action, reason, found, all, subject)
	}
}

// TestInstanceAheadLetsNoProofComeBack proves that an instance whose clock is
// 10 minutes ahead does not delete the nonce of a proof that another instance
// still accepts.
func TestInstanceAheadLetsNoProofComeBack(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		for _, tc := range proofPaths() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, nil)
				ahead, _ := s.skewed(proofSkew)
				poll := s.runnerCall(joinedBuilder(t, s.env, s.pool, "builder-2"), protocol.PathPoll,
					protocol.PollRequest{Wait: 0, AssignmentVersion: runner.AssignmentVersion})
				send, st := tc.prepare(s), fresh(t)

				if status, body := send("", st); status != tc.first {
					t.Fatalf("first use = %d %s, want %d", status, body, tc.first)
				}

				later := stamp{nonce: newNonce(t), at: fresh(t).at.Add(proofSkew)}
				if status, body := poll(ahead, later); status != http.StatusNoContent {
					t.Fatalf("poll of the instance that is ahead = %d %s, want 204", status, body)
				}

				status, body := send("", st)
				wantProofRefusal(t, status, body, runner.ErrReplay)
				wantProofDenial(t, log, s.runner.id, tc, "nonce-replay")
			})
		}
	}
}

// TestInstanceBehindRefusesAnOldProof proves that an instance whose clock is
// 10 minutes behind does not accept a proof whose nonce the store may have
// deleted.
func TestInstanceBehindRefusesAnOldProof(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		for _, tc := range proofPaths() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s := newSessionEnv(t, b)
				behind, log := s.skewed(-proofSkew)
				send := tc.prepare(s)
				old := stamp{nonce: newNonce(t), at: fresh(t).at.Add(-proofSkew)}

				status, body := send(behind, old)
				wantProofRefusal(t, status, body, runner.ErrProofStale)
				wantProofDenial(t, log, s.runner.id, tc, "proof-stale")
			})
		}
	}
}

// TestStaleProofHidesNoReplay sends a stale proof and then a replay of one
// runner in one window of the denial limiter. Each cause has its own entry.
func TestStaleProofHidesNoReplay(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			behind, log := s.skewed(-runner.MaxClockSkew - runner.ProofWindow)
			poll := s.runnerCall(s.runner, protocol.PathPoll,
				protocol.PollRequest{Wait: 0, AssignmentVersion: runner.AssignmentVersion})

			at := fresh(t).at.Add(-runner.MaxClockSkew - runner.ProofWindow)
			stale := stamp{nonce: newNonce(t), at: at.Add(-runner.ProofWindow / 2)}
			good := stamp{nonce: newNonce(t), at: at.Add(runner.ProofWindow / 2)}

			status, body := poll(behind, stale)
			wantProofRefusal(t, status, body, runner.ErrProofStale)

			if status, body = poll(behind, good); status != http.StatusNoContent {
				t.Fatalf("poll = %d %s, want 204", status, body)
			}

			status, body = poll(behind, good)
			wantProofRefusal(t, status, body, runner.ErrReplay)

			for _, reason := range []string{"proof-stale", "nonce-replay"} {
				wantProofDenial(t, log, s.runner.id, proofPath{name: "poll", prepare: nil, first: 0}, reason)
			}
		})
	}
}
