package run

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/helper"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errHelperConfig reports a helper server that has no token or no server URL.
var errHelperConfig = errors.New("the helper server is not configured")

// helperReasons returns the denial reasons in the order of the enum of the
// protocol. The step end lists them in this order.
func helperReasons() []protocol.HelperDeniedReason {
	return []protocol.HelperDeniedReason{
		protocol.HelperDeniedPeer,
		protocol.HelperDeniedPeerCred,
		protocol.HelperDeniedRequest,
		protocol.HelperDeniedLimit,
		protocol.HelperDeniedDeadline,
	}
}

// helperConfig is the configuration of a helper server.
type helperConfig struct {
	// uid is the user ID of the step user: the only peer that gets an answer.
	uid uint32
	// server is the URL of the server; its host gets the token.
	server *url.URL
	// token is the job token of the step.
	token string
	// timeout is the longest wait for a full request line, and for a write.
	timeout time.Duration
	// deadline returns the end of a wait of the length it gets. The server
	// calls it with timeout. A test replaces it, so that no test waits for
	// the clock.
	deadline func(wait time.Duration) time.Time
	// peer returns the user ID of the peer of a connection.
	peer func(*net.UnixConn) (uint32, error)
	// git is the git credential of the step. The zero value is no credential.
	git gitCredential
	// now reads the clock for the expiry of the git credential. A test
	// replaces it, so that no test reads the clock.
	now func() time.Time
}

// gitCredential is the git credential of one step: the token of the forge
// connection of the job, for one repository on one host. The zero value is no credential.
type gitCredential struct {
	// host is the one host that gets the token, with its port when the git
	// address has one.
	host string
	// repository is the one repository on host that gets the token.
	repository string
	username   string
	token      string
	// expires is the time after which the helper server gives no token.
	expires time.Time
	// hidden are the run variables of the job, or nil. No record of a refused request
	// holds one of their texts.
	hidden *launcher.RunVariables
}

// held reports whether g is a credential.
func (g gitCredential) held() bool {
	return g.token != ""
}

// helperServer answers the helpers of a tool step on the socket helper.sock.
// It holds the job token in memory, and it answers one request per
// connection. It counts each refused connection under its reason.
type helperServer struct {
	listener *net.UnixListener
	uid      uint32
	server   *url.URL
	token    string
	timeout  time.Duration
	deadline func(wait time.Duration) time.Time
	peer     func(*net.UnixConn) (uint32, error)
	git      gitCredential
	now      func() time.Time

	// slots holds one value for each open connection: at most
	// launcher.MaxHelperConns connections are served at once.
	slots chan struct{}
	// wg counts the connections in flight.
	wg sync.WaitGroup
	// done is closed when the accept loop ends.
	done chan struct{}

	stopOnce sync.Once
	stopErr  error

	mu     sync.Mutex
	counts map[protocol.HelperDeniedReason]int64
	// refusals are the refused git requests, at most protocol.MaxGitRefusals
	// entries.
	refusals []protocol.GitRefusal
}

// startHelper starts the helper server on listener for the step user id. It
// answers the requests with token for the host of server. It refuses an empty
// token, and it closes listener then. It answers the git requests with git,
// for the host of git only; the zero value of git gives no git credential.
func startHelper(
	listener *net.UnixListener, id stepIdentity, server *url.URL, token string, git gitCredential,
) (*helperServer, error) {
	return startHelperWith(listener, helperConfig{
		uid:     id.owner().UID,
		server:  server,
		token:   token,
		timeout: launcher.HelperReadTimeout,
		deadline: func(wait time.Duration) time.Time {
			return time.Now().Add(wait)
		},
		peer: peerUID,
		git:  git,
		now:  time.Now,
	})
}

// startHelperWith starts the helper server on listener with cfg. A refused
// configuration closes listener and returns an error.
func startHelperWith(listener *net.UnixListener, cfg helperConfig) (*helperServer, error) {
	if err := checkHelperConfig(listener, cfg); err != nil {
		// Fail closed: the listener serves no connection after a refusal.
		if listener != nil {
			if cerr := stopListener(listener); cerr != nil {
				return nil, errors.Join(err, fmt.Errorf("close the listener: %w", cerr))
			}
		}

		return nil, err
	}

	s := &helperServer{
		listener: listener,
		uid:      cfg.uid,
		server:   cfg.server,
		token:    cfg.token,
		timeout:  cfg.timeout,
		deadline: cfg.deadline,
		peer:     cfg.peer,
		git:      cfg.git,
		now:      cfg.now,
		slots:    make(chan struct{}, launcher.MaxHelperConns),
		wg:       sync.WaitGroup{},
		done:     make(chan struct{}),
		stopOnce: sync.Once{},
		stopErr:  nil,
		mu:       sync.Mutex{},
		counts:   make(map[protocol.HelperDeniedReason]int64),
		refusals: nil,
	}

	go s.acceptLoop()

	return s, nil
}

// checkHelperTarget refuses an empty token and a server URL with no host.
// startStepHelper calls it before the bind, so that a refusal makes no socket.
func checkHelperTarget(server *url.URL, token string) error {
	switch {
	case token == "":
		return fmt.Errorf("%w: the token is empty", errHelperConfig)
	case server == nil || server.Host == "":
		return fmt.Errorf("%w: the server URL has no host", errHelperConfig)
	default:
		return nil
	}
}

// checkHelperConfig refuses a configuration that the server cannot use.
func checkHelperConfig(listener *net.UnixListener, cfg helperConfig) error {
	if listener == nil {
		return fmt.Errorf("%w: no listener", errHelperConfig)
	}

	// Defense in depth: startStepHelper checks the token and the server before
	// the bind too; this check stays so that a new caller cannot skip it.
	if err := checkHelperTarget(cfg.server, cfg.token); err != nil {
		return err
	}

	switch {
	case cfg.peer == nil:
		return fmt.Errorf("%w: no peer check", errHelperConfig)
	case cfg.deadline == nil:
		return fmt.Errorf("%w: no deadline function", errHelperConfig)
	case cfg.now == nil:
		// Fail closed: without a clock the server cannot tell that the git
		// credential expired.
		return fmt.Errorf("%w: no clock", errHelperConfig)
	case cfg.timeout <= 0:
		return fmt.Errorf("%w: the timeout is not positive", errHelperConfig)
	default:
		return nil
	}
}

// stopListener refuses each new connection to l, then closes l. A close alone
// is not sufficient: a child process between its fork and its exec holds a
// copy of each descriptor of the launcher, and the socket accepts connections
// until the last copy closes. The shutdown acts on the socket, so it refuses a
// connection at once, for each copy.
func stopListener(l *net.UnixListener) error {
	serr := shutdownListener(l)
	if cerr := l.Close(); cerr != nil {
		return errors.Join(serr, fmt.Errorf("close the listener: %w", cerr))
	}

	return serr
}

// Close stops the listener and waits for each connection. It returns the
// denials, and the error of the close of the listener. A second call returns
// the same result.
func (s *helperServer) Close() ([]protocol.HelperDenial, error) {
	s.stopOnce.Do(func() {
		if err := stopListener(s.listener); err != nil {
			s.stopErr = fmt.Errorf("close the helper listener: %w", err)
		}

		<-s.done
		s.wg.Wait()
	})

	return s.denials(), s.stopErr
}

// acceptLoop accepts the connections until the listener closes. A connection
// above launcher.MaxHelperConns is closed with no bytes and counted.
func (s *helperServer) acceptLoop() {
	defer close(s.done)

	for {
		// An accept error ends the loop: the listener is closed, or it failed.
		// Either way no later connection is served, and the helper calls of the
		// step fail closed with no answer.
		conn, err := s.listener.AcceptUnix()
		if err != nil {
			return
		}

		select {
		case s.slots <- struct{}{}:
			s.wg.Add(1)

			go s.serveAndRelease(conn)
		default:
			s.deny(protocol.HelperDeniedLimit)
			closeConn(conn)
		}
	}
}

// serveAndRelease serves conn and then frees its slot.
func (s *helperServer) serveAndRelease(conn *net.UnixConn) {
	defer s.wg.Done()
	defer func() { <-s.slots }()

	s.serve(conn)
}

// serve answers one connection. The peer is checked before any read. Each
// refusal closes the connection with no bytes and counts one denial.
func (s *helperServer) serve(conn *net.UnixConn) {
	defer closeConn(conn)

	uid, err := s.peer(conn)
	if err != nil {
		s.deny(protocol.HelperDeniedPeerCred)

		return
	}

	// Defense in depth: the mode 0700 of the step directory and the mode 0600
	// of the node also refuse another user. This check stays so that a socket
	// reached another way is still refused.
	if uid != s.uid {
		s.deny(protocol.HelperDeniedPeer)

		return
	}

	line, err := s.readLine(conn)
	if err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			s.deny(protocol.HelperDeniedDeadline)
		} else {
			s.deny(protocol.HelperDeniedRequest)
		}

		return
	}

	req, err := parseRequest(line)
	if err != nil {
		s.deny(protocol.HelperDeniedRequest)

		return
	}

	answer, err := s.answer(req)
	if err != nil {
		s.deny(protocol.HelperDeniedRequest)

		return
	}

	if err := conn.SetWriteDeadline(s.deadline(s.timeout)); err != nil {
		s.deny(protocol.HelperDeniedRequest)

		return
	}

	if _, err := conn.Write(answer); err != nil {
		s.deny(protocol.HelperDeniedRequest)
	}
}

// readLine reads one request line of at most launcher.MaxHelperRequest bytes,
// with its newline, before the read deadline. A longer line returns
// bufio.ErrBufferFull.
func (s *helperServer) readLine(conn net.Conn) ([]byte, error) {
	if err := conn.SetReadDeadline(s.deadline(s.timeout)); err != nil {
		return nil, fmt.Errorf("set the read deadline: %w", err)
	}

	// The buffer holds the longest request line. A reader of one byte more
	// would read past the line.
	r := bufio.NewReaderSize(conn, launcher.MaxHelperRequest)

	line, err := r.ReadSlice('\n')
	if err != nil {
		return nil, fmt.Errorf("read the request line: %w", err)
	}

	return line, nil
}

// parseRequest checks one request line: UTF-8, one JSON object with no
// unknown field, a kind of the allowlist, a host name, and a path only where
// the kind has one. gitAnswer checks the path itself, so that a refused path
// gets its own reason.
func parseRequest(line []byte) (helper.Request, error) {
	var none helper.Request

	// Defense in depth: the JSON decoder replaces invalid UTF-8 with no error.
	// This check stays so that such a host is refused.
	if !utf8.Valid(line) {
		return none, fmt.Errorf("%w: the line is not UTF-8", launcher.ErrHelperRequest)
	}

	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()

	var req helper.Request
	if err := dec.Decode(&req); err != nil {
		return none, fmt.Errorf("%w: decode the line: %w", launcher.ErrHelperRequest, err)
	}

	// Only the end of the line may follow the one value.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return none, fmt.Errorf("%w: the line holds more than one value", launcher.ErrHelperRequest)
	}

	switch req.Kind {
	case helper.KindOpenTofu, helper.KindGit:
	default:
		return none, fmt.Errorf("%w: the kind is not allowed", launcher.ErrHelperRequest)
	}

	// Defense in depth: the client checks the host too. This check stays so
	// that a caller that sends a raw line cannot pass a host with a space, an
	// @ or a control character.
	if !helper.ValidHost(req.Host) {
		return none, fmt.Errorf("%w: the host is not a host name", launcher.ErrHelperRequest)
	}

	// Only a git request has a path, and a path that is not valid stays in the
	// helper program.
	if (req.Path != "" || req.PathInvalid) && (req.Kind != helper.KindGit || req.Path != "" && req.PathInvalid) {
		return none, fmt.Errorf("%w: the path is not allowed", launcher.ErrHelperRequest)
	}

	return req, nil
}

// answer returns the line that answers req. The OpenTofu kind gets the job
// token, and only for the host of the server. The git kind gets the git
// credential of the step, and only for the host and the repository of that
// credential. Every other request gets no credential.
func (s *helperServer) answer(req helper.Request) ([]byte, error) {
	switch req.Kind {
	case helper.KindOpenTofu:
		return launcher.OpenTofuAnswer(req.Host, s.server.String(), s.token)
	case helper.KindGit:
		return s.gitAnswer(&req)
	default:
		return []byte(noCredential), nil
	}
}

// noCredential is the answer line that holds no credential.
const noCredential = "{}\n"

// gitAnswer returns the line that answers the git request req. It holds the
// git credential only when the server has one, the host is the host of the
// credential, the path names the repository of the credential, and the
// credential did not expire. A request for the host with another path, or with
// no path, is refused and kept for the end of the step. The host comparison takes
// the full host with its port and ignores only the case of ASCII letters: a
// subdomain, a parent domain, another port or a trailing dot is another host.
// The job token never goes to git.
func (s *helperServer) gitAnswer(req *helper.Request) ([]byte, error) {
	if !s.git.held() {
		return []byte(noCredential), nil
	}

	if !strings.EqualFold(req.Host, s.git.host) {
		return []byte(noCredential), nil
	}

	// Defense in depth: the token of the server reads one repository, so the
	// Git host refuses another one too. This check stays so that a token with a
	// wider scope never leaves the launcher for another repository, and so that
	// the refusal has a record. It comes before the expiry check, so that an
	// expired credential does not hide a refusal.
	if reason, repo := s.gitRefusal(req); reason != "" {
		s.refuseGit(reason, repo)

		return encodeAnswer(helper.Answer{Token: "", Username: "", Refused: reason})
	}

	// Defense in depth: the server gives a token that the Git host refuses
	// after its expiry, and the launcher drops an expired credential before the
	// step starts. This check stays so that a long step never gets a token
	// after its expiry.
	if !s.now().Before(s.git.expires) {
		return []byte(noCredential), nil
	}

	return encodeAnswer(helper.Answer{Token: s.git.token, Username: s.git.username, Refused: ""})
}

// encodeAnswer returns the line of a git answer.
func encodeAnswer(a helper.Answer) ([]byte, error) {
	line, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("encode the git answer: %w", err)
	}

	return append(line, '\n'), nil
}

// gitRefusal returns why the path of req gets no git credential, or an empty
// reason for the repository of the credential. The second result is the
// repository of a request for another repository.
func (s *helperServer) gitRefusal(req *helper.Request) (protocol.GitRefusedReason, string) {
	if req.PathInvalid {
		return protocol.GitRefusedPath, ""
	}

	if req.Path == "" {
		return protocol.GitRefusedNoPath, ""
	}

	// Defense in depth: the helper program checks the path too. This check
	// stays so that a process that writes to the socket itself cannot put
	// another text in the record of the refusal.
	repo, ok := helper.RepositoryOf(req.Path)
	if !ok {
		return protocol.GitRefusedPath, ""
	}

	if helper.SameRepository(repo, s.git.repository) {
		return "", ""
	}

	// A step can put a token or a run variable in the path. The record of the
	// refusal goes to the audit log, so it never holds one. The check reads the
	// whole path, because repo has no suffix such as .git.
	if holdsToken(req.Path, s.token) || holdsToken(req.Path, s.git.token) ||
		holdsVariable(req.Path, s.git.hidden) {
		return protocol.GitRefusedPath, ""
	}

	return protocol.GitRefusedRepository, repo
}

// holdsToken reports whether text holds token, in any letter case.
func holdsToken(text, token string) bool {
	return token != "" && strings.Contains(strings.ToLower(text), strings.ToLower(token))
}

// holdsVariable reports whether text holds a text of vars, in any letter case. Vars is
// nil for a job with no run variables.
func holdsVariable(text string, vars *launcher.RunVariables) bool {
	return vars != nil && slices.ContainsFunc(vars.Texts(), func(v string) bool { return holdsToken(text, v) })
}

// refuseGit keeps one refused git request for the end of the step. A request
// with the reason and the repository of an earlier one adds to its count. The
// last entry counts each refusal that has no room, so that a step cannot fill
// the audit log and no refusal is lost.
func (s *helperServer) refuseGit(reason protocol.GitRefusedReason, repo string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if countGitRefusal(s.refusals, reason, repo) {
		return
	}

	if len(s.refusals) >= protocol.MaxGitRefusals-1 {
		reason, repo = protocol.GitRefusedMore, ""

		if countGitRefusal(s.refusals, reason, repo) {
			return
		}
	}

	s.refusals = append(s.refusals, protocol.GitRefusal{Reason: reason, Repository: repo, Count: 1})
}

// countGitRefusal adds one to the entry of list with reason and repo. It
// returns false when list has no such entry. A count stops at
// protocol.MaxGitRefusalCount.
func countGitRefusal(list []protocol.GitRefusal, reason protocol.GitRefusedReason, repo string) bool {
	for i := range list {
		if list[i].Reason != reason || !strings.EqualFold(list[i].Repository, repo) {
			continue
		}

		if list[i].Count < protocol.MaxGitRefusalCount {
			list[i].Count++
		}

		return true
	}

	return false
}

// gitRefusals returns the refused git requests, in the order of the first
// request of each.
func (s *helperServer) gitRefusals() []protocol.GitRefusal {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.refusals)
}

// deny counts one denial under reason. A count stops at
// protocol.MaxHelperDenialCount.
func (s *helperServer) deny(reason protocol.HelperDeniedReason) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.counts[reason] < protocol.MaxHelperDenialCount {
		s.counts[reason]++
	}
}

// denials returns each reason with a count above 0, in the order of the enum.
func (s *helperServer) denials() []protocol.HelperDenial {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []protocol.HelperDenial

	for _, r := range helperReasons() {
		if n := s.counts[r]; n > 0 {
			out = append(out, protocol.HelperDenial{Reason: r, Count: n})
		}
	}

	return out
}

// closeConn closes c. A failed close has no effect on the answer.
func closeConn(c net.Conn) {
	if err := c.Close(); err != nil {
		return
	}
}
