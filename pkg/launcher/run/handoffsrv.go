package run

import (
	"bufio"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// The handoff socket of an operation. The helper serves it on a directory of
// the handoff volume, which the workload mounts read-only. The supervisor of
// the workload connects, sends the key of the claim on the first line and one
// request on the second line. The helper answers one line and closes the
// connection.
const (
	// SocketHandoff is the name of the handoff socket in its directory.
	SocketHandoff = "handoff.sock"
	// HandoffKeyBytes is the length of the key of a claim.
	HandoffKeyBytes = 32
	// MaxHandoffLine is the longest line that the helper reads from a peer,
	// the line feed included.
	MaxHandoffLine = 128
	// HandoffReadTimeout is the longest wait for the two lines of a peer.
	HandoffReadTimeout = 5 * time.Second
	// handoffLines is the number of lines that a peer sends: the key and the
	// request.
	handoffLines = 2
)

// The requests of the supervisor on the second line.
const (
	// HandoffCredentials asks for the credentials of the step that runs.
	HandoffCredentials = "credentials"
	// HandoffSandbox tells the helper that the secrets volume is not in
	// memory. The helper then makes no handoff and ends with
	// launcher.ExitSandbox.
	HandoffSandbox = "sandbox"
)

var (
	// errHandoffConfig reports a handoff server with no key, no peer check or
	// no step source.
	errHandoffConfig = errors.New("the handoff server is not configured")
	// ErrHandoffSandbox reports that the supervisor found a secrets volume
	// that is not in memory. The helper ends with launcher.ExitSandbox.
	ErrHandoffSandbox = fmt.Errorf("%w: the secrets volume of the workload is not in memory", launcher.ErrSandbox)
)

// handoffGrant is the answer for the step that runs: its credential files.
type handoffGrant struct {
	files []protocol.CredentialFile
}

// handoffConfig is the configuration of a handoff server.
type handoffConfig struct {
	// uid is the user ID of the workload: the only peer that gets an answer.
	uid uint32
	// key is the key of the claim, HandoffKeyBytes long.
	key []byte
	// deadline returns the end of a wait of the length it gets.
	deadline func(wait time.Duration) time.Time
	// peer returns the user ID of the peer of a connection.
	peer func(*net.UnixConn) (uint32, error)
	// step returns the grant of the step that runs. It returns false when no
	// step of the role tool runs: the helper then gives no credential.
	step func() (handoffGrant, bool)
}

// handoffServer answers the supervisor of the workload on the handoff socket.
// It serves one connection at a time, and counts each refusal under its
// reason. The step end carries the counts, and the server writes a denied
// audit entry.
type handoffServer struct {
	cfg handoffConfig

	mu      sync.Mutex
	counts  map[protocol.HelperDeniedReason]int64
	sandbox bool
}

// newHandoffServer checks cfg and returns a server. It refuses a key that is
// not HandoffKeyBytes long, and a configuration with no peer check, no
// deadline or no step source.
func newHandoffServer(cfg *handoffConfig) (*handoffServer, error) {
	switch {
	case len(cfg.key) != HandoffKeyBytes:
		return nil, fmt.Errorf("%w: the key is not %d bytes", errHandoffConfig, HandoffKeyBytes)
	case cfg.peer == nil || cfg.deadline == nil || cfg.step == nil:
		return nil, fmt.Errorf("%w: no peer check, deadline or step source", errHandoffConfig)
	}

	return &handoffServer{
		cfg: *cfg, mu: sync.Mutex{}, counts: map[protocol.HelperDeniedReason]int64{},
		sandbox: false,
	}, nil
}

// serve answers one connection and closes it. Each refusal gives no answer
// and adds 1 to the count of its reason.
func (s *handoffServer) serve(conn *net.UnixConn) {
	reason, answer := s.answer(conn)
	if reason != "" {
		s.deny(reason)
	}

	if answer != nil {
		if err := conn.SetWriteDeadline(s.cfg.deadline(HandoffReadTimeout)); err == nil {
			if _, err = conn.Write(answer); err != nil {
				s.deny(protocol.HelperDeniedRequest)
			}
		}
	}

	if err := conn.Close(); err != nil {
		s.deny(protocol.HelperDeniedRequest)
	}
}

// answer checks the peer, the key and the request of conn, in this order, and
// returns the reason of a refusal or the answer line.
func (s *handoffServer) answer(conn *net.UnixConn) (protocol.HelperDeniedReason, []byte) {
	uid, err := s.cfg.peer(conn)
	if err != nil {
		return protocol.HelperDeniedPeerCred, nil
	}

	if uid != s.cfg.uid {
		return protocol.HelperDeniedPeer, nil
	}

	if err = conn.SetReadDeadline(s.cfg.deadline(HandoffReadTimeout)); err != nil {
		return protocol.HelperDeniedDeadline, nil
	}

	r := bufio.NewReaderSize(io.LimitReader(conn, handoffLines*MaxHandoffLine), MaxHandoffLine)

	keyLine, reason := readHandoffLine(r)
	if reason != "" {
		return reason, nil
	}

	if !s.keyMatches(keyLine) {
		return protocol.HelperDeniedKey, nil
	}

	request, reason := readHandoffLine(r)
	if reason != "" {
		return reason, nil
	}

	return s.request(request)
}

// request answers the request line of a peer that passed the peer and key
// checks.
func (s *handoffServer) request(request string) (protocol.HelperDeniedReason, []byte) {
	switch request {
	case HandoffSandbox:
		s.mu.Lock()
		s.sandbox = true
		s.mu.Unlock()

		return "", nil
	case HandoffCredentials:
		s.mu.Lock()
		sandbox := s.sandbox
		s.mu.Unlock()

		// A secrets volume that is not in memory gets no credential, also
		// when a later peer asks.
		if sandbox {
			return protocol.HelperDeniedStep, nil
		}

		grant, ok := s.cfg.step()
		if !ok {
			return protocol.HelperDeniedStep, nil
		}

		line, err := json.Marshal(struct {
			Files []protocol.CredentialFile `json:"files"`
		}{Files: grant.files})
		if err != nil {
			return protocol.HelperDeniedRequest, nil
		}

		return "", append(line, '\n')
	default:
		return protocol.HelperDeniedRequest, nil
	}
}

// keyMatches compares the hex key of a line with the key of the claim in
// constant time.
func (s *handoffServer) keyMatches(line string) bool {
	got, err := hex.DecodeString(line)
	// Defense in depth: the constant-time compare below also refuses a key of
	// another length. This check stays so that a key that is a prefix of the
	// key of the claim never matches. It does not rely on the compare.
	if err != nil || len(got) != HandoffKeyBytes {
		return false
	}

	return subtle.ConstantTimeCompare(got, s.cfg.key) == 1
}

// readHandoffLine reads one line of at most MaxHandoffLine bytes, the line
// feed included, and returns it with no line feed. A longer line, a line with
// no line feed and a read error are refusals.
func readHandoffLine(r *bufio.Reader) (string, protocol.HelperDeniedReason) {
	line, err := r.ReadSlice('\n')

	var netErr net.Error

	switch {
	case errors.As(err, &netErr) && netErr.Timeout():
		return "", protocol.HelperDeniedDeadline
	case err != nil:
		return "", protocol.HelperDeniedRequest
	}

	return string(line[:len(line)-1]), ""
}

// deny adds 1 to the count of reason.
func (s *handoffServer) deny(reason protocol.HelperDeniedReason) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.counts[reason]++
}

// denials returns the counts above 0, in the order of the protocol.
func (s *handoffServer) denials() []protocol.HelperDenial {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []protocol.HelperDenial

	for _, r := range protocol.HelperDeniedReasons() {
		if n := s.counts[r]; n > 0 {
			out = append(out, protocol.HelperDenial{Reason: r, Count: min(n, protocol.MaxHelperDenialCount)})
		}
	}

	return out
}

// result returns ErrHandoffSandbox when the supervisor reported a secrets
// volume that is not in memory. The helper then makes no handoff and ends
// with launcher.ExitSandbox.
func (s *handoffServer) result() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.sandbox {
		return ErrHandoffSandbox
	}

	return nil
}
