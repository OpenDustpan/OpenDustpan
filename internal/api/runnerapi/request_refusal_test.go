package runnerapi_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	requestRefusedAction = "runner.request.refused"
	joinRefusedAction    = "runner.join.refused"
)

// doctoredMembers is the store of the runners with a change to the runner that
// Runner returns, or with a failure.
type doctoredMembers struct {
	runner.MemberStore

	change func(rn *runner.Runner) error
}

func (d doctoredMembers) Runner(ctx context.Context, id string) (runner.Runner, error) {
	rn, err := d.MemberStore.Runner(ctx, id)
	if err != nil {
		return runner.Runner{}, fmt.Errorf("get: %w", err)
	}

	if changeErr := d.change(&rn); changeErr != nil {
		return runner.Runner{}, changeErr
	}

	return rn, nil
}

// withReason returns the entries of the action with the reason. The recorder
// writes the route after the reason.
func (a *testAudit) withReason(action, reason string) []audit.Entry {
	var found []audit.Entry

	entries := a.entriesOf(action)
	for i := range entries {
		if entries[i].Reason == reason || strings.HasPrefix(entries[i].Reason, reason+" ") {
			found = append(found, entries[i])
		}
	}

	return found
}

// checkRefusal fails unless the log holds exactly one denied entry of the
// action with the reason, for the subject, in the installation scope. No part
// of the entry holds one of the secrets.
func (a *testAudit) checkRefusal(t *testing.T, action, reason, subject string, secrets ...string) {
	t.Helper()

	found := a.withReason(action, reason)
	if len(found) != 1 {
		t.Fatalf("%s entries with the reason %s = %d, want 1", action, reason, len(found))
	}

	e := found[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != subject || e.Namespace != audit.ServerScope ||
		e.Object != identity.ServerObject().String() || e.SourceIP == "" {
		t.Errorf("entry = %+v, want a denied entry of %s in the installation scope with the client address", e, subject)
	}

	for _, s := range secrets {
		if s != "" && strings.Contains(fmt.Sprint(e), s) {
			t.Errorf("the entry of %s holds request data", reason)
		}
	}
}

// TestReleaseRefusalIsAudited proves that each route that shares the check of
// the release header writes an entry when the check refuses. The entry names
// no caller, because no proof and no token was checked.
func TestReleaseRefusalIsAudited(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, path := range []string{protocol.PathJoin, protocol.PathHeartbeat, protocol.PathPoll, protocol.PathRotate} {
			for name, release := range map[string]string{
				"none": "", "unparsable": "release-secret", "ahead": "99.0.0", "too old": "0.1.0",
			} {
				t.Run(b.name+path+" "+name, func(t *testing.T) {
					t.Parallel()

					s, log := newAuditedSessionEnv(t, b, nil)

					status, body := s.runner.send(path, []byte(`{}`), "", release)
					if status != http.StatusBadRequest && status != http.StatusUpgradeRequired {
						t.Fatalf("%s = %d %s, want 400 or 426", path, status, body)
					}

					log.checkRefusal(t, requestRefusedAction, "release", "unverified-caller", release)
				})
			}
		}
	}
}

// TestRunnerProofRefusalIsAudited proves the entry of each refusal of the
// proof of a runner key. Only a verified proof gives the entry a runner: the
// subject of another proof is a value that the caller chose.
func TestRunnerProofRefusalIsAudited(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			r := s.runner
			beat := protocol.Heartbeat{Claims: nil, Free: 0}

			const badHeader = "v1 sub=forged-header"

			status, _ := r.send(protocol.PathHeartbeat, encodeBody(t, beat), badHeader, r.release)
			wantStatus(t, "bad header", status, http.StatusUnauthorized)
			log.checkRefusal(t, requestRefusedAction, "proof-header", "unverified-caller", "forged-header")

			unknown := *r
			unknown.id = "rnr-that-never-joined"
			status, _ = unknown.call(protocol.PathHeartbeat, beat)
			wantStatus(t, "unknown runner", status, http.StatusUnauthorized)
			log.checkRefusal(t, requestRefusedAction, "runner-unknown", "unverified-caller", unknown.id)

			_, other := newKeyPair(t)
			status, _ = r.callWith(other, protocol.PathHeartbeat, beat)
			wantStatus(t, "another key", status, http.StatusUnauthorized)
			log.checkRefusal(t, requestRefusedAction, "proof-key", "unverified-caller", r.id)

			st := fresh(t)
			st.at = s.clock.now()

			req := protocol.PollRequest{Wait: 0, AssignmentVersion: runner.AssignmentVersion}
			status, _ = r.rawSigned(r.priv, protocol.PathPoll, req, r.release, st)
			wantStatus(t, "first poll", status, http.StatusNoContent)
			status, _ = r.rawSigned(r.priv, protocol.PathPoll, req, r.release, st)
			wantStatus(t, "replayed poll", status, http.StatusUnauthorized)
			log.checkRefusal(t, requestRefusedAction, "nonce-replay", r.id, st.nonce)

			s.clock.advance(runner.MaxKeyAge + time.Hour)

			status, _ = r.call(protocol.PathHeartbeat, beat)
			wantStatus(t, "expired key", status, http.StatusUnauthorized)
			log.checkRefusal(t, requestRefusedAction, "key-expired", r.id)
		})
	}
}

func wantStatus(t *testing.T, what string, got, want int) {
	t.Helper()

	if got != want {
		t.Fatalf("%s = %d, want %d", what, got, want)
	}
}

// doctoredReplica returns the URL and the audit log of a replica whose store
// of the runners gives each runner after change.
func (s *sessionEnv) doctoredReplica(change func(rn *runner.Runner) error) (string, *testAudit) {
	s.t.Helper()

	var log *testAudit

	url := s.replica(func(cfg *runnerapi.Config) {
		cfg.Members = doctoredMembers{MemberStore: cfg.Members, change: change}

		if a, ok := cfg.Audit.(*testAudit); ok {
			log = a
		}
	})

	if log == nil {
		s.t.Fatal("the replica has no test audit log")
	}

	return url, log
}

// TestRunnerStoreRefusalIsAudited proves the entry of a retired runner and of
// a store that fails, and that the answer stays the one of the error.
func TestRunnerStoreRefusalIsAudited(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, reason string
		status       int
		verified     bool
		change       func(rn *runner.Runner) error
	}{
		{"retired", "runner-retired", http.StatusForbidden, true, func(rn *runner.Runner) error {
			rn.RetiredAt = time.Now()

			return nil
		}},
		{"unavailable", "runner-store", http.StatusServiceUnavailable, false, func(*runner.Runner) error {
			return fmt.Errorf("select runner: %w", namespace.ErrUnavailable)
		}},
	}

	for _, b := range wiringBackends() {
		for _, tt := range tests {
			t.Run(b.name+" "+tt.name, func(t *testing.T) {
				t.Parallel()

				s := newSessionEnv(t, b)

				url, log := s.doctoredReplica(tt.change)
				s.server.URL = url

				status, _ := s.runner.call(protocol.PathHeartbeat, protocol.Heartbeat{Claims: nil, Free: 0})
				wantStatus(t, tt.name, status, tt.status)

				subject := "unverified-caller"
				if tt.verified {
					subject = s.runner.id
				}

				log.checkRefusal(t, requestRefusedAction, tt.reason, subject)
			})
		}
	}
}

// TestJoinRefusalIsAudited proves the entry of each refusal of a join after
// its body decodes. The entry never holds the join token or its hash.
func TestJoinRefusalIsAudited(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)

			join := func(name, pool, token string, signer ed25519.PrivateKey, status int, reason string) {
				t.Helper()

				r := s.newRunner(name)
				if signer == nil {
					signer = r.priv
				}

				got, body := r.raw(protocol.PathJoin, protocol.JoinRequest{
					Token: token, Pool: pool, Name: name, Kind: string(runner.KindMachine),
					Isolation: string(runner.IsolationGVisor), Labels: nil, PublicKey: r.pub,
					Proof: ed25519.Sign(signer, runner.JoinChallenge(serverURL, pool, name, token)),
				}, r.release)
				if got != status {
					t.Fatalf("join with %s = %d %s, want %d", reason, got, body, status)
				}

				log.checkRefusal(t, joinRefusedAction, reason, "unverified-runner", token, sha256Hex(token))
			}

			_, other := newKeyPair(t)
			used := s.joinToken(s.pool)
			joinedWith(t, s, "builder-2", used)

			join("builder-3", s.pool, "dpj_"+strings.Repeat("a", 43), nil, http.StatusNotFound, "token-unknown")
			join("builder-3", s.pool, used, nil, http.StatusUnauthorized, "token-used")
			join("builder-3", "another-pool", s.joinToken(s.pool), nil, http.StatusBadRequest, "pool-mismatch")
			join("builder-3", s.pool, s.joinToken(s.pool), other, http.StatusUnauthorized, "challenge")
			join("builder-2", s.pool, s.joinToken(s.pool), nil, http.StatusConflict, "runner-online")
			join("", s.pool, s.joinToken(s.pool), nil, http.StatusBadRequest, "join-request")

			late := s.joinToken(s.pool)

			s.clock.advance(8 * 24 * time.Hour)
			join("builder-3", s.pool, late, nil, http.StatusUnauthorized, "token-expired")
		})
	}
}

func joinedWith(t *testing.T, s *sessionEnv, name, token string) {
	t.Helper()

	if status, body := s.newRunner(name).join(s.pool, token); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, body)
	}
}

// TestRequestRefusalFloodIsBounded proves that a flood of one refusal writes
// one entry in a window, and does not hide a refusal with another reason.
func TestRequestRefusalFloodIsBounded(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)

			for range 20 {
				status, _ := s.runner.raw(protocol.PathHeartbeat, json.RawMessage(`{}`), s.runner.release)
				wantStatus(t, "no proof", status, http.StatusUnauthorized)
			}

			status, _ := s.runner.raw(protocol.PathHeartbeat, json.RawMessage(`{}`), "")
			wantStatus(t, "no release", status, http.StatusBadRequest)

			log.checkRefusal(t, requestRefusedAction, "proof-header", "unverified-caller")
			log.checkRefusal(t, requestRefusedAction, "release", "unverified-caller")
		})
	}
}

// TestClaimRouteReleaseRefusalIsAudited proves that a claims route writes the
// entry of a refused release too. The job token of the request never reaches
// the entry.
func TestClaimRouteReleaseRefusalIsAudited(t *testing.T) {
	t.Parallel()

	log := newTestAudit()
	w := newClaimWorldAudited(t, allowAllAuthorizer{}, log)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, w.env.server.URL+claimPath(w.wsID), http.NoBody)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	auth := w.bearer("job-1")
	req.Header.Set("Authorization", auth)

	status, _ := w.env.send(req)
	wantStatus(t, "no release", status, http.StatusBadRequest)
	log.checkRefusal(t, requestRefusedAction, "release", "unverified-caller", strings.TrimPrefix(auth, "Bearer "))
}
