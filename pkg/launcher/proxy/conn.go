package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy"
)

// defaultHTTPPort is the port of a plain proxy request with no port.
const defaultHTTPPort = 80

// directions is the number of copy directions of a tunnel.
const directions = 2

// idleConn ends a read that gets no byte for the idle time, and a write that
// the peer does not take in that time. The bytes that the connection writes keep
// its read open: during a long upload over HTTP/1.1, or in a tunnel, the peer can
// send nothing. A blocked write has no such rule, so a peer that does not read
// cannot hold the connection. The bytes of new requests also keep a shared HTTP/2
// connection open, so the pings of its transport end it when the host is gone.
type idleConn struct {
	net.Conn

	mu sync.Mutex
	// idle is the limit. shorten can change it.
	idle time.Duration
	// written is the time at which the last write began, or at which it wrote its
	// last byte.
	written time.Time
	// readEnd and writeEnd are the deadlines that the owner set, or the zero
	// time.
	readEnd  time.Time
	writeEnd time.Time
}

// newIdleConn returns c with the idle limit idle.
func newIdleConn(c net.Conn, idle time.Duration) *idleConn {
	return &idleConn{
		Conn: c, idle: idle, mu: sync.Mutex{}, written: time.Time{},
		readEnd: time.Time{}, writeEnd: time.Time{},
	}
}

func (c *idleConn) Read(b []byte) (int, error) {
	start := time.Now()

	for {
		if err := c.limitRead(start); err != nil {
			return 0, err
		}

		n, err := c.Conn.Read(b)
		if n > 0 || !errors.Is(err, os.ErrDeadlineExceeded) || !c.waitsOn(start) {
			return same(n, err)
		}
	}
}

func (c *idleConn) Write(b []byte) (int, error) {
	if err := c.limitWrite(); err != nil {
		return 0, err
	}

	// A write that runs has its own limit. A read must not end before it: the
	// background read of net/http would end the request in the middle of the write.
	c.wrote()

	n, err := c.Conn.Write(b)
	if n > 0 {
		c.wrote()
	}

	return same(n, err)
}

// SetReadDeadline sets the deadline of the owner. The idle limit can end a read
// before it. net/http uses a deadline in the past to end a read that waits, so
// such a read must not start again.
func (c *idleConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.readEnd = t
	c.mu.Unlock()

	return c.limitRead(time.Now())
}

// SetWriteDeadline sets the deadline of the owner. The idle limit can end a
// write before it. crypto/tls gives its last alert a short deadline, so a write
// must not replace it.
func (c *idleConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.writeEnd = t
	c.mu.Unlock()

	return c.limitWrite()
}

// SetDeadline sets the deadlines of the owner for reads and writes.
func (c *idleConn) SetDeadline(t time.Time) error {
	return errors.Join(c.SetReadDeadline(t), c.SetWriteDeadline(t))
}

// same returns its arguments. The errors of a connection pass to the caller
// unchanged, because net/http and crypto/tls compare them with io.EOF and
// net.ErrClosed: a wrapped error would change how they end a connection.
func same(n int, err error) (int, error) { return n, err }

// sameErr returns err unchanged, for the same reason as same.
func sameErr(err error) error { return err }

// CloseWrite closes the write side when the connection can.
func (c *idleConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return sameErr(cw.CloseWrite())
	}

	return sameErr(c.Close())
}

// shorten makes the idle limit shorter, also for a read that waits now.
func (c *idleConn) shorten(idle time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if idle >= c.idle {
		return
	}

	c.idle = idle

	// An error means that the connection is closed, and then no read waits.
	if err := c.Conn.SetReadDeadline(earlier(time.Now().Add(idle), c.readEnd)); err != nil {
		return
	}
}

// wrote records that a write began, or that it wrote bytes.
func (c *idleConn) wrote() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.written = time.Now()
}

// limitWrite sets the deadline of a write that begins now: the idle time, or
// the deadline of the owner when that is earlier.
func (c *idleConn) limitWrite() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.Conn.SetWriteDeadline(earlier(time.Now().Add(c.idle), c.writeEnd)); err != nil {
		return fmt.Errorf("set the write deadline: %w", err)
	}

	return nil
}

// earlier returns the earlier of end and owner. The zero time of owner is no
// deadline.
func earlier(end, owner time.Time) time.Time {
	if !owner.IsZero() && owner.Before(end) {
		return owner
	}

	return end
}

// limitRead sets the deadline of a read that began at start.
func (c *idleConn) limitRead(start time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.Conn.SetReadDeadline(c.endOfRead(start)); err != nil {
		return fmt.Errorf("set the read deadline: %w", err)
	}

	return nil
}

// waitsOn reports whether a read that began at start has time left.
func (c *idleConn) waitsOn(start time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return time.Now().Before(c.endOfRead(start))
}

// endOfRead returns the time at which a read that began at start ends: the idle
// time after the start or after the last write, or the deadline of the owner when
// that is earlier. The caller holds the lock.
func (c *idleConn) endOfRead(start time.Time) time.Time {
	last := start
	if c.written.After(last) {
		last = c.written
	}

	return earlier(last.Add(c.idle), c.readEnd)
}

// bufConn reads first from the buffer that a hijack returned.
type bufConn struct {
	net.Conn

	r io.Reader
}

func (c *bufConn) Read(b []byte) (int, error) { return same(c.r.Read(b)) }

// CloseWrite closes the write side when the connection can, so a tunnel
// half-closes the client side also when the hijack buffer had bytes.
func (c *bufConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return sameErr(cw.CloseWrite())
	}

	return sameErr(c.Close())
}

// shorten makes the idle limit of the connection below shorter.
func (c *bufConn) shorten(idle time.Duration) { shorten(c.Conn, idle) }

// notifyConn tells when it is closed.
type notifyConn struct {
	net.Conn

	once   *sync.Once
	closed chan struct{}
}

func (c *notifyConn) Close() error {
	c.once.Do(func() { close(c.closed) })

	return sameErr(c.Conn.Close())
}

// oneConnListener gives one connection to http.Server.Serve and then waits
// until that connection is closed.
type oneConnListener struct {
	ch     chan net.Conn
	closed <-chan struct{}
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *oneConnListener) Close() error { return nil }

func (l *oneConnListener) Addr() net.Addr { return &net.TCPAddr{IP: nil, Port: 0, Zone: ""} }

// connect serves a CONNECT.
func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	// Layer 1: the target. The raw request target is parsed, and the Host
	// that the server derived from it must be the same text.
	host, port, err := ParseConnectTarget(r.RequestURI)

	to := toHost
	if err == nil {
		to = p.peerOf(hostKey{host: host, port: port})
	}

	to, admitted := p.begin(w, to)
	if !admitted {
		return
	}

	rec := p.newRecord(http.MethodConnect, "", "")

	defer func() { p.finish(&rec, to) }()

	if err != nil || r.Host != r.RequestURI {
		rec.Reason, rec.Status = ReasonBadTarget, http.StatusBadRequest
		refuse(w, rec.Status, "blocked by the job proxy: the CONNECT target is not valid")

		return
	}

	rec.Host = host

	mode, ok := p.byHost[hostKey{host: host, port: port}]
	if !ok {
		rec.Reason, rec.Status = ReasonNoRuleHost, http.StatusForbidden
		refuse(w, rec.Status, "blocked by the job proxy: CONNECT "+hostPort(host, port)+": no rule names the host")

		return
	}

	rec.Mode = mode

	// The records that wait do not hold back the connection.
	if to != toHost {
		p.queue.hurry()
	}

	switch mode {
	case jobproxy.ModeTunnel:
		p.tunnel(w, r, &rec, hostKey{host: host, port: port}, &to)
	case jobproxy.ModeInspect:
		p.inspect(w, r, &rec, hostKey{host: host, port: port}, &to)
	case jobproxy.ModeEndpoint:
		rec.Reason, rec.Status = ReasonModeNotAllowed, http.StatusForbidden
		refuse(w, rec.Status, "blocked by the job proxy: CONNECT "+hostPort(host, port)+": the host is an endpoint")
	default:
		rec.Reason, rec.Status = ReasonModeNotAllowed, http.StatusForbidden
		refuse(w, rec.Status, "blocked by the job proxy: CONNECT "+hostPort(host, port)+": the mode is not known")
	}
}

// refuseRecords refuses a CONNECT when a sink of the records stopped.
func refuseRecords(w http.ResponseWriter, rec *Record, key hostKey) {
	rec.Reason, rec.Status = ReasonRecordsUnavailable, http.StatusServiceUnavailable
	refuse(w, rec.Status, "blocked by the job proxy: CONNECT "+hostPort(key.host, key.port)+": "+string(rec.Reason))
}

// dialReason maps the error of a dial to a fixed reason and a status.
func dialReason(err error) (Reason, int) {
	switch {
	case errors.Is(err, ErrGuardRefused):
		return ReasonGuardRefused, http.StatusForbidden
	case errors.Is(err, ErrResolveFailed):
		return ReasonResolveFailed, http.StatusBadGateway
	case errors.Is(err, context.DeadlineExceeded):
		return ReasonTimeout, http.StatusGatewayTimeout
	default:
		return ReasonDialFailed, http.StatusBadGateway
	}
}

// hijack takes the connection of a CONNECT and answers 200. The connection has the
// idle limit of idleListener.
func (p *Proxy) hijack(w http.ResponseWriter) (net.Conn, bool) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		refuse(w, http.StatusInternalServerError, "blocked by the job proxy: the connection cannot be taken")

		return nil, false
	}

	conn, brw, err := hj.Hijack()
	if err != nil {
		return nil, false
	}

	c := conn
	if brw != nil && brw.Reader.Buffered() > 0 {
		c = &bufConn{Conn: c, r: brw.Reader}
	}

	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		p.shut(conn)

		return nil, false
	}

	return c, true
}

// tunnel serves a CONNECT of mode tunnel.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request, rec *Record, key hostKey, to *peer) {
	dec := jobproxy.Match(p.cfg.Rendered, jobproxy.Request{
		Operation: p.cfg.Operation, Host: key.host, Port: key.port, Method: "", Path: "", PlainHTTP: false,
	})
	if !dec.Allowed {
		rec.Reason, rec.Status = Reason(dec.Reason), http.StatusForbidden
		refuse(w, rec.Status, "blocked by the job proxy: CONNECT "+hostPort(key.host, key.port)+": no rule matched")

		return
	}

	rec.RuleID = dec.RuleID

	if !p.acquire(p.peerOf(key)) {
		rec.Reason, rec.Status = ReasonTooBusy, http.StatusServiceUnavailable
		refuse(w, rec.Status, "blocked by the job proxy: too many connections")

		return
	}
	defer p.release(p.peerOf(key))

	if !p.start(rec, to) {
		refuseRecords(w, rec, key)

		return
	}

	// Layer: the outbound guard, before the 200.
	up, err := p.guard.DialContext(r.Context(), key.host, key.port)
	if err != nil {
		rec.Reason, rec.Status = dialReason(err)
		refuse(w, rec.Status, "blocked by the job proxy: CONNECT "+hostPort(key.host, key.port)+": "+string(rec.Reason))

		return
	}

	upc := newIdleConn(up, p.cfg.Limits.IdleTimeout)

	client, ok := p.hijack(w)
	if !ok {
		p.shut(up)
		rec.Status = http.StatusInternalServerError

		return
	}

	if !p.track(client) || !p.track(upc) {
		p.shut(client)
		p.shut(up)

		return
	}

	defer p.untrack(client)
	defer p.untrack(upc)

	rec.Status = http.StatusOK
	rec.Bytes = p.pipe(client, upc)
}

// pipe copies in both directions until one side ends or fails, and returns
// the number of bytes that it moved. It closes both connections.
func (p *Proxy) pipe(a, b net.Conn) int64 {
	type result struct {
		n   int64
		err error
	}

	done := make(chan result, directions)

	copyDir := func(dst, src net.Conn) {
		n, err := io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok && err == nil {
			if cerr := cw.CloseWrite(); cerr != nil {
				p.closeErrors.Add(1)
			}
		}

		done <- result{n: n, err: err}
	}

	go copyDir(a, b)

	go copyDir(b, a)

	var total int64

	for range directions {
		res := <-done

		total += res.n

		if res.err != nil {
			// A reset or a timeout on one side ends both.
			p.shut(a)
			p.shut(b)
		}

		// One side ended. The other one gets a shorter idle limit, so that a peer that
		// never closes does not keep the slot of the tunnel.
		shorten(a, p.cfg.Limits.HalfClosedTimeout)
		shorten(b, p.cfg.Limits.HalfClosedTimeout)
	}

	p.shut(a)
	p.shut(b)

	return total
}

// shorten sets the idle limit of c when c has one.
func shorten(c net.Conn, idle time.Duration) {
	if s, ok := c.(interface{ shorten(idle time.Duration) }); ok {
		s.shorten(idle)
	}
}

// inspect serves a CONNECT of mode inspect: it answers 200, ends the TLS of
// the client with a leaf of the CA and serves the requests inside.
func (p *Proxy) inspect(w http.ResponseWriter, r *http.Request, rec *Record, key hostKey, to *peer) {
	if !p.acquire(p.peerOf(key)) {
		rec.Reason, rec.Status = ReasonTooBusy, http.StatusServiceUnavailable
		refuse(w, rec.Status, "blocked by the job proxy: too many connections")

		return
	}
	defer p.release(p.peerOf(key))

	if !p.start(rec, to) {
		refuseRecords(w, rec, key)

		return
	}

	conn, ok := p.hijack(w)
	if !ok {
		rec.Status = http.StatusInternalServerError

		return
	}

	rec.Status = http.StatusOK

	closed := make(chan struct{})
	nc := &notifyConn{Conn: conn, once: &sync.Once{}, closed: closed}

	if !p.track(nc) {
		p.shut(nc)

		return
	}
	defer p.untrack(nc)

	tc, ok := p.endTLS(r.Context(), nc, key)
	if !ok {
		p.shut(nc)

		return
	}

	srv := p.newServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.forward(w, r, target{host: key.host, port: key.port, kind: kindInspect})
	}))
	ln := &oneConnListener{ch: make(chan net.Conn, 1), closed: closed}
	ln.ch <- tc

	// Serve returns when the connection closes: its error is the close.
	if err := srv.Serve(ln); err != nil && !errors.Is(err, net.ErrClosed) {
		p.closeErrors.Add(1)
	}

	p.shut(srv)
}

// endTLS ends the TLS of the client. Layer: the SNI must be the host of the
// CONNECT. The leaf is for that host only, so a certificate for another name
// is never made.
func (p *Proxy) endTLS(ctx context.Context, nc net.Conn, key hostKey) (*tls.Conn, bool) {
	mismatch := false

	tc := tls.Server(nc, &tls.Config{
		MinVersion: p.cfg.TLS.Listener(),
		NextProtos: []string{"h2", "http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if hello.ServerName != key.host {
				mismatch = true

				return nil, ErrBadTarget
			}

			return p.ca.leaf(key.host)
		},
	})

	hctx, cancel := context.WithTimeout(ctx, p.cfg.Limits.HandshakeTimeout)
	defer cancel()

	if err := tc.HandshakeContext(hctx); err != nil {
		extra := p.newRecord("TLS", key.host, jobproxy.ModeInspect)

		extra.Reason = ReasonBadRequest
		if mismatch {
			extra.Reason = ReasonHostMismatch
		}

		p.note(&extra)

		return nil, false
	}

	return tc, true
}

// plain serves a plain proxy request: an absolute-form request to http.
func (p *Proxy) plain(w http.ResponseWriter, r *http.Request) {
	if _, admitted := p.begin(w, toHost); !admitted {
		return
	}

	form, ok := splitAbsoluteForm(r.RequestURI)
	if !ok {
		rec := p.newRecord(r.Method, "", "")
		rec.Reason, rec.Status = ReasonBadTarget, http.StatusBadRequest

		if !strings.HasPrefix(r.RequestURI, "http://") {
			// An https absolute form, an origin form or an asterisk form is not
			// a plain proxy request.
			rec.Reason = ReasonBadRequest
		}

		refuse(w, rec.Status, "blocked by the job proxy: the request target is not valid")
		p.finish(&rec, toHost)

		return
	}

	// The reserved slots are passed on: forwardReserved must not reserve others.
	p.forwardReserved(w, r, target{host: form.host, port: form.port, kind: kindPlain}, form.pathQuery)
}

// splitAbsoluteForm splits "http://host[:port]/path?query" into its parts. It
// accepts the http scheme in lower case only, a valid host name, and a path
// that starts with "/".
func splitAbsoluteForm(uri string) (absoluteForm, bool) {
	none := absoluteForm{host: "", port: 0, pathQuery: ""}

	rest, ok := strings.CutPrefix(uri, "http://")
	if !ok {
		return none, false
	}

	auth, pathQuery := rest, ""
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		auth, pathQuery = rest[:i], rest[i:]
	}

	host, port := auth, defaultHTTPPort

	if h, portText, found := strings.Cut(auth, ":"); found {
		host = h

		if port, ok = parsePort(portText); !ok {
			return none, false
		}
	}

	if !validHostName(host) || !strings.HasPrefix(pathQuery, "/") {
		return none, false
	}

	return absoluteForm{host: host, port: port, pathQuery: pathQuery}, true
}

// absoluteForm is the parts of a plain proxy request target.
type absoluteForm struct {
	host      string
	port      int
	pathQuery string
}
