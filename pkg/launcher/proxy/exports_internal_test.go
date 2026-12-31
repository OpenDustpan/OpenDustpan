package proxy

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/jobproxy"
)

// ProbeForms exposes the forms of a secret to the tests.
func ProbeForms(secret string) [][]byte { return formsOf(secret) }

// ProbeScanReader exposes the scan reader to the tests.
func ProbeScanReader(secrets []string, r io.Reader) io.Reader {
	return newScanner(secrets).reader(r)
}

// ProbeScanWindow exposes the window of a scanner to the tests.
func ProbeScanWindow(secrets []string) int { return newScanner(secrets).window }

// ProbeControl exposes the Control check of the outbound guard.
func ProbeControl(rules egress.Rules, expected netip.Addr) func(string, string, syscall.RawConn) error {
	return guardControl(rules, expected)
}

// ProbeBuildPlain runs buildRequest for a plain HTTP request to a rule with
// the named credential and client certificate. It does not go through
// jobproxy.Match, so it tests the check of this layer alone. It returns the
// status and the reason of the refusal, or 0 and ReasonNone.
func ProbeBuildPlain(p *Proxy, credential, clientCertificate string) (int, Reason) {
	return probeBuild(p, kindPlain, credential, clientCertificate)
}

// ProbeBuildInspect is ProbeBuildPlain for a request inside a TLS end.
func ProbeBuildInspect(p *Proxy, credential, clientCertificate string) (int, Reason) {
	return probeBuild(p, kindInspect, credential, clientCertificate)
}

// probeBuild runs buildRequest for a request of kind k.
func probeBuild(p *Proxy, k kind, credential, clientCertificate string) (int, Reason) {
	rule := jobproxy.RenderedRule{
		ID: "r", Operations: nil, Host: "api.example.com", Port: defaultTLSPort, Mode: jobproxy.ModeInspect,
		Methods: nil, Paths: nil, Credential: credential, ClientCertificate: clientCertificate,
		ServerTrust: jobproxy.ServerTrustSystem,
	}
	adm := admitted{rule: rule, path: "/x", query: "", hasQuery: false}
	req := &http.Request{Method: http.MethodGet, Header: http.Header{}}
	out := &outbound{req: &http.Request{}, scan: nil}

	ref := p.buildRequest(req, target{host: rule.Host, port: rule.Port, kind: k}, adm, out)
	if ref == nil {
		return 0, ReasonNone
	}

	return ref.status, ref.reason
}

// ProbeUpstreamDial builds the guarded dial with an upstream proxy and the
// real connect function.
func ProbeUpstreamDial(
	rules egress.Rules, res Resolver, timeout time.Duration, up *UpstreamProxy,
) func(ctx context.Context, host string, port int) (net.Conn, error) {
	g := &guardDialer{rules: rules, resolver: res, timeout: timeout, dial: plainDial}
	g.useUpstream(*up)

	return g.DialContext
}

// ProbeUpstreamConnect calls the connect function of the upstream proxy
// directly with target, with no check of DialContext before it. It tests the
// check of this layer alone.
func ProbeUpstreamConnect(
	ctx context.Context, rules egress.Rules, res Resolver, up *UpstreamProxy, target netip.AddrPort,
) (net.Conn, error) {
	g := &guardDialer{rules: rules, resolver: res, timeout: time.Second, dial: plainDial}

	return g.upstreamDial(*up)(ctx, new(net.Dialer), target)
}

// WithReboundDial returns cfg with a connect function whose socket goes to
// the address to, and not to the address that the guard checked: it acts as a
// rebind between the check and the connect. The Control check of the dial
// runs on the address of the socket, as it does for a real connect.
func WithReboundDial(cfg Config, to netip.Addr) Config {
	cfg.dial = func(ctx context.Context, d *net.Dialer, addr netip.AddrPort) (net.Conn, error) {
		return plainDial(ctx, d, netip.AddrPortFrom(to, addr.Port()))
	}

	return cfg
}

// Dialed is one connect that the guarded dial tried.
type Dialed struct {
	Addr    netip.AddrPort
	Control func(string, string, syscall.RawConn) error
}

// ProbeGuardedDial builds the guarded dial with a connect function that
// records the address and the Control check instead of opening a socket.
func ProbeGuardedDial(
	rules egress.Rules, res Resolver, timeout time.Duration, seen func(Dialed),
) func(ctx context.Context, host string, port int) (net.Conn, error) {
	g := &guardDialer{
		rules: rules, resolver: res, timeout: timeout,
		dial: func(_ context.Context, d *net.Dialer, addr netip.AddrPort) (net.Conn, error) {
			seen(Dialed{Addr: addr, Control: d.Control})

			return nil, ErrDialFailed
		},
	}

	return g.DialContext
}

// WithPipeDial returns cfg with a connect function that calls dial in place
// of a socket connect, so a test can give the proxy an in-memory connection.
// The resolve and the address checks of the guard still run first. The
// Control check of the socket does not run, because no socket opens.
func WithPipeDial(cfg Config, dial func(ctx context.Context) (net.Conn, error)) Config {
	cfg.dial = func(ctx context.Context, _ *net.Dialer, _ netip.AddrPort) (net.Conn, error) {
		return dial(ctx)
	}

	return cfg
}

// EndRecordsForTest gives each queue of p the final error err, as its sink does.
func EndRecordsForTest(p *Proxy, err error) {
	for _, q := range p.queue {
		q.mu.Lock()
		q.end(err)
		q.mu.Unlock()
	}
}

// MaxBodyReadForTest is the most bytes of a request body in one read.
const MaxBodyReadForTest = maxBodyRead

// ProgressReaderForTest returns r with a watch of the idle time.
func ProgressReaderForTest(r io.ReadCloser, idle time.Duration) (io.ReadCloser, func()) {
	_, p := watch(context.Background(), idle)

	return p.reader(r), p.stop
}

// AnswerReaderForTest returns the body r of an answer of size bytes, with a watch of
// the idle time.
func AnswerReaderForTest(r io.ReadCloser, size int64, idle time.Duration) (io.ReadCloser, func()) {
	_, p := watch(context.Background(), idle)

	return p.answer(p.reader(r), size), p.stop
}

// NewIdleConnForTest returns c with the idle limit idle.
func NewIdleConnForTest(c net.Conn, idle time.Duration) net.Conn { return newIdleConn(c, idle) }

// TakeSlotsForTest leaves hosts free connection slots for the hosts of the rules and
// servers for the server.
func TakeSlotsForTest(p *Proxy, hosts, servers int) {
	for len(p.sem) < cap(p.sem)-hosts {
		p.sem <- struct{}{}
	}

	for len(p.serverSem) < cap(p.serverSem)-servers {
		p.serverSem <- struct{}{}
	}
}
