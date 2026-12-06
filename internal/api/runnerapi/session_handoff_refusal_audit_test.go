package runnerapi_test

import (
	"bytes"
	"crypto/ed25519"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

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
	}
}

// sendHandoffRaw sends raw as the body of a session exchange, with a valid
// release header and the proof header proof when it is not empty.
func (s *sessionEnv) sendHandoffRaw(raw []byte, proof string) (int, []byte) {
	s.t.Helper()

	req, err := http.NewRequestWithContext(s.t.Context(), http.MethodPost, s.server.URL+protocol.PathSession,
		bytes.NewReader(raw))
	if err != nil {
		s.t.Fatalf("request: %v", err)
	}

	req.Header.Set(protocol.HeaderRelease, "0.4.0")

	if proof != "" {
		req.Header.Set(protocol.HeaderProof, proof)
	}

	return s.send(req)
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
			name: "body too large", reason: "body", status: http.StatusBadRequest,
			send: func(s *sessionEnv, _ exchange) (int, []byte) {
				return s.sendHandoffRaw(bytes.Repeat([]byte("x"), protocol.MaxBody+1), "")
			},
		},
		{
			name: "body that does not decode", reason: "body-decode", status: http.StatusBadRequest,
			send: func(s *sessionEnv, _ exchange) (int, []byte) {
				return s.sendHandoffRaw([]byte("{not json"), "")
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

				return s.sendHandoffRaw(encodeBody(s.t, req), "")
			},
		},
		{
			name: "launcher release that does not parse", reason: "launcher-release", status: http.StatusBadRequest,
			send: func(s *sessionEnv, x exchange) (int, []byte) {
				req := handoffBody(x)
				req.Release = "not-a-release"

				return s.sendHandoffRaw(encodeBody(s.t, req), "")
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
				return s.sendHandoffRaw(encodeBody(s.t, handoffBody(x)), "")
			},
		},
		{
			name: "proof header that does not parse", reason: "proof-header", status: http.StatusUnauthorized,
			send: func(s *sessionEnv, x exchange) (int, []byte) {
				return s.sendHandoffRaw(encodeBody(s.t, handoffBody(x)), "v1 garbage")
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
			// The first exchange is valid and uses the nonce. The same proof sent
			// again is the replay.
			name: "replayed nonce", reason: "nonce-replay", status: http.StatusUnauthorized,
			send: func(s *sessionEnv, x exchange) (int, []byte) {
				if status, body := s.sendExchange(x); status != http.StatusOK {
					s.t.Fatalf("first exchange = %d %s, want 200", status, body)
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

				s, log := newAuditedSessionEnv(t, b, nil)
				x := s.newExchange(s.runner.handoff(s.work.Operation))

				status, body := tc.send(s, x)
				if status != tc.status {
					t.Fatalf("answer = %d %s, want %d", status, body, tc.status)
				}

				requireHandoffRefusal(t, log, tc.reason, &x)
			})
		}
	}
}

// requireHandoffRefusal checks that log holds exactly one denial of the session
// exchange, with the reason, and that it holds no secret of the exchange x.
func requireHandoffRefusal(t *testing.T, log *testAudit, reason string, x *exchange) {
	t.Helper()

	entries := log.entriesOf(sessionRefusedAction)
	if len(entries) != 1 {
		t.Fatalf("%s entries = %+v, want exactly 1 with the reason %s", sessionRefusedAction, entries, reason)
	}

	e := &entries[0]
	want := "session check refused: reason " + reason + " on POST " + protocol.PathSession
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
