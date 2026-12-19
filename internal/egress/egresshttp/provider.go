package egresshttp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/internal/egress/providernet"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ProviderControl returns a net.Dialer Control function for one connection
// of a profile provider call of the namespace ns to the URL host host. It
// applies n.CheckDial to the resolved address of the connection, so a DNS
// answer that changes after a URL check cannot pass it. The error matches
// ErrDialRefused and egress.ErrRefused.
func ProviderControl(
	n string,
	ns namespace.ID,
	host string,
) func(string, string, syscall.RawConn) error {
	return func(network, address string, _ syscall.RawConn) error {
		if err := providernet.CheckDial(n, ns, host, network, address); err != nil {
			return fmt.Errorf("%w: %w", ErrDialRefused, err)
		}

		return nil
	}
}

// ProviderClient returns the HTTP client of the calls of a profile provider
// for the namespace ns. It accepts https URLs only, follows no redirect,
// uses no proxy from the environment, applies n to the resolved address of
// each connection with ProviderControl, and trusts cas in addition to the
// system roots of o (or o.RootCAs when a test sets it). It takes
// egress.Timeout at most for each request. It returns egress.ErrRefused for a
// namespace ID that is not valid.
func ProviderClient(
	n string,
	ns namespace.ID,
	cas []*x509.Certificate,
	o Options,
) (*http.Client, error) {
	if _, err := namespace.ParseID(string(ns)); err != nil {
		return nil, fmt.Errorf("%w: the provider call has no valid namespace", egress.ErrRefused)
	}

	// Defense in depth: each dial parses n again and refuses a value that
	// does not parse. This check stays so that a client with such a value is
	// never made.
	if err := providernet.CheckNetworks(n); err != nil {
		return nil, fmt.Errorf("%w: %w", egress.ErrRefused, err)
	}

	roots, err := providerRoots(o.RootCAs, cas)
	if err != nil {
		return nil, err
	}

	dial := providerDial(n, ns, o.Resolver)

	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         dial,
		TLSHandshakeTimeout: egress.Timeout,
		MaxIdleConns:        maxIdleConns,
		ForceAttemptHTTP2:   true,
		DialTLSContext:      providerTLSDial(dial, roots, o),
	}

	return &http.Client{
		Transport: providerURL{next: transport, networks: n, ns: ns},
		Timeout:   egress.Timeout,
		Jar:       nil,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return fmt.Errorf("%w: a provider call follows no redirect", egress.ErrRefused)
		},
	}, nil
}

// dialFunc is the DialContext of a transport.
type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// providerDial returns a DialContext that applies ProviderControl with the
// host of each dial address.
func providerDial(n string, ns namespace.ID, resolver *net.Resolver) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("%w: %w: the dial address does not parse", ErrDialRefused, egress.ErrRefused)
		}

		// The other fields of the dialer keep their zero defaults.
		var d net.Dialer
		d.Timeout = egress.Timeout
		d.Control = ProviderControl(n, ns, host)
		d.Resolver = resolver

		conn, err := d.DialContext(ctx, network, addr)
		if err != nil {
			return nil, fmt.Errorf("dial: %w", err)
		}

		return conn, nil
	}
}

// providerTLSDial returns a DialTLSContext that opens the connection with
// dial, so the same guard checks the address, and checks the certificate of
// the host against roots. No option skips the check of the certificate.
func providerTLSDial(dial dialFunc, roots *x509.CertPool, o Options) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("%w: %w: the dial address does not parse", ErrDialRefused, egress.ErrRefused)
		}

		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}

		cfg := &tls.Config{
			RootCAs:    roots,
			ServerName: host,
			MinVersion: o.TLS.MinVersionFor(addr),
			NextProtos: []string{"h2", "http/1.1"},
		}

		tc := tls.Client(conn, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			return nil, errors.Join(fmt.Errorf("tls handshake: %w", err), conn.Close())
		}

		return tc, nil
	}
}

// providerRoots returns the system roots, or base when a test sets it, with
// cas added. A nil list keeps base as it is.
func providerRoots(base *x509.CertPool, cas []*x509.Certificate) (*x509.CertPool, error) {
	if len(cas) == 0 {
		return base, nil
	}

	pool := base
	if pool == nil {
		system, err := x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("read the system roots: %w", err)
		}

		pool = system
	} else {
		pool = pool.Clone()
	}

	for _, c := range cas {
		pool.AddCert(c)
	}

	return pool, nil
}

// providerURL is a RoundTripper that checks the URL of each request of a
// provider call before next sends it: https only, no user information, no
// fragment, a host that is not localhost and not a number, and for a host
// that is an IP address, the provider networks of the namespace.
type providerURL struct {
	next     http.RoundTripper
	networks string
	ns       namespace.ID
}

func (p providerURL) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := p.check(req.URL); err != nil {
		if req.Body != nil {
			// A RoundTripper closes the body also on an error.
			if cerr := req.Body.Close(); cerr != nil {
				return nil, errors.Join(err, cerr)
			}
		}

		return nil, err
	}

	resp, err := p.next.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("round trip: %w", err)
	}

	return resp, nil
}

// CloseIdleConnections closes the idle connections of next.
func (p providerURL) CloseIdleConnections() {
	if ci, ok := p.next.(interface{ CloseIdleConnections() }); ok {
		ci.CloseIdleConnections()
	}
}

func (p providerURL) check(u *url.URL) error {
	switch {
	case u == nil:
		return fmt.Errorf("%w: the request has no URL", egress.ErrRefused)
	case len(u.String()) > egress.MaxURLBytes:
		return fmt.Errorf("%w: the URL is longer than %d bytes", egress.ErrRefused, egress.MaxURLBytes)
	case u.Scheme != "https":
		return fmt.Errorf("%w: a provider call uses https only", egress.ErrRefused)
	case u.User != nil:
		return fmt.Errorf("%w: the URL has user information", egress.ErrRefused)
	case u.Fragment != "":
		return fmt.Errorf("%w: the URL has a fragment", egress.ErrRefused)
	case u.Hostname() == "":
		return fmt.Errorf("%w: the URL has no host", egress.ErrRefused)
	}

	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")

	a, err := netip.ParseAddr(host)
	if err != nil {
		// A host name: the rules of each outbound URL refuse localhost and
		// a host that is a number. The dial guard checks its addresses.
		if cerr := egress.CheckURL(u.String(), egress.HTTPSOnly); cerr != nil {
			return fmt.Errorf("check URL: %w", cerr)
		}

		return nil
	}

	port := u.Port()
	if port == "" {
		port = "443"
	}

	// Defense in depth: the dial guard checks the address of the connection
	// too. This check stays so that a URL with an address that the rules
	// refuse never reaches the transport.
	if err := providernet.CheckDial(p.networks, p.ns, host, "tcp", net.JoinHostPort(a.String(), port)); err != nil {
		return fmt.Errorf("check URL: %w", err)
	}

	return nil
}
