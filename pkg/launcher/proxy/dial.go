package proxy

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/pkg/egress"
)

// The errors of the outbound guard dial. Their text is fixed: it holds no
// address, no host and no text of a library error.
var (
	// ErrGuardRefused is the error for an address that the outbound guard
	// refuses.
	ErrGuardRefused = errors.New("the outbound guard refused the address")
	// ErrResolveFailed is the error for a host that did not resolve.
	ErrResolveFailed = errors.New("the host did not resolve")
	// ErrDialFailed is the error for a connection that did not open.
	ErrDialFailed = errors.New("the connection did not open")
)

// maxDialAddrs is the largest number of addresses that one dial tries.
const maxDialAddrs = 4

// Resolver is the part of net.Resolver that the job proxy uses. A test gives
// its own.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// dialFunc opens one connection to one address that the guard checked.
type dialFunc func(ctx context.Context, d *net.Dialer, addr netip.AddrPort) (net.Conn, error)

// guardDialer resolves a host, checks each address with the rules of
// pkg/egress and dials the address that it checked.
type guardDialer struct {
	rules    egress.Rules
	resolver Resolver
	timeout  time.Duration
	dial     dialFunc
}

// plainDial is the dialFunc of a real connection.
func plainDial(ctx context.Context, d *net.Dialer, addr netip.AddrPort) (net.Conn, error) {
	c, err := d.DialContext(ctx, "tcp", addr.String())
	if err != nil {
		// The text of a network error holds the address, so it is not kept.
		if errors.Is(err, ErrGuardRefused) {
			return nil, ErrGuardRefused
		}

		return nil, ErrDialFailed
	}

	return c, nil
}

// DialContext opens a connection to host and port. Layer 1: every address of
// the answer must pass CheckAddr, or the dial fails and nothing connects.
// Layer 2: the dial uses the IP address that layer 1 checked, so a second DNS
// answer cannot change the target. Layer 3: net.Dialer.Control checks the
// address of the socket again, at the moment of the connect.
//
// With an upstream proxy, dial is the function of upstreamDial, so the checks
// of the rule host still come first: the job proxy opens no connection to the
// upstream proxy for a host that the guard refuses.
func (g *guardDialer) DialContext(ctx context.Context, host string, port int) (net.Conn, error) {
	addrs, err := g.resolve(ctx, host)
	if err != nil {
		return nil, err
	}

	return g.connect(ctx, addrs, port)
}

// connect opens a connection to port of the first address of addrs that
// accepts it. Each address was checked already; the Control function of the
// dial checks it again at the moment of the connect.
func (g *guardDialer) connect(ctx context.Context, addrs []netip.Addr, port int) (net.Conn, error) {
	last := ErrDialFailed

	for _, a := range addrs {
		var d net.Dialer

		d.Timeout = g.timeout
		d.Control = guardControl(g.rules, a)
		d.KeepAlive = -1

		ap, perr := netip.ParseAddrPort(hostPort(a.String(), port))
		if perr != nil {
			return nil, ErrDialFailed
		}

		c, derr := g.dial(ctx, &d, ap)
		if derr == nil {
			return c, nil
		}

		if errors.Is(derr, ErrGuardRefused) {
			last = ErrGuardRefused
		}
	}

	return nil, last
}

// resolve returns the checked addresses of host. It refuses the whole host
// when any address of the answer fails the check, so a mixed answer cannot
// pick an address after the check.
func (g *guardDialer) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	var addrs []netip.Addr

	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		rctx, cancel := context.WithTimeout(ctx, g.timeout)
		defer cancel()

		got, lerr := g.resolver.LookupNetIP(rctx, "ip", host)
		if lerr != nil || len(got) == 0 {
			return nil, ErrResolveFailed
		}

		addrs = got
	}

	// Check every address of the answer first, then keep the first few, so an
	// address late in the answer cannot pass unchecked.
	out := make([]netip.Addr, 0, min(len(addrs), maxDialAddrs))

	for _, a := range addrs {
		if g.rules.CheckAddr(a) != nil {
			return nil, ErrGuardRefused
		}

		if len(out) < maxDialAddrs {
			out = append(out, a.Unmap())
		}
	}

	return out, nil
}

// guardControl returns the Control function of a dial to expected. It refuses
// a socket address that is not expected, and an address that the rules refuse.
// Defense in depth: resolve checked the address already; this check stays so
// that a change in the dial path cannot reach an address that nobody checked.
func guardControl(rules egress.Rules, expected netip.Addr) func(network, address string, _ syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return ErrGuardRefused
		}

		got := ap.Addr().Unmap()
		if got != expected.Unmap() || rules.CheckAddr(got) != nil {
			return ErrGuardRefused
		}

		return nil
	}
}

// UpstreamProxy is the plain HTTP proxy of a pool. The job proxy opens each
// outbound connection through it with a CONNECT to the address that the
// outbound guard checked. Its format verbs never print the password.
type UpstreamProxy struct {
	// Host is a lowercase DNS name or an IP address.
	Host string
	// Port is the port, from 1 to 65535.
	Port int
	// Username and Password are the credential of the pool. Both are empty
	// when the upstream proxy needs none.
	Username, Password string
}

// String returns the host and the port, never the credential.
func (u UpstreamProxy) String() string { return "upstream proxy " + hostPort(u.Host, u.Port) }

// GoString returns the host and the port, never the credential.
func (u UpstreamProxy) GoString() string { return u.String() }

// valid reports whether u can be dialed: a host name or an IP address, a
// port, and a credential of printable ASCII with no colon in the username.
func (u UpstreamProxy) valid() bool {
	if u.Port < 1 || u.Port > maxPort {
		return false
	}

	if _, err := netip.ParseAddr(u.Host); err != nil && !validHostName(u.Host) {
		return false
	}

	return printable(u.Username) && !strings.Contains(u.Username, ":") && printable(u.Password)
}

// printable reports whether s holds only printable ASCII with no space.
func printable(s string) bool {
	for i := range len(s) {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}

	return true
}

// NewWithUpstream builds a job proxy that opens each outbound connection
// through the upstream proxy up. It refuses an upstream proxy that cannot be
// dialed with an error that wraps ErrConfig.
func NewWithUpstream(cfg Config, up UpstreamProxy) (*Proxy, error) {
	if !up.valid() {
		return nil, fmt.Errorf("%w: the upstream proxy", ErrConfig)
	}

	p, err := New(cfg)
	if err != nil {
		return nil, err
	}

	p.guard.useUpstream(up)

	return p, nil
}

// useUpstream makes g open each connection through the upstream proxy up.
// The checks of the rule host in DialContext stay as they are; only the last
// step, the connect to a checked address, goes through up.
func (g *guardDialer) useUpstream(up UpstreamProxy) {
	direct := &guardDialer{rules: g.rules, resolver: g.resolver, timeout: g.timeout, dial: g.dial}
	g.dial = direct.upstreamDial(up)
}

// upstreamDial returns the dialFunc that connects to a checked address
// through the upstream proxy up. The address of the upstream proxy goes
// through the same guard as a rule host: the guard refuses an upstream proxy
// on a denied address. The job proxy asks up for the checked address, never
// for a name. Each failure gives ErrGuardRefused or ErrDialFailed, never a
// direct connection.
func (g *guardDialer) upstreamDial(up UpstreamProxy) dialFunc {
	return func(ctx context.Context, _ *net.Dialer, target netip.AddrPort) (net.Conn, error) {
		// Defense in depth: DialContext checked the address already, and the
		// upstream proxy cannot run the Control check of the socket; this
		// check stays so that a new caller cannot send a denied address to the
		// upstream proxy. It does not rely on the check in DialContext, on the
		// resolve step, on the Control check of the socket, on the rules of
		// the pool or on the upstream proxy itself.
		if g.rules.CheckAddr(target.Addr()) != nil {
			return nil, ErrGuardRefused
		}

		upAddrs, err := g.resolve(ctx, up.Host)
		if err != nil {
			return nil, err
		}

		c, err := g.connect(ctx, upAddrs, up.Port)
		if err != nil {
			return nil, err
		}

		return g.tunnel(c, &up, target.String())
	}
}

// tunnel runs the handshake for target on the connection c to the upstream
// proxy. It closes c when the handshake fails.
func (g *guardDialer) tunnel(c net.Conn, up *UpstreamProxy, target string) (net.Conn, error) {
	if herr := g.handshake(c, up, target); herr != nil {
		// The text of a close error holds an address, so only the fixed error
		// of the dial is kept: the dial failed in each case.
		return nil, errors.Join(herr, closeFailed(c))
	}

	return c, nil
}

// closeFailed closes c. It returns ErrDialFailed when the close fails, and
// nil when it works.
func closeFailed(c net.Conn) error {
	if err := c.Close(); err != nil {
		return ErrDialFailed
	}

	return nil
}

// handshake sends the CONNECT for target on c and reads the answer. Only a
// 200 answer with no byte after it opens the tunnel.
func (g *guardDialer) handshake(c net.Conn, up *UpstreamProxy, target string) error {
	if err := c.SetDeadline(time.Now().Add(g.timeout)); err != nil {
		return ErrDialFailed
	}

	req := &http.Request{
		Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target, Header: http.Header{},
	}

	if up.Username != "" || up.Password != "" {
		cred := base64.StdEncoding.EncodeToString([]byte(up.Username + ":" + up.Password))
		req.Header.Set("Proxy-Authorization", "Basic "+cred)
	}

	if err := req.Write(c); err != nil {
		return ErrDialFailed
	}

	br := bufio.NewReader(c)

	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return ErrDialFailed
	}

	if cerr := resp.Body.Close(); cerr != nil || resp.StatusCode != http.StatusOK || br.Buffered() != 0 {
		return ErrDialFailed
	}

	if err := c.SetDeadline(time.Time{}); err != nil {
		return ErrDialFailed
	}

	return nil
}

// hostPort joins a host and a port.
func hostPort(host string, port int) string {
	return net.JoinHostPort(host, strconv.Itoa(port))
}
