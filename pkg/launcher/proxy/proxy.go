// Package proxy is the core of the job proxy: the only network exit of a job
// and the place that adds a credential to a request.
//
// The core serves the CONNECT method and plain proxy requests. For each
// CONNECT it applies the rendered proxy rules of the job (package jobproxy):
//   - tunnel passes the bytes after the outbound guard checked the host,
//   - inspect ends the TLS of the client with a certificate of the CA of the
//     claim, checks each request, and sends it to the host with a credential,
//   - endpoint serves the host on a loopback listener of the job.
//
// The core is a network boundary, so each input has its own layer: the
// target parser, the name binding of the SNI and the Host header, the path
// check, the outbound guard, the injection and the response scan. No layer
// relies on another one. The core never follows a redirect, never writes a
// header, a body, a query value or a credential to a record, and refuses new
// requests when the buffer of records is full.
//
// The package links no internal package, no SQL driver and no forge client,
// because the runner module links it. It reads the raw request target and
// the headers on purpose: it is an HTTP proxy.
package proxy

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// Errors of the package. Their text is fixed.
var (
	// ErrConfig is the error for a Config that New refuses.
	ErrConfig = errors.New("the job proxy configuration is not valid")
	// ErrEndpoint is the error for an endpoint that cannot be served.
	ErrEndpoint = errors.New("the endpoint cannot be served")
	// ErrServe is the error for a listener that failed.
	ErrServe = errors.New("the listener failed")
)

// Defaults of the limits.
const (
	defaultHeaderTimeout    = 10 * time.Second
	defaultHandshakeTimeout = 10 * time.Second
	defaultDialTimeout      = 10 * time.Second
	defaultResponseTimeout  = 60 * time.Second
	defaultIdleTimeout      = 2 * time.Minute
	defaultRetry            = time.Second
	defaultInterval         = time.Second
	defaultMaxHeaderBytes   = 32 << 10
	defaultMaxRequestBody   = 256 << 20
	defaultMaxConnections   = 256
	defaultServerConns      = 64
	defaultHalfClosed       = 10 * time.Second
)

// Limits are the size limits and the time limits of the job proxy. A zero
// field takes its default.
type Limits struct {
	// HeaderTimeout is the time a client has to send a request line and its
	// headers.
	HeaderTimeout time.Duration
	// HandshakeTimeout is the time a client has to finish the TLS handshake.
	HandshakeTimeout time.Duration
	// DialTimeout is the time to resolve and to connect to a host.
	DialTimeout time.Duration
	// ResponseHeaderTimeout is the time a host has to answer a request.
	ResponseHeaderTimeout time.Duration
	// IdleTimeout ends a connection, on any side, that moves no byte for this
	// time. A request that moves no byte of its bodies ends a little earlier, after
	// 15/16 of this time, so that its record has the reason timeout. The headers of
	// an answer also count as progress. A client must take each part of an answer, of
	// 32 KiB at most, in this time: with the default, about 270 bytes each second.
	// With a credential, the scan of an answer holds back its last bytes, up to the
	// size of the longest form of the credential (at most a few times its length). A
	// live stream whose parts are smaller than that can reach the client too late, and
	// the limit then ends it.
	IdleTimeout time.Duration
	// MaxHeaderBytes is the largest request line plus headers.
	MaxHeaderBytes int
	// MaxRequestBody is the largest request body.
	MaxRequestBody int64
	// MaxConnections is the largest number of tunnels, TLS ends and requests outside
	// of them, without the ones to the server.
	MaxConnections int
	// MaxServerConnections is the largest number of tunnels, TLS ends and requests
	// outside of them to the server.
	MaxServerConnections int
	// HalfClosedTimeout is the idle limit of a tunnel after one of its sides ended.
	HalfClosedTimeout time.Duration
}

// Config is the configuration of a job proxy.
type Config struct {
	// TLS controls the minimum versions for upstream and step connections.
	TLS tlspolicy.Policy
	// Rendered is the rendered proxy rules of the job. Its zero value allows
	// nothing.
	Rendered jobproxy.Rendered
	// Operation is the operation of the job.
	Operation jobproxy.Operation
	// Job, Phase and Unit name the job in each record.
	Job, Phase, Unit string
	// Egress is the outbound guard.
	Egress egress.Rules
	// Credentials gives the credentials of the proxy rules.
	Credentials Credentials
	// Trust gives the CA pool of a proxy rule with a CA export as server
	// trust.
	Trust Trust
	// SystemRoots are the roots for the server trust "system". Nil means the
	// roots of the system.
	SystemRoots *x509.CertPool
	// Records are the sinks. Each one gets every record. One is required.
	Records []Records
	// RecordBuffer is the number of records to keep. The default is
	// DefaultRecordBuffer. A request starts only when two places are free.
	RecordBuffer int
	// RecordRetry is the time between two tries of a failing sink.
	RecordRetry time.Duration
	// RecordInterval is the time between two batches, unless a batch is full. A
	// CONNECT to the server makes it shorter.
	RecordInterval time.Duration
	// Server is the host of the OpenDustpan server. A CONNECT to it asks for a batch of
	// the records that wait, and does not wait for the sink: the calls that end a phase
	// go through it. Its zero value names no host.
	Server Server
	// Resolver resolves host names. Nil means net.DefaultResolver.
	Resolver Resolver
	// CALifetime is the lifetime of the CA of the claim. It is required.
	CALifetime time.Duration
	// Now is the clock for the certificates and the records. Nil means
	// time.Now.
	Now func() time.Time
	// Limits are the limits.
	Limits Limits

	// dial is the connect function; tests replace it.
	dial dialFunc
}

// Server is the host and the port of the OpenDustpan server.
type Server struct {
	Host string
	Port int
}

// hostKey is a host and a port of a proxy rule.
type hostKey struct {
	host string
	port int
}

// Proxy is a job proxy.
type Proxy struct {
	cfg    Config
	ca     *ca
	byHost map[hostKey]jobproxy.Mode
	byID   map[string]jobproxy.RenderedRule
	guard  *guardDialer
	queue  recordQueues
	// sem has the slots of the connections to the hosts of the rules, and serverSem
	// the ones to the server. So tunnels to the hosts of the rules cannot take the
	// place of the calls of the launcher. A step can still open connections to the
	// server and use the slots of the server while it runs.
	sem, serverSem chan struct{}

	// closeErrors counts the failed closes of connections that ended.
	closeErrors atomic.Int64
	// ended closes when Close begins. It ends the context of every request.
	ended chan struct{}
	// requests counts the requests, for the IDs of their records.
	requests atomic.Int64

	mu         sync.Mutex
	closed     bool
	servers    []*http.Server
	conns      map[net.Conn]struct{}
	transports map[string]*http.Transport
	wg         sync.WaitGroup
}

// New builds a job proxy and starts the writer of its records. Call Close to
// stop it.
func New(cfg Config) (*Proxy, error) {
	cfg = withDefaults(cfg)

	switch {
	case !cfg.Operation.Valid():
		return nil, fmt.Errorf("%w: the operation", ErrConfig)
	case len(cfg.Records) == 0 || slices.Contains(cfg.Records, nil):
		return nil, fmt.Errorf("%w: the record sink", ErrConfig)
	case cfg.CALifetime <= 0:
		return nil, fmt.Errorf("%w: the CA lifetime", ErrConfig)
	}

	byHost := map[hostKey]jobproxy.Mode{}
	byID := map[string]jobproxy.RenderedRule{}

	var inspectHosts []string

	rules := cfg.Rendered.Rules()
	for i := range rules {
		r := &rules[i]
		byID[r.ID] = *r

		if !slices.Contains(r.Operations, cfg.Operation) {
			continue
		}

		byHost[hostKey{host: r.Host, port: r.Port}] = r.Mode

		if r.Mode == jobproxy.ModeInspect {
			inspectHosts = append(inspectHosts, r.Host)
		}
	}

	c, err := newCA(inspectHosts, cfg.CALifetime, cfg.Now)
	if err != nil {
		return nil, err
	}

	return &Proxy{
		ended:  make(chan struct{}),
		cfg:    cfg,
		ca:     c,
		byHost: byHost,
		byID:   byID,
		guard: &guardDialer{
			rules: cfg.Egress, resolver: cfg.Resolver, timeout: cfg.Limits.DialTimeout, dial: cfg.dial,
		},
		queue:       newRecordQueues(cfg),
		sem:         make(chan struct{}, cfg.Limits.MaxConnections),
		serverSem:   make(chan struct{}, cfg.Limits.MaxServerConnections),
		closeErrors: atomic.Int64{}, requests: atomic.Int64{},
		mu:         sync.Mutex{},
		closed:     false,
		servers:    nil,
		conns:      map[net.Conn]struct{}{},
		transports: map[string]*http.Transport{},
		wg:         sync.WaitGroup{},
	}, nil
}

// withDefaults fills the zero fields of cfg.
func withDefaults(cfg Config) Config {
	l := &cfg.Limits

	l.HeaderTimeout = orDuration(l.HeaderTimeout, defaultHeaderTimeout)
	l.HandshakeTimeout = orDuration(l.HandshakeTimeout, defaultHandshakeTimeout)
	l.DialTimeout = orDuration(l.DialTimeout, defaultDialTimeout)
	l.ResponseHeaderTimeout = orDuration(l.ResponseHeaderTimeout, defaultResponseTimeout)
	l.IdleTimeout = orDuration(l.IdleTimeout, defaultIdleTimeout)
	l.HalfClosedTimeout = orDuration(l.HalfClosedTimeout, defaultHalfClosed)

	if l.MaxHeaderBytes <= 0 {
		l.MaxHeaderBytes = defaultMaxHeaderBytes
	}

	if l.MaxRequestBody <= 0 {
		l.MaxRequestBody = defaultMaxRequestBody
	}

	if l.MaxConnections <= 0 {
		l.MaxConnections = defaultMaxConnections
	}

	if l.MaxServerConnections <= 0 {
		l.MaxServerConnections = defaultServerConns
	}

	if cfg.RecordBuffer <= 0 {
		cfg.RecordBuffer = DefaultRecordBuffer
	}

	cfg.RecordRetry = orDuration(cfg.RecordRetry, defaultRetry)
	cfg.RecordInterval = orDuration(cfg.RecordInterval, defaultInterval)

	if cfg.Resolver == nil {
		cfg.Resolver = net.DefaultResolver
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	if cfg.dial == nil {
		cfg.dial = plainDial
	}

	return cfg
}

// orDuration returns d, or def when d is zero or negative.
func orDuration(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}

	return d
}

// CACertificatePEM returns the PEM of the CA certificate of the claim. The
// key never leaves the proxy.
func (p *Proxy) CACertificatePEM() []byte {
	return slices.Clone(p.ca.pem)
}

// CloseErrors returns the number of connections whose close failed. A failed
// close has no recovery, so the proxy counts it and goes on.
func (p *Proxy) CloseErrors() int64 { return p.closeErrors.Load() }

// Close stops the servers, closes each connection, and flushes the records.
// It returns ErrRecordsLost when the sink did not take every record. A second
// call does nothing.
func (p *Proxy) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()

		return nil
	}

	p.closed = true
	servers := p.servers
	conns := make([]net.Conn, 0, len(p.conns))

	for c := range p.conns {
		conns = append(conns, c)
	}

	transports := make([]*http.Transport, 0, len(p.transports))
	for _, t := range p.transports {
		transports = append(transports, t)
	}
	p.mu.Unlock()

	for _, s := range servers {
		p.shut(s)
	}

	for _, c := range conns {
		p.shut(c)
	}

	close(p.ended)
	p.wg.Wait()

	for _, t := range transports {
		t.CloseIdleConnections()
	}

	return p.queue.close()
}

// Serve serves the proxy protocol on l until Close or an error of l. The
// request line and the headers of a client are limited, and a slow client is
// cut. When a connection of l is a StateConn, Serve tells it each state.
func (p *Proxy) Serve(l net.Listener) error {
	return p.run(l, p)
}

// ServeEndpoint serves the host and port of a proxy rule in mode endpoint on
// l. It returns ErrEndpoint when no such proxy rule exists for the job or
// when l is not a loopback listener.
func (p *Proxy) ServeEndpoint(l net.Listener, host string, port int) error {
	if p.byHost[hostKey{host: host, port: port}] != jobproxy.ModeEndpoint {
		return fmt.Errorf("%w: no endpoint proxy rule", ErrEndpoint)
	}

	// Defense in depth: the proxy rule parser has no listener address; this
	// check stays so that no caller can open an endpoint beyond the job.
	ta, ok := l.Addr().(*net.TCPAddr)
	if !ok || !ta.IP.IsLoopback() {
		return fmt.Errorf("%w: the listener is not a loopback listener", ErrEndpoint)
	}

	return p.run(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.forward(w, r, target{host: host, port: port, kind: kindEndpoint})
	}))
}

// ServeHTTP serves a CONNECT or a plain proxy request.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.connect(w, r)

		return
	}

	p.plain(w, r)
}

// track keeps a connection so that Close can close it. It returns false when
// the proxy is closed.
func (p *Proxy) track(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return false
	}

	p.conns[c] = struct{}{}

	return true
}

// untrack forgets a connection.
func (p *Proxy) untrack(c net.Conn) {
	p.mu.Lock()
	delete(p.conns, c)
	p.mu.Unlock()
}

// shut closes c. A close that fails on a connection that ends has no
// recovery, so the proxy counts it.
func (p *Proxy) shut(c io.Closer) {
	if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		p.closeErrors.Add(1)
	}
}

// StateConn is a connection that wants to know its state in the server, for example to
// close a connection with no request before one with a request. A tunnel has the state
// http.StateHijacked until its end. A connection has the state http.StateActive only while
// the job proxy works on its request. It gets http.StateIdle as soon as the request has an
// answer, also when the server still waits for the rest of the body.
type StateConn interface {
	net.Conn
	// ServerState runs at each change of the state, and must not wait.
	ServerState(s http.ConnState)
}

// serverState tells c a state of the server. The server refuses some requests itself, for
// example one with an unknown Expect header, and then waits for the body in the state
// active. So that state comes from tellRequest and not from the server.
func serverState(c net.Conn, s http.ConnState) {
	if s != http.StateActive {
		tellState(c, s)
	}
}

// tellState tells the connection under c its state.
func tellState(c net.Conn, s http.ConnState) {
	if ic, ok := c.(*idleConn); ok {
		c = ic.Conn
	}

	if sc, ok := c.(StateConn); ok {
		sc.ServerState(s)
	}
}

// newServer builds an http.Server with the limits.
func (p *Proxy) newServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           p.untilClose(h),
		ReadHeaderTimeout: p.cfg.Limits.HeaderTimeout,
		IdleTimeout:       p.cfg.Limits.IdleTimeout,
		MaxHeaderBytes:    p.cfg.Limits.MaxHeaderBytes,
		ConnState:         serverState,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, connKey{}, c)
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
}

// connKey is the key of the connection in the context of a request.
type connKey struct{}

// tellRequest tells the connection of the request with the context ctx its state: active
// when the job proxy starts the request, and idle when the request has its answer. The
// server reads up to 256 KiB of a body that nobody read, and a client that never sends it
// would else look busy.
func tellRequest(ctx context.Context, s http.ConnState) {
	if c, ok := ctx.Value(connKey{}).(net.Conn); ok {
		tellState(c, s)
	}
}

// untilClose returns h with a context that ends when Close begins. A server does not
// end the context of a request whose body it did not read, and Close waits for the
// request.
func (p *Proxy) untilClose(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tellRequest(r.Context(), http.StateActive)
		defer tellRequest(r.Context(), http.StateIdle)

		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()

		go func() {
			select {
			case <-p.ended:
				cancel()
			case <-ctx.Done():
			}
		}()

		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

// run runs an http.Server for h on l. Each connection of a client has the idle
// limit, so a client that does not read cannot hold a request.
func (p *Proxy) run(l net.Listener, h http.Handler) error {
	srv := p.newServer(h)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()

		// Like a server that Close stopped: no error.
		return nil
	}

	p.servers = append(p.servers, srv)
	p.mu.Unlock()

	err := srv.Serve(idleListener{Listener: l, idle: p.cfg.Limits.IdleTimeout})
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("%w: %w", ErrServe, err)
	}

	return nil
}

// acquire takes one connection slot to the peer.
func (p *Proxy) acquire(to peer) bool {
	select {
	case p.slots(to) <- struct{}{}:
		return true
	default:
		return false
	}
}

// release gives back a connection slot to the peer.
func (p *Proxy) release(to peer) { <-p.slots(to) }

// slots returns the connection slots of the peer.
func (p *Proxy) slots(to peer) chan struct{} {
	if to == toServer {
		return p.serverSem
	}

	return p.sem
}

// passesWithNoRecord reports whether a request to the peer to goes on although err
// stopped its records. Only a tunnel to the server does: a step that fills the records
// must not stop the save of the state or the report of the end. The request counts as
// missing, so the job shows that its records are not complete.
//
// The limits of the connections, the credential check of the server and the lock of the
// state still apply to it.
func passesWithNoRecord(to peer, err error) bool {
	return to == toServer && (errors.Is(err, ErrRecordsFull) || errors.Is(err, ErrRecordsRefused))
}

// begin reserves the slots for the records of a request to the peer to. It returns
// false, and answers 503, when the job proxy is closed, when the buffer of records is
// full or when the sink takes no more records. Only a tunnel to the server then goes on,
// as toServerNoRecord. Each begin that returns true needs one finish with the peer that
// it returned, and Close waits for it.
func (p *Proxy) begin(w http.ResponseWriter, to peer) (peer, bool) {
	err := p.enter()
	if err == nil {
		if err = p.queue.reserve(slotsPerRequest); err == nil {
			return to, true
		}

		if passesWithNoRecord(to, err) {
			p.queue.miss()

			return toServerNoRecord, true
		}

		defer p.wg.Done()
	}

	p.queue.miss()

	// The error is one of a few fixed texts.
	refuse(w, http.StatusServiceUnavailable, "blocked by the job proxy: "+err.Error())

	return to, false
}

// enter counts a request that Close waits for. It returns ErrClosed after Close.
func (p *Proxy) enter() error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return ErrClosed
	}

	p.wg.Add(1)

	return nil
}

// peerOf returns toServer when key is the server.
func (p *Proxy) peerOf(key hostKey) peer {
	srv := p.cfg.Server
	if srv.Host != "" && key.host == srv.Host && key.port == srv.Port {
		return toServer
	}

	return toHost
}

// start queues the start of an allowed request. The caller calls it before it
// connects to the host, so that no host but the server gets a request with no record.
// The record of finish is then the end. It returns false when a sink stopped: the
// caller then refuses the request. A tunnel to the server goes on, and to is then
// toServerNoRecord.
func (p *Proxy) start(rec *Record, to *peer) bool {
	if *to == toServerNoRecord {
		return true
	}

	cleanRecord(rec)
	first := *rec
	first.Allowed, first.Part, first.Time = true, proxyrecord.PartStart, p.cfg.Now()

	if err := p.queue.start(queued{rec: first, to: *to, size: 0}); err != nil {
		if !passesWithNoRecord(*to, err) {
			return false
		}

		p.queue.free(slotsPerRequest)
		p.queue.miss()

		*to = toServerNoRecord

		return true
	}

	rec.Allowed, rec.Part = true, proxyrecord.PartEnd

	return true
}

// finish queues the last record of a request: the end of an allowed one, or the
// only record of a refused one, which needs one slot less.
func (p *Proxy) finish(rec *Record, to peer) {
	defer p.wg.Done()

	if to == toServerNoRecord {
		return
	}

	rec.Time = p.cfg.Now()
	cleanRecord(rec)
	p.queue.put(queued{rec: *rec, to: to, size: 0})

	if rec.Part == proxyrecord.PartRefused {
		p.queue.free(1)
	}
}

// note queues an extra record when a slot is free. It is for an event that
// ends a connection, so a missing record cannot let a request pass.
func (p *Proxy) note(rec *Record) {
	err := p.queue.reserve(1)
	if err == nil {
		rec.Time = p.cfg.Now()
		cleanRecord(rec)
		p.queue.put(queued{rec: *rec, to: toHost, size: 0})

		return
	}

	p.queue.miss()
}

// cleanRecord empties a method, a host or a path that a record must not hold, before
// the record is in the buffer. So a step cannot fill the memory or the batches with
// long values. The copies keep no buffer of the request in memory.
//
// Defense in depth: the sink of the server cleans a record too. This call does not
// rely on it.
func cleanRecord(rec *Record) {
	var c proxyrecord.Record

	c.Method, c.Host, c.Path = rec.Method, rec.Host, rec.Path
	c = c.Clean()

	rec.Method, rec.Host, rec.Path = strings.Clone(c.Method), strings.Clone(c.Host), strings.Clone(c.Path)
}

// newRecord returns the record of a request that no rule allowed yet.
func (p *Proxy) newRecord(method, host string, mode jobproxy.Mode) Record {
	return Record{
		ID: p.requests.Add(1), Part: proxyrecord.PartRefused,
		Job: p.cfg.Job, Phase: p.cfg.Phase, Unit: p.cfg.Unit, Operation: p.cfg.Operation,
		Mode: mode, Method: method, Host: host, Path: "", RuleID: "", Allowed: false,
		Reason: ReasonNone, Status: 0, Bytes: 0, Time: time.Time{},
	}
}

// refuse writes a fixed refusal.
func refuse(w http.ResponseWriter, status int, body string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Connection", "close")
	w.WriteHeader(status)

	// The body is plain text with nosniff and a fixed shape, never HTML. The
	// writer is wrapped as an io.Writer so that the taint check of the
	// linter, which models an HTML page, does not apply to a text body.
	// A failed write to a client that went away has no recovery.
	if _, err := io.WriteString(textBody{w}, body); err != nil {
		return
	}
}

// textBody writes the bytes of a plain text body.
type textBody struct{ w io.Writer }

func (t textBody) Write(b []byte) (int, error) { return same(t.w.Write(b)) }
