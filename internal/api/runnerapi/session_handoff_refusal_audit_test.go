package runnerapi_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errUnreadable is the error of a request body that cannot be read.
var errUnreadable = errors.New("the connection broke")

// everyRefusalLimiter returns a limiter that writes the entry of each refusal:
// its window ends at once. A test with it sees a second audit call for one
// refusal as a second entry, which the default window would hold back.
func everyRefusalLimiter() *denylimit.Limiter {
	return denylimit.New(denylimit.Config{
		Window: time.Nanosecond, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: nil,
	})
}

// handoffRefusalCase is one refusal of the session exchange before the store
// call. send turns the valid exchange x into the refused request and returns
// its answer.
type handoffRefusalCase struct {
	name   string
	reason string
	status int
	send   func(s *sessionEnv, x exchange) (int, []byte)
}

// handoffBody returns the body of the exchange x, with the signature of the
// session challenge by the key of x.
func handoffBody(x exchange) protocol.SessionRequest {
	challenge := runner.SessionChallenge(serverURL, x.token, runner.Key{Public: x.pub, CreatedAt: time.Time{}})

	return protocol.SessionRequest{
		HandoffToken: x.token, PublicKey: x.pub, Release: x.release, Proof: ed25519.Sign(x.priv, challenge),
		StepUser: nil,
	}
}

// validHandoffHeaders returns the headers of a session exchange that pass the
// release check, with the proof header proof when it is not empty.
func validHandoffHeaders(proof string) http.Header {
	h := http.Header{}
	h.Set(protocol.HeaderRelease, "0.4.0")

	if proof != "" {
		h.Set(protocol.HeaderProof, proof)
	}

	return h
}

// sendHandoffBody sends body as the body of a session exchange to path, with
// the headers hdr and no other.
func (s *sessionEnv) sendHandoffBody(path string, body io.Reader, hdr http.Header) (int, []byte) {
	s.t.Helper()

	req, err := http.NewRequestWithContext(s.t.Context(), http.MethodPost, s.server.URL+path, body)
	if err != nil {
		s.t.Fatalf("request: %v", err)
	}

	maps.Copy(req.Header, hdr)

	return s.send(req)
}

// sendHandoffRaw sends raw as the body of a session exchange, with the headers
// hdr.
func (s *sessionEnv) sendHandoffRaw(raw []byte, hdr http.Header) (int, []byte) {
	s.t.Helper()

	return s.sendHandoffBody(protocol.PathSession, bytes.NewReader(raw), hdr)
}

// viaExchange returns a send function that changes the exchange and sends it
// with a valid proof.
func viaExchange(change func(s *sessionEnv, x *exchange)) func(s *sessionEnv, x exchange) (int, []byte) {
	return func(s *sessionEnv, x exchange) (int, []byte) {
		change(s, &x)

		return s.sendExchange(x)
	}
}

func handoffRefusalCases() []handoffRefusalCase {
	return []handoffRefusalCase{
		{
			name: "release header outside the skew", reason: "release", status: http.StatusUpgradeRequired,
			send: viaExchange(func(_ *sessionEnv, x *exchange) { x.release = "9.9.9" }),
		},
		{
			name: "release header missing", reason: "release", status: http.StatusBadRequest,
			send: func(s *sessionEnv, x exchange) (int, []byte) {
				return s.sendHandoffRaw(encodeBody(s.t, handoffBody(x)), http.Header{})
			},
		},
		{
			name: "release header that does not parse", reason: "release", status: http.StatusBadRequest,
			send: func(s *sessionEnv, x exchange) (int, []byte) {
				hdr := http.Header{}
				hdr.Set(protocol.HeaderRelease, "not-a-release")

				return s.sendHandoffRaw(encodeBody(s.t, handoffBody(x)), hdr)
			},
		},
		{
			name: "body that cannot be read", reason: "body", status: http.StatusBadRequest,
			send: func(s *sessionEnv, _ exchange) (int, []byte) {
				// An HTTP client does not send a body that fails to read, so the test
				// calls the handler with such a request.
				req := httptest.NewRequestWithContext(s.t.Context(), http.MethodPost, protocol.PathSession,
					iotest.ErrReader(errUnreadable))
				maps.Copy(req.Header, validHandoffHeaders(""))

				rec := httptest.NewRecorder()
				s.handler.ServeHTTP(rec, req)

				return rec.Code, rec.Body.Bytes()
			},
		},
		{
			name: "body too large", reason: "body", status: http.StatusBadRequest,
			send: func(s *sessionEnv, _ exchange) (int, []byte) {
				return s.sendHandoffRaw(bytes.Repeat([]byte("x"), protocol.MaxBody+1), validHandoffHeaders(""))
			},
		},
		{
			name: "body that does not decode", reason: "body-decode", status: http.StatusBadRequest,
			send: func(s *sessionEnv, _ exchange) (int, []byte) {
				return s.sendHandoffRaw([]byte("{not json"), validHandoffHeaders(""))
			},
		},
		{
			name: "token that is not a handoff token", reason: "token-form", status: http.StatusBadRequest,
			send: viaExchange(func(_ *sessionEnv, x *exchange) { x.token = "dpj_" + strings.Repeat("a", 64) }),
		},
		{
			name: "token that is too long", reason: "token-form", status: http.StatusBadRequest,
			send: viaExchange(func(_ *sessionEnv, x *exchange) {
				x.token = runner.HandoffTokenPrefix + strings.Repeat("a", 200)
			}),
		},
		{
			name: "key that is not an Ed25519 key", reason: "key", status: http.StatusBadRequest,
			send: viaExchange(func(_ *sessionEnv, x *exchange) { x.pub = []byte("short") }),
		},
		{
			name: "launcher release outside the skew", reason: "launcher-release", status: http.StatusUpgradeRequired,
			send: func(s *sessionEnv, x exchange) (int, []byte) {
				req := handoffBody(x)
				req.Release = "9.9.9"

				return s.sendHandoffRaw(encodeBody(s.t, req), validHandoffHeaders(""))
			},
		},
		{
			name: "launcher release that does not parse", reason: "launcher-release", status: http.StatusBadRequest,
			send: func(s *sessionEnv, x exchange) (int, []byte) {
				req := handoffBody(x)
				req.Release = "not-a-release"

				return s.sendHandoffRaw(encodeBody(s.t, req), validHandoffHeaders(""))
			},
		},
		{
			name: "challenge signed by another key", reason: "challenge", status: http.StatusUnauthorized,
			send: viaExchange(func(s *sessionEnv, x *exchange) { _, x.priv = newKeyPair(s.t) }),
		},
		{
			name: "challenge for another handoff token", reason: "challenge", status: http.StatusUnauthorized,
			send: viaExchange(func(_ *sessionEnv, x *exchange) { x.challenge = "dph_other" }),
		},
		{
			name: "no proof header", reason: "proof-header", status: http.StatusUnauthorized,
			send: func(s *sessionEnv, x exchange) (int, []byte) {
				return s.sendHandoffRaw(encodeBody(s.t, handoffBody(x)), validHandoffHeaders(""))
			},
		},
		{
			name: "proof header that does not parse", reason: "proof-header", status: http.StatusUnauthorized,
			send: func(s *sessionEnv, x exchange) (int, []byte) {
				return s.sendHandoffRaw(encodeBody(s.t, handoffBody(x)), validHandoffHeaders("v1 garbage"))
			},
		},
		{
			name: "proof signed by another key", reason: "proof-key", status: http.StatusUnauthorized,
			send: viaExchange(func(s *sessionEnv, x *exchange) { _, x.signer = newKeyPair(s.t) }),
		},
		{
			name: "proof of another subject", reason: "proof-key", status: http.StatusUnauthorized,
			send: viaExchange(func(_ *sessionEnv, x *exchange) { x.subject = sha256Hex("another token") }),
		},
		{
			name: "proof from two minutes ago", reason: "proof-key", status: http.StatusUnauthorized,
			send: viaExchange(func(s *sessionEnv, x *exchange) { x.at = s.clock.now().Add(-2 * time.Minute) }),
		},
		{
			// The first exchange keeps the nonce and is refused for its step user,
			// so the handoff token stays live. The same proof sent again is the
			// replay. A replay after a session opened answers token-used: the
			// check of the token comes before the nonce.
			name: "replayed nonce", reason: "nonce-replay", status: http.StatusUnauthorized,
			send: func(s *sessionEnv, x exchange) (int, []byte) {
				x.stepUser = json.RawMessage(`"not a step user"`)

				if status, body := s.sendExchange(x); status != http.StatusBadRequest {
					s.t.Fatalf("first exchange = %d %s, want 400", status, body)
				}

				return s.sendExchange(x)
			},
		},
	}
}

// TestHandoffRefusalIsRecorded proves that each refusal of a session exchange
// before the store call writes one denial entry, with its own reason, in the
// installation scope. The entry never holds the token, its hash, the key or the
// text of an error.
func TestHandoffRefusalIsRecorded(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		for _, tc := range handoffRefusalCases() {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				s, log := newAuditedSessionEnv(t, b, everyRefusalLimiter())
				x := s.newExchange(s.runner.handoff(s.work.Operation))

				status, body := tc.send(s, x)
				if status != tc.status {
					t.Fatalf("answer = %d %s, want %d", status, body, tc.status)
				}

				requireHandoffRefusal(t, log, tc.reason, protocol.PathSession, &x)
			})
		}
	}
}

// requireHandoffRefusal checks that log holds exactly one denial of the session
// exchange, with the reason, and that it holds no secret of the exchange x.
func requireHandoffRefusal(t *testing.T, log *testAudit, reason, route string, x *exchange) {
	t.Helper()

	// A case may send an earlier request that has its own refusal: the check
	// counts the entries with this reason only.
	want := "session check refused: reason " + reason + " on POST " + route

	var entries []audit.Entry

	all := log.entriesOf(sessionRefusedAction)
	for i := range all {
		if all[i].Reason == want {
			entries = append(entries, all[i])
		}
	}

	if len(entries) != 1 {
		t.Fatalf("%s entries = %+v, want exactly 1 with the reason %s", sessionRefusedAction, entries, reason)
	}

	e := &entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Reason != want {
		t.Fatalf("entry = %+v, want a denial with the reason %q", *e, want)
	}

	if e.Subject != "unverified-launcher" || e.Namespace != audit.ServerScope {
		t.Fatalf("entry = %+v, want the unverified subject in the installation scope", *e)
	}

	text := fmt.Sprintf("%+v", *e)

	for _, secret := range []string{x.token, sha256Hex(x.token), string(x.pub), fmt.Sprintf("%x", x.pub)} {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("entry holds a secret of the exchange: %s", text)
		}
	}
}

// TestHandoffExchangeWritesNoRefusal is the control of the table: a valid
// exchange writes no refusal entry.
func TestHandoffExchangeWritesNoRefusal(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			x := s.newExchange(s.runner.handoff(s.work.Operation))

			if status, body := s.sendExchange(x); status != http.StatusOK {
				t.Fatalf("exchange = %d %s, want 200", status, body)
			}

			if entries := log.entriesOf(sessionRefusedAction); len(entries) != 0 {
				t.Fatalf("a valid exchange wrote refusal entries: %+v", entries)
			}
		})
	}
}

// failingNonceStore is a session store whose nonce write fails with an error
// that is not a replay: a store that cannot write.
type failingNonceStore struct {
	runner.SessionStore

	// armed is set when the test sends the exchange: the other requests of the
	// test keep nonces too.
	armed *atomic.Bool
}

func (f failingNonceStore) UseNonce(
	ctx context.Context, subject, nonce string, expires, now time.Time,
) error {
	if f.armed.Load() {
		return errUnreadable
	}

	if err := f.SessionStore.UseNonce(ctx, subject, nonce, expires, now); err != nil {
		return fmt.Errorf("use nonce: %w", err)
	}

	return nil
}

// TestHandoffStoreFailureIsRecorded sends a valid exchange to a server whose
// store cannot keep the nonce. The refusal is a failure of the server, and its
// entry has the reason session-store, not nonce-replay. The nonce write is the
// last check, so no proof that passed the earlier checks is lost silently.
func TestHandoffStoreFailureIsRecorded(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			var armed atomic.Bool

			s, log := newAuditedSessionEnvWith(t, b, func(cfg *runnerapi.Config) {
				cfg.Handoffs = failingNonceStore{SessionStore: cfg.Handoffs, armed: &armed}
				cfg.DenialLimiter = everyRefusalLimiter()
			})
			x := s.newExchange(s.runner.handoff(s.work.Operation))

			armed.Store(true)

			if status, body := s.sendExchange(x); status < http.StatusInternalServerError {
				t.Fatalf("exchange = %d %s, want a server error", status, body)
			}

			requireHandoffRefusal(t, log, "session-store", protocol.PathSession, &x)
		})
	}
}

// TestProxyHandoffRefusalIsRecorded sends a refused exchange to the proxy
// session route. It shares checkHandoff with the launcher route, so a refusal
// there writes the same entry with the same reason.
func TestProxyHandoffRefusalIsRecorded(t *testing.T) {
	t.Parallel()

	p := newProxyEnv(t)

	x := p.newExchange(runner.HandoffTokenPrefix + strings.Repeat("a", 64))
	x.pub = []byte("short")

	if status, body := p.proxyExchange(x); status != http.StatusBadRequest {
		t.Fatalf("proxy exchange with a bad key = %d %s, want 400", status, body)
	}

	requireHandoffRefusal(t, p.audit, "key", protocol.PathProxySession, &x)
}

// CheckHandoffToken passes the check to the wrapped store.
func (f failingNonceStore) CheckHandoffToken(
	ctx context.Context,
	sum string,
	kind runner.SessionKind,
	now time.Time,
) error {
	return forwardHandoffCheck(ctx, f.SessionStore, sum, kind, now)
}
