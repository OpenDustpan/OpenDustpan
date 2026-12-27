package proxy_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

// pipePort is the port of the fake host in a pipe environment. No socket
// opens, so any port works.
const pipePort = 8443

// pipeListener is a listener whose connections are in-memory pipes. A test
// in a synctest bubble serves on it: a wait on a pipe is durably blocking, so
// the fake clock of the bubble moves only when every goroutine waits, and a
// slow CPU cannot make a deadline pass.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
	// wrap, when set, changes the server end of each pipe.
	wrap func(net.Conn) net.Conn
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{}), once: sync.Once{}, wrap: nil}
}

// Accept returns the server end of the next pipe that dial opens.
func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// Close stops Accept and dial.
func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })

	return nil
}

// Addr is the address of the listener.
func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

// dial opens a pipe and returns its client end. Accept returns its server end.
func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	if l.wrap != nil {
		server = l.wrap(server)
	}

	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		return nil, errors.Join(net.ErrClosed, closePipe(client, server))
	case <-ctx.Done():
		return nil, errors.Join(fmt.Errorf("dial: %w", context.Cause(ctx)), closePipe(client, server))
	}
}

// closePipe closes both ends of a pipe that no peer took.
func closePipe(a, b net.Conn) error {
	return errors.Join(a.Close(), b.Close())
}

// pipeAddr is the address of a pipe listener.
type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

// serveTLS serves srv with TLS on l until the test ends.
func serveTLS(t *testing.T, srv *http.Server, l net.Listener) {
	t.Helper()

	done := make(chan struct{})

	go func() {
		defer close(done)

		if err := srv.ServeTLS(l, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve: %v", err)
		}
	}()

	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("close: %v", err)
		}

		<-done
	})
}

// newPipeEnv is newEnv on in-memory pipes: the client, the proxy and the
// fake host connect with no socket. A test of a timeout calls it inside
// synctest.Test, so that every timeout of the proxy runs on the fake clock. The
// options rules, limits, handler and edit apply.
func newPipeEnv(t *testing.T, opts ...option) *env {
	t.Helper()

	o := options{
		maxTLS: 0,
		rules:  defaultRules, creds: nil, egress: egress.Rules{Allow: nil, LoopbackForTests: true},
		res: loopbackResolver(), limits: noLimits(), buffer: 0, handler: nil, upstream: nil, edit: nil,
		host: nil, http1: false,
	}
	for _, f := range opts {
		f(&o)
	}

	if o.creds == nil {
		o.creds = creds{"tok": hdr("X-Api-Key", probeValue)}
	}

	cert, pool := certFor(t, testHost)

	h := o.handler
	if h == nil {
		h = func(w http.ResponseWriter, _ *http.Request) { write(w, "ok") }
	}

	hostL := newPipeListener()
	hostL.wrap = o.host

	var protocols http.Protocols

	protocols.SetHTTP1(true)
	protocols.SetHTTP2(!o.http1)

	serveTLS(t, &http.Server{
		Protocols:         &protocols,
		Handler:           h,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: ioWait,
		ErrorLog:          log.New(io.Discard, "", 0),
	}, hostL)

	e := &env{
		p: nil, addr: "proxy.invalid:3128", sink: newSink(), pipe: newPipeListener(),
		up: &upstream{srv: nil, pool: pool, port: pipePort, mu: sync.Mutex{}, reqs: nil},
	}

	cfg := baseConfig(e.sink)
	cfg.Rendered = render(t, o.rules(pipePort))
	cfg.Egress, cfg.Credentials, cfg.SystemRoots = o.egress, o.creds, pool
	cfg.RecordBuffer, cfg.Resolver, cfg.Limits = o.buffer, o.res, o.limits
	cfg = proxy.WithPipeDial(cfg, hostL.dial)

	if o.edit != nil {
		cfg = o.edit(cfg)
	}

	p, err := proxy.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	e.p = p

	done := make(chan struct{})

	go func() {
		defer close(done)

		if serr := p.Serve(e.pipe); serr != nil {
			t.Errorf("Serve: %v", serr)
		}
	}()

	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}

		<-done
	})

	return e
}
