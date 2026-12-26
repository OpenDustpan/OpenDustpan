package runnerapi_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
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

// clear removes each entry of the log.
func (a *testAudit) clear() {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.entries = nil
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
			act := actAs(t, s, clientAddrA)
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

			// The same client gets no second entry: the time of the append would
			// tell it that the runner of the second request exists.
			_, other := newKeyPair(t)
			status, _ = r.callWith(other, protocol.PathHeartbeat, beat)
			wantStatus(t, "another key", status, http.StatusUnauthorized)

			if got := len(log.withReason(requestRefusedAction, "proof-key")); got != 0 {
				t.Errorf("entries of another key after an unknown runner = %d, want 0", got)
			}

			act(clientAddrB)

			status, _ = r.callWith(other, protocol.PathHeartbeat, beat)
			wantStatus(t, "another key of another client", status, http.StatusUnauthorized)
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
			rn.RetiredAt = time.UnixMilli(1)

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

			join := func(name, pool, token string, signer ed25519.PrivateKey, status int, reason, subject string) {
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

				log.checkRefusal(t, joinRefusedAction, reason, subject, token, sha256Hex(token))
			}

			// known joins with a token that the server knows: the entry names it.
			known := func(name, pool, token string, signer ed25519.PrivateKey, status int, reason string) {
				t.Helper()
				join(name, pool, token, signer, status, reason, s.joinTokenID(token))
			}

			_, other := newKeyPair(t)
			used := s.joinToken(s.pool)
			joinedWith(t, s, "builder-2", used)

			join("builder-3", s.pool, "dpj_"+strings.Repeat("a", 43), nil, http.StatusNotFound, "token-unknown",
				"unverified-runner")
			known("builder-3", s.pool, used, nil, http.StatusUnauthorized, "token-used")
			known("builder-3", "another-pool", s.joinToken(s.pool), nil, http.StatusBadRequest, "pool-mismatch")
			known("builder-3", s.pool, s.joinToken(s.pool), other, http.StatusUnauthorized, "challenge")
			known("builder-2", s.pool, s.joinToken(s.pool), nil, http.StatusConflict, "runner-online")
			join("", s.pool, s.joinToken(s.pool), nil, http.StatusBadRequest, "join-request", "unverified-runner")

			late := s.joinToken(s.pool)

			s.clock.advance(8 * 24 * time.Hour)
			known("builder-3", s.pool, late, nil, http.StatusUnauthorized, "token-expired")
		})
	}
}

// joinTokenID returns the ID of the join token with the secret.
func (s *sessionEnv) joinTokenID(secret string) string {
	s.t.Helper()

	tok, _, err := s.store.runners.LookupJoin(s.t.Context(), sha256Hex(secret))
	if err != nil {
		s.t.Fatalf("look up join token: %v", err)
	}

	return tok.ID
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

			act := actAs(t, s, clientAddrB)

			for range 20 {
				status, _ := s.runner.raw(protocol.PathHeartbeat, json.RawMessage(`{}`), s.runner.release)
				wantStatus(t, "no proof", status, http.StatusUnauthorized)
			}

			status, _ := s.runner.raw(protocol.PathHeartbeat, json.RawMessage(`{}`), "")
			wantStatus(t, "no release", status, http.StatusBadRequest)

			log.checkRefusal(t, requestRefusedAction, "proof-header", "unverified-caller")
			log.checkRefusal(t, requestRefusedAction, "release", "unverified-caller")

			// The flood of one client does not hide the refusal of another.
			act(clientAddrA)

			status, _ = s.runner.raw(protocol.PathHeartbeat, json.RawMessage(`{}`), s.runner.release)
			wantStatus(t, "no proof of another client", status, http.StatusUnauthorized)

			if got := len(log.withReason(requestRefusedAction, "proof-header")); got != 2 {
				t.Errorf("entries of two clients = %d, want 2", got)
			}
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

// failingMembers is the store of the runners with a Join that fails.
type failingMembers struct {
	runner.MemberStore

	err error
}

func (f failingMembers) Join(
	context.Context, runner.Joining, namespace.Fence, runner.JoinAudit,
) (runner.Joined, error) {
	return runner.Joined{}, f.err
}

var errAppendRefused = errors.New("append refused")

// brokenServerAudit is an audit log of the installation scope that fails.
type brokenServerAudit struct{ *testAudit }

func (brokenServerAudit) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errAppendRefused
}

// TestJoinStoreRefusalIsAudited proves the reason of each refusal of the store
// at a join.
func TestJoinStoreRefusalIsAudited(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tt := range []struct {
			reason string
			err    error
			status int
		}{
			{"limit", runner.ErrLimit, http.StatusTooManyRequests},
			{"namespace-not-home", namespace.ErrNotHome, http.StatusServiceUnavailable},
			{"join-store", namespace.ErrUnavailable, http.StatusServiceUnavailable},
			{"token-unknown", runner.ErrNotFound, http.StatusNotFound},
		} {
			t.Run(b.name+" "+tt.reason, func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
					cfg.Members = joinOnce{failingMembers{MemberStore: cfg.Members, err: tt.err}, new(atomic.Bool)}
				})

				token := s.joinToken(s.pool)
				status, _ := s.newRunner("builder-3").join(s.pool, token)
				wantStatus(t, tt.reason, status, tt.status)
				log.checkRefusal(t, joinRefusedAction, tt.reason, s.joinTokenID(token), token)
			})
		}
	}
}

// joinOnce lets the first join pass, which makes the runner of the
// environment, and fails each later one.
type joinOnce struct {
	failingMembers

	joined *atomic.Bool
}

func (j joinOnce) Join(
	ctx context.Context, in runner.Joining, fence namespace.Fence, audited runner.JoinAudit,
) (runner.Joined, error) {
	if j.joined.CompareAndSwap(false, true) {
		out, err := j.MemberStore.Join(ctx, in, fence, audited)
		if err != nil {
			return runner.Joined{}, fmt.Errorf("first join: %w", err)
		}

		return out, nil
	}

	return j.failingMembers.Join(ctx, in, fence, audited)
}

// TestNonceStoreRefusalIsAudited proves the entry of a store that cannot keep
// the nonce of a verified runner.
func TestNonceStoreRefusalIsAudited(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)

			var log *testAudit

			armed := new(atomic.Bool)
			armed.Store(true)

			s.server.URL = s.replica(func(cfg *runnerapi.Config) {
				cfg.Handoffs = failingNonceStore{SessionStore: cfg.Handoffs, armed: armed}
				log = newTestAudit()
				cfg.Audit = log
			})

			req := protocol.PollRequest{Wait: 0, AssignmentVersion: runner.AssignmentVersion}
			status, _ := s.runner.call(protocol.PathPoll, req)
			wantStatus(t, "poll", status, http.StatusInternalServerError)
			log.checkRefusal(t, requestRefusedAction, "runner-store", s.runner.id)
		})
	}
}

// TestPollRateWritesOneEntry proves that a poll above the rate keeps its own
// entry and writes no second entry that names a store fault.
func TestPollRateWritesOneEntry(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			req := protocol.PollRequest{Wait: 0, AssignmentVersion: runner.AssignmentVersion}

			status := 0
			for range 30 {
				if status, _ = s.runner.call(protocol.PathPoll, req); status == http.StatusTooManyRequests {
					break
				}
			}

			wantStatus(t, "poll above the rate", status, http.StatusTooManyRequests)

			if got := len(log.entriesOf(requestRefusedAction)); got != 0 {
				t.Errorf("entries of the route wrapper = %d, want 0", got)
			}

			if got := len(log.entriesOf("runner.poll.refused")); got != 1 {
				t.Errorf("entries of the rate = %d, want 1", got)
			}
		})
	}
}

// TestRotateRefusalIsAudited proves the entry of a rotation to a key that the
// server refuses.
func TestRotateRefusalIsAudited(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			pub, _ := newKeyPair(t)
			_, other := newKeyPair(t)
			next := runner.Key{Public: pub, CreatedAt: time.Time{}}

			status, _ := s.runner.call(protocol.PathRotate, protocol.RotateRequest{
				PublicKey: pub, NextProof: ed25519.Sign(other, runner.RotateChallenge(s.runner.id, next)),
			})
			wantStatus(t, "another signer", status, http.StatusUnauthorized)
			log.checkRefusal(t, "runner.rotate.refused", "new-key-proof", s.runner.id)

			status, _ = s.runner.call(protocol.PathRotate, protocol.RotateRequest{PublicKey: pub[:4], NextProof: nil})
			wantStatus(t, "short key", status, http.StatusBadRequest)
			log.checkRefusal(t, "runner.rotate.refused", "new-key", s.runner.id)
		})
	}
}

// TestOtherRunnersClaimIsAudited proves the entry of a runner that renews or
// releases the claim of another runner.
func TestOtherRunnersClaimIsAudited(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			other := s.newRunner("builder-2")

			if status, body := other.join(s.pool, s.joinToken(s.pool)); status != http.StatusOK {
				t.Fatalf("join = %d %s, want 200", status, body)
			}

			for suffix, action := range map[string]string{
				"renew": "runner.claim.renew.refused", "release": "runner.claim.release.refused",
			} {
				status, _ := other.call(opPath(s.work.Operation, suffix), nil)
				wantStatus(t, suffix, status, http.StatusConflict)
				log.checkRefusal(t, action, "wrong-runner", other.id)
			}
		})
	}
}

// TestRefusalStaysWhenTheAppendFails proves that an audit log that fails does
// not change the answer of a refusal.
func TestRefusalStaysWhenTheAppendFails(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			s.server.URL = s.replica(func(cfg *runnerapi.Config) { cfg.Audit = brokenServerAudit{newTestAudit()} })

			beat := protocol.Heartbeat{Claims: nil, Free: 0}
			status, _ := s.runner.raw(protocol.PathHeartbeat, beat, s.runner.release)
			wantStatus(t, "no proof", status, http.StatusUnauthorized)

			status, _ = s.newRunner("builder-3").join(s.pool, "dpj_"+strings.Repeat("a", 43))
			wantStatus(t, "unknown token", status, http.StatusNotFound)
		})
	}
}

func refusalHandler(t *testing.T, log *testAudit) *runnerapi.Handler {
	t.Helper()

	h, err := runnerapi.NewRefusalHandler(log)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return h
}

// TestClosedRequestWritesNoRefusal proves that a client that closes its request
// during a read of the store does not make an entry of a store fault. A store
// that reports a canceled call for an open request still makes one.
func TestClosedRequestWritesNoRefusal(t *testing.T) {
	t.Parallel()

	log := newTestAudit()
	h := refusalHandler(t, log)

	closed, cancel := context.WithCancel(t.Context())
	cancel()

	if err := runnerapi.RefuseStoreError(closed, h, context.Canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the error of the store", err)
	}

	if got := len(log.entriesOf(requestRefusedAction)) + len(log.entriesOf(joinRefusedAction)); got != 0 {
		t.Fatalf("entries of a closed request = %d, want 0", got)
	}

	if err := runnerapi.RefuseStoreError(t.Context(), h, context.Canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the error of the store", err)
	}
	log.checkRefusal(t, requestRefusedAction, "runner-store", "unverified-caller")
	log.checkRefusal(t, joinRefusedAction, "join-store", "unverified-runner")

	// A client that closes its request cannot hide a refusal that did occur.
	hidden := newTestAudit()
	if err := runnerapi.RefuseStoreError(closed, refusalHandler(t, hidden), runner.ErrInvalid); err == nil {
		t.Fatal("error = nil, want the error of the store")
	}
	hidden.checkRefusal(t, requestRefusedAction, "runner-store", "unverified-caller")
	hidden.checkRefusal(t, joinRefusedAction, "join-request", "unverified-runner")
}

var errStoreReached = errors.New("the store got the subject")

// downMembers is a store of the runners that fails each read.
type downMembers struct{ runner.MemberStore }

func (downMembers) Runner(context.Context, string) (runner.Runner, error) {
	return runner.Runner{}, errStoreReached
}

// TestHostileSubjectNeverReachesTheStore sends subjects that no runner ID can
// have. The answer is the one of an unknown runner, and the log reports no
// fault of the store.
//
// Removal test: remove the check of the subject from claimedRunner.
func TestHostileSubjectNeverReachesTheStore(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newSessionEnv(t, b), newTestAudit()
			s.server.URL = s.replica(func(cfg *runnerapi.Config) {
				cfg.Members, cfg.Audit = downMembers{cfg.Members}, log
			})

			for _, subject := range []string{
				"rn-\xff", "rn-'or'1", "rn-%00", "../rn-1", strings.Repeat("a", 129), s.runner.id + "\u202e",
			} {
				hostile := *s.runner
				hostile.id = subject
				status, _ := hostile.call(protocol.PathHeartbeat, protocol.Heartbeat{Claims: nil, Free: 0})
				wantStatus(t, "hostile subject", status, http.StatusUnauthorized)
			}

			log.checkRefusal(t, requestRefusedAction, "runner-unknown", "unverified-caller", "202e", "or'1")

			if got := len(log.withReason(requestRefusedAction, "runner-store")); got != 0 {
				t.Errorf("entries of a store fault = %d, want 0", got)
			}
		})
	}
}

// TestJoinRefusalsAreLimitedByClient proves that one client does not hide the
// refused join of another client.
//
// Removal test: change byClient in refuseJoin.
func TestJoinRefusalsAreLimitedByClient(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			act := actAs(t, s, clientAddrA)

			for _, addr := range []string{clientAddrA, clientAddrB} {
				act(addr)

				status, _ := s.newRunner("builder-9").join(s.pool, "dpj_"+strings.Repeat("a", 43))
				wantStatus(t, "unknown token", status, http.StatusNotFound)
			}

			if got := len(log.withReason(joinRefusedAction, "token-unknown")); got != 2 {
				t.Errorf("entries of two clients = %d, want 2", got)
			}
		})
	}
}

// TestRunnerRefusalsAreLimitedByRunner proves that one runner does not hide
// another runner with the same address.
//
// Removal test: change byClient in refuseRotate or refuseOtherClaim.
func TestRunnerRefusalsAreLimitedByRunner(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)

			for _, name := range []string{"builder-2", "builder-3"} {
				r := s.newRunner(name)
				status, _ := r.join(s.pool, s.joinToken(s.pool))
				wantStatus(t, "join", status, http.StatusOK)

				status, _ = r.call(protocol.PathRotate, protocol.RotateRequest{PublicKey: nil, NextProof: nil})
				wantStatus(t, "no key", status, http.StatusBadRequest)

				status, _ = r.call(opPath(s.work.Operation, "renew"), nil)
				wantStatus(t, "renew", status, http.StatusConflict)

				log.checkRefusal(t, "runner.rotate.refused", "new-key", r.id)
				log.checkRefusal(t, "runner.claim.renew.refused", "wrong-runner", r.id)
				log.clear()
			}
		})
	}
}

// TestEndedClaimIsNoRefusal proves that a renewal of a claim that ended writes
// no entry.
//
// Removal test: match ErrClaimLost in refuseOtherClaim.
func TestEndedClaimIsNoRefusal(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)

			status, _ := s.runner.call(opPath(s.work.Operation, "release"), nil)
			wantStatus(t, "release", status, http.StatusNoContent)

			status, _ = s.runner.call(opPath(s.work.Operation, "renew"), nil)
			wantStatus(t, "renew", status, http.StatusConflict)

			if got := len(log.entriesOf("runner.claim.renew.refused")); got != 0 {
				t.Errorf("entries of an ended claim = %d, want 0", got)
			}
		})
	}
}

// TestParseJoinChecksTheRelease sends a join with no release directly to the
// parse of the body, as if the check before it did not run.
func TestParseJoinChecksTheRelease(t *testing.T) {
	t.Parallel()

	log := newTestAudit()

	if err := runnerapi.ParseJoinWithoutRelease(t.Context(), refusalHandler(t, log)); err == nil {
		t.Fatal("a join with no release passes the parse")
	}

	log.checkRefusal(t, joinRefusedAction, "release", "unverified-runner")
}

// TestJoinOfAnotherInstallationIsAudited proves the entry of a join to a pool
// whose namespace another installation holds.
func TestJoinOfAnotherInstallationIsAudited(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			token := s.joinToken(s.pool)

			other, err := namespace.NewService(
				namespace.Config{Store: s.store.namespaces, Now: nil, Installation: "another-installation"},
			)
			if err != nil {
				t.Fatalf("namespace service: %v", err)
			}

			log := newTestAudit()
			s.server.URL = s.replica(func(cfg *runnerapi.Config) { cfg.Namespaces, cfg.Audit = other, log })

			if status, _ := s.newRunner("builder-3").join(s.pool, token); status < http.StatusBadRequest {
				t.Fatalf("join = %d, want a refusal", status)
			}

			log.checkRefusal(t, joinRefusedAction, "namespace-not-home", s.joinTokenID(token), token)
		})
	}
}
