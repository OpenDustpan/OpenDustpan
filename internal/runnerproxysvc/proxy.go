package runnerproxysvc

import (
	"bufio"
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// claimCALifetime is the lifetime of the CA that the job proxy of a claim
// makes for its inspect rules. The CA lives in the memory of the proxy only.
const claimCALifetime = 12 * time.Hour

// Config is the configuration of the job proxy of one claim.
type Config struct {
	// TLS controls the minimum versions of the job proxy.
	TLS tlspolicy.Policy
	// Assignment is the proxy assignment of the claim. It is required, and it
	// must have at least one proxy rule.
	Assignment protocol.ProxyAssignment
	// Upstream is the credential of the upstream proxy of the pool. It is nil
	// when the pool has no upstream proxy, or when that proxy needs none.
	Upstream *protocol.UpstreamCredentialResponse
	// Records sends the records of the requests to the server. It is required.
	Records RecordSender
	// Log is the job log. The job proxy writes the blocked line of each refused
	// request to it. It is required.
	Log io.Writer
	// Resolver resolves host names. Nil means the resolver of the system.
	Resolver proxy.Resolver

	// loopbackForTests lets the loopback addresses pass the outbound guard.
	// Only the tests set it.
	loopbackForTests bool
	// recordBuffer is the size of the record buffer of the job proxy. Zero keeps
	// the default. Only the tests set it.
	recordBuffer int
}

// Server is the job proxy of one claim. Build it with New.
type Server struct {
	core    *proxy.Proxy
	blocked *BlockedLog
}

// SessionUser is the user name of the session credential of a claim in the
// header Proxy-Authorization. The password is the credential.
const SessionUser = "claim"

// ErrNoCredential is the error for a job proxy that has no session credential.
var ErrNoCredential = errors.New("the job proxy has no session credential")

// ReasonSessionRefused is the fixed reason of a connection that sent no
// session credential of this claim.
const ReasonSessionRefused proxy.Reason = "session-refused"

// maxSessionHead is the longest request head that the session check reads.
const maxSessionHead = 16 << 10

// sessionWriteWait is the longest wait for the write of the 407 answer.
const sessionWriteWait = 5 * time.Second

// errSessionRefused ends the reads of a connection that failed the session
// check. The core of the proxy sees a closed connection.
var errSessionRefused = errors.New("the connection has no session credential of this claim")

// sessionValue returns the bytes that a request of this claim sends after
// "Basic ": the base64 text of the user name and the credential.
func sessionValue(credential string) []byte {
	return []byte(base64.StdEncoding.EncodeToString([]byte(SessionUser + ":" + credential)))
}

// maxSessionConns is the most open connections of the steps to one job proxy,
// the connections that did not send a credential yet included. The core has at most
// 320 tunnels, TLS ends and requests outside of them at one time. So a request that the
// core refuses for that limit still gets its answer, and at the limit at least 192
// connections have no request: a new connection is never the oldest of them.
//
// Defense in depth: the core limits its tunnels and TLS ends, and a forwarder
// in a sandbox limits its connections. This limit stays because a step can
// connect with no forwarder and send no request, and the job proxies of one
// runner share its file descriptors. It relies on neither. The limit is for one
// job proxy: the connections of all claims of a runner add up.
const maxSessionConns = 512

// sessionIdle is the longest time that a connection of a step stays open with
// no byte in either direction. It is above the idle limit of the core, so the
// core ends the connections that it watches first.
const sessionIdle = 150 * time.Second

// sessionListener wraps each accepted connection with the session check, and
// limits the open connections. When a new connection comes at the limit, it closes the
// connection that has no request for the longest time, so a step that opens connections
// and sends nothing does not stop the calls of the launcher. When each connection has a
// request, the new one waits, and the ones after it wait in the queue of the kernel.
type sessionListener struct {
	net.Listener

	want    []byte
	blocked *BlockedLog
	slots   chan struct{}
	idle    time.Duration
	closing chan struct{}
	once    sync.Once
	quiet   *quietConns
}

// newSessionListener returns a listener on l with at most limit connections.
func newSessionListener(
	l net.Listener, want []byte, blocked *BlockedLog, limit int, idle time.Duration,
) *sessionListener {
	return &sessionListener{
		Listener: l, want: want, blocked: blocked,
		slots: make(chan struct{}, limit), idle: idle, closing: make(chan struct{}), once: sync.Once{},
		quiet: newQuietConns(),
	}
}

// Accept returns the next connection, wrapped. The check runs at the first
// read, so that a slow client holds no accept loop.
//
// The connection comes before its slot, so an open connection closes only for a new one,
// and never for one that can come later.
func (l *sessionListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, keepErr(err)
	}

	if !l.slot() {
		closeIdle(c)

		return nil, net.ErrClosed
	}

	sc := &sessionConn{
		Conn:    c,
		br:      bufio.NewReaderSize(c, maxSessionHead),
		want:    l.want,
		blocked: l.blocked,
		once:    sync.Once{},
		err:     nil,
		release: nil,
		quiet:   l.quiet,
		gone:    false,
		idle:    l.idle,
		// The close wakes each read and write of the connection. Its owner then
		// calls Close, which frees the slot.
		watch: time.AfterFunc(l.idle, func() { closeIdle(c) }),
	}
	sc.release = sync.OnceFunc(func() {
		l.quiet.end(sc)
		<-l.slots
	})

	l.quiet.add(sc)

	return sc, nil
}

// closeIdle closes c. Its owner can close it at the same time, and a second close
// has no effect, so an error has no use.
func closeIdle(c net.Conn) {
	if err := c.Close(); err != nil {
		return
	}
}

// Close closes the listener, and ends an Accept that waits for the limit.
func (l *sessionListener) Close() error {
	l.once.Do(func() { close(l.closing) })

	return keepErr(l.Listener.Close())
}

// slot takes a slot, and closes a connection with no request when none is free. It
// returns false when the listener is closed.
func (l *sessionListener) slot() bool {
	for {
		// A select with more than one ready case takes any of them.
		select {
		case <-l.closing:
			return false
		default:
		}

		select {
		case l.slots <- struct{}{}:
			return true
		default:
		}

		// The slot is free as soon as the connection closed: its owner can need more time
		// to see that. So one new connection closes one other at most.
		if c := l.quiet.oldest(); c != nil {
			closeIdle(c.Conn)
			c.release()

			continue
		}

		select {
		case l.slots <- struct{}{}:
			return true
		case <-l.quiet.added:
		case <-l.closing:
			return false
		}
	}
}

// keepErr returns err unchanged. The server of the job proxy tries again after
// a temporary error of Accept, for example when no file descriptor is free. It
// looks at the type of the error itself, so a wrapped error would end the job
// proxy.
func keepErr(err error) error { return err }

// sessionConn checks the session credential in the first request head, then
// passes every byte to the core of the proxy. Each read goes through br, so
// the bytes that the check peeked are not lost.
//
// Defense in depth: the sandbox of a claim gets the socket of its own proxy only;
// this check stays so that a claim that reaches the proxy of a neighbor claim
// gets no service. It does not rely on the socket, on the isolation kind or on
// the secrecy of the proxy address.
type sessionConn struct {
	net.Conn

	br      *bufio.Reader
	want    []byte
	blocked *BlockedLog
	once    sync.Once
	err     error
	// release gives the slot of the connection back, one time.
	release func()
	// watch closes the connection after idle with no byte in either direction.
	// The core has no such limit for the body of a plain request.
	watch *time.Timer
	idle  time.Duration
	// quiet holds the connection while it has no request.
	quiet *quietConns
	// gone is true after the close. The mutex of quiet guards it.
	gone bool
}

var _ proxy.StateConn = (*sessionConn)(nil)

// RequestBegan implements proxy.StateConn.
func (c *sessionConn) RequestBegan() { c.quiet.remove(c) }

// RequestAnswered implements proxy.StateConn.
func (c *sessionConn) RequestAnswered() { c.quiet.add(c) }

// Close closes the connection and gives its slot back.
func (c *sessionConn) Close() error {
	defer c.release()

	c.watch.Stop()

	return keepErr(c.Conn.Close())
}

// Write implements net.Conn.
func (c *sessionConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.moved(n)

	return keepRead(n, err)
}

// CloseWrite ends the write side when the connection can, so that a tunnel
// whose host ended still carries the bytes of the step. The slot stays taken.
func (c *sessionConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return keepErr(cw.CloseWrite())
	}

	return c.Close()
}

// Read checks the credential at the first call, then reads from br.
func (c *sessionConn) Read(p []byte) (int, error) {
	c.once.Do(func() { c.err = c.check() })

	if c.err != nil {
		return 0, c.err
	}

	n, err := c.br.Read(p)
	c.moved(n)

	return keepRead(n, err)
}

// moved starts the idle limit again after n bytes.
func (c *sessionConn) moved(n int) {
	// Stop is false after the limit or the close: the timer must not run again.
	if n > 0 && c.watch.Stop() {
		c.watch.Reset(c.idle)
	}
}

// keepRead returns its arguments. The errors of a connection keep their
// identity, because the callers compare them with io.EOF.
func keepRead(n int, err error) (int, error) { return n, err }

// check reads the request head without a consume, and compares the credential.
func (c *sessionConn) check() error {
	head, err := c.peekHead()
	if err != nil {
		return err
	}

	req, ok := parseHead(head)
	if !ok {
		return c.refuse("", "")
	}

	// Exactly one header: a request with two cannot name two claims.
	values := req.header["Proxy-Authorization"]
	if len(values) == 1 {
		if got, found := strings.CutPrefix(values[0], "Basic "); found &&
			subtle.ConstantTimeCompare([]byte(got), c.want) == 1 {
			return nil
		}
	}

	host := ""
	if req.method == connectMethod {
		if h, _, err := net.SplitHostPort(req.target); err == nil {
			host = h
		}
	}

	return c.refuse(req.method, host)
}

// connectMethod is the method of a tunnel request.
const connectMethod = "CONNECT"

// requestHead is the request line and the header of the first request.
type requestHead struct {
	method string
	target string
	header textproto.MIMEHeader
}

// parseHead reads the request line and the header from head. It reports false
// for a head that is not a request line of three parts and a valid header.
func parseHead(head []byte) (requestHead, bool) {
	tp := textproto.NewReader(bufio.NewReader(bytes.NewReader(head)))

	line, err := tp.ReadLine()
	if err != nil {
		return requestHead{method: "", target: "", header: nil}, false
	}

	parts := strings.Split(line, " ")
	if len(parts) != 3 || !strings.HasPrefix(parts[2], "HTTP/") {
		return requestHead{method: "", target: "", header: nil}, false
	}

	header, err := tp.ReadMIMEHeader()
	if err != nil {
		return requestHead{method: "", target: "", header: nil}, false
	}

	return requestHead{method: parts[0], target: parts[1], header: header}, true
}

// peekHead returns the bytes of the request head, up to the empty line, and
// leaves them in the buffer.
func (c *sessionConn) peekHead() ([]byte, error) {
	want := 1

	for {
		if _, err := c.br.Peek(want); err != nil {
			if errors.Is(err, bufio.ErrBufferFull) {
				return nil, c.refuse("", "")
			}

			return nil, fmt.Errorf("read the request head: %w", err)
		}

		buf, err := c.br.Peek(c.br.Buffered())
		if err != nil {
			return nil, fmt.Errorf("read the request head: %w", err)
		}

		if end := bytes.Index(buf, []byte("\r\n\r\n")); end >= 0 {
			return buf[:end+4], nil
		}

		want = len(buf) + 1
	}
}

// refuse answers 407, writes the blocked line and closes the connection. The
// line holds the method and the host of the request, and the fixed reason.
func (c *sessionConn) refuse(method, host string) error {
	errs := []error{errSessionRefused}

	if err := c.answer(); err != nil {
		errs = append(errs, err)
	}

	err := c.blocked.Write(proxy.Record{
		ID:        0,
		Part:      proxyrecord.PartRefused,
		Job:       "",
		Phase:     "",
		Unit:      "",
		Operation: "",
		Mode:      "",
		Method:    method,
		Host:      host,
		Path:      "",
		RuleID:    "",
		Allowed:   false,
		Reason:    ReasonSessionRefused,
		Status:    statusProxyAuthRequired,
		Bytes:     0,
		Time:      time.Time{},
	})
	if err != nil {
		errs = append(errs, err)
	}

	if err = c.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close the connection: %w", err))
	}

	return errors.Join(errs...)
}

// answer writes the fixed 407 answer to the client, with a short write
// deadline, so that a client that does not read cannot hold the connection.
func (c *sessionConn) answer() error {
	if err := c.SetWriteDeadline(time.Now().Add(sessionWriteWait)); err != nil {
		return fmt.Errorf("set the write deadline: %w", err)
	}

	if _, err := io.WriteString(c, refusalAnswer); err != nil {
		return fmt.Errorf("write the refusal: %w", err)
	}

	return nil
}

// statusProxyAuthRequired is the status of the refusal of a connection with no
// session credential of this claim.
const statusProxyAuthRequired = 407

// refusalAnswer is the answer to a connection that failed the session check.
// It is a fixed text.
const refusalAnswer = "HTTP/1.1 407 Proxy Authentication Required\r\n" +
	"Proxy-Authenticate: Basic realm=\"job proxy\"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"

// New builds the job proxy of one claim from its assignment. It returns
// ErrNoRules when the assignment has no proxy rules: a unit with no proxy
// rules runs with no job proxy. It returns an error that wraps ErrAssignment
// for an assignment that it cannot apply, and the caller must then fail the
// claim before any step starts.
func New(cfg *Config) (*Server, error) {
	if !Needed(&cfg.Assignment) {
		return nil, ErrNoRules
	}

	guard, err := NewGuard(cfg.Assignment.AllowedRanges)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAssignment, err)
	}

	if cfg.loopbackForTests {
		guard.rules.LoopbackForTests = true
	}

	// Fail closed: a job proxy needs a sink on the server. Only a tunnel to the server
	// passes when that sink stops.
	if cfg.Records == nil {
		return nil, ErrNoRecords
	}

	pc, blocked, err := coreConfig(cfg, guard)
	if err != nil {
		return nil, err
	}

	up, set, err := upstreamOf(cfg.Assignment.UpstreamURL, cfg.Upstream)
	if err != nil {
		return nil, err
	}

	var upstream *proxy.UpstreamProxy
	if set {
		upstream = &up
	}

	return newProxyServer(guard, &pc, blocked, upstream)
}

// coreConfig builds the configuration of the core of the job proxy.
func coreConfig(cfg *Config, guard Guard) (proxy.Config, *BlockedLog, error) {
	var none proxy.Config

	blocked, err := NewBlockedLog(cfg.Log)
	if err != nil {
		return none, nil, err
	}

	rendered, op, err := renderRules(&cfg.Assignment)
	if err != nil {
		return none, nil, err
	}

	host, port, err := serverTarget(cfg.Assignment.ServerHost)
	if err != nil {
		return none, nil, err
	}

	pc := proxy.Config{
		TLS:      cfg.TLS,
		Rendered: rendered, Operation: op, Job: "", Phase: "", Unit: cfg.Assignment.Unit,
		Egress: guard.rules, Credentials: nil, Trust: nil, SystemRoots: nil,
		Records: []proxy.Records{
			&logSink{blocked: blocked, logged: 0}, &serverSink{blocked: blocked, sender: cfg.Records, seq: 0},
		},
		RecordBuffer: cfg.recordBuffer, RecordRetry: 0, RecordInterval: 0,
		Server:   proxy.Server{Host: host, Port: port},
		Resolver: cfg.Resolver, CALifetime: claimCALifetime, Now: nil, Limits: proxy.Limits{
			HeaderTimeout: 0, HandshakeTimeout: 0, DialTimeout: 0, ResponseHeaderTimeout: 0,
			IdleTimeout: 0, MaxHeaderBytes: 0, MaxRequestBody: 0, MaxConnections: 0,
			MaxServerConnections: 0, HalfClosedTimeout: 0,
		},
	}

	return pc, blocked, nil
}

// newProxyServer builds the Server. It is the only way to build one, and it
// refuses a guard that is not set, so that no caller can make a dial path
// that skips the outbound guard: the dialer of the core is built inside the
// core from the rules of the guard, and no field of Server holds another one.
//
// With upstream set, the core opens each outbound connection through the
// upstream proxy of the pool; nil means a direct connection.
func newProxyServer(
	guard Guard, pc *proxy.Config, blocked *BlockedLog, upstream *proxy.UpstreamProxy,
) (*Server, error) {
	// Defense in depth: New builds the guard from the pool ranges and the core
	// checks each address too; this check stays so that a new caller of the
	// constructor cannot start a job proxy with no guard. It relies on neither.
	if !guard.set {
		return nil, ErrNoGuard
	}

	if blocked == nil {
		return nil, ErrNoLog
	}

	pc.Egress = guard.rules

	var (
		core *proxy.Proxy
		err  error
	)

	if upstream != nil {
		core, err = proxy.NewWithUpstream(*pc, *upstream)
	} else {
		core, err = proxy.New(*pc)
	}

	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAssignment, err)
	}

	return &Server{core: core, blocked: blocked}, nil
}

// Serve serves the proxy protocol on l until Close or an error of l. Listen
// on the address that the Plan names, never on all addresses.
//
// credential is the session credential of the claim. Each connection must
// send it in its first request, in the header Proxy-Authorization (Basic
// scheme, user name SessionUser). A connection with no credential, or with
// the credential of another claim, gets 407, no upstream connection, and the
// blocked line with the reason ReasonSessionRefused. Serve returns
// ErrNoCredential for an empty credential: no credential means no service.
func (s *Server) Serve(l net.Listener, credential string) error {
	if credential == "" {
		return ErrNoCredential
	}

	sl := newSessionListener(l, sessionValue(credential), s.blocked, maxSessionConns, sessionIdle)

	if err := s.core.Serve(sl); err != nil {
		return fmt.Errorf("serve the job proxy: %w", err)
	}

	return nil
}

// Close stops the job proxy, closes each connection and flushes the blocked
// lines. After Close, a new request finds no listener: nothing falls back to a
// direct connection.
func (s *Server) Close() error {
	if err := s.core.Close(); err != nil {
		return fmt.Errorf("close the job proxy: %w", err)
	}

	return nil
}

// CACertificatePEM returns the PEM of the CA certificate of the claim. The
// tool of a step must trust it to use a proxy rule in mode inspect.
func (s *Server) CACertificatePEM() []byte {
	return s.core.CACertificatePEM()
}
