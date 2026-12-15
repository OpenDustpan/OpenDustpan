package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// s3HTTPClient keeps the TLS pools separate. Selecting the pool for each
// request also covers redirects and TLS after a proxy CONNECT.
func s3HTTPClient(p tlspolicy.Policy) *http.Client {
	return s3ClientWithRoots(p, nil)
}

func s3ClientWithRoots(p tlspolicy.Policy, roots *x509.CertPool) *http.Client {
	strict := &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		strict = base.Clone()
	}
	strict.TLSClientConfig = &tls.Config{
		RootCAs:    roots,
		MinVersion: tls.VersionTLS13,
		NextProtos: []string{"h2", "http/1.1"},
	}
	// An HTTPS proxy has its own address. A key for the endpoint must
	// never lower the minimum of the connection to the proxy.
	strict.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		cfg := strict.TLSClientConfig.Clone()
		cfg.MinVersion = p.MinVersionFor(addr)
		const dialTimeout = 30 * time.Second
		var networkDialer net.Dialer
		networkDialer.Timeout = dialTimeout
		dialer := tls.Dialer{NetDialer: &networkDialer, Config: cfg}
		conn, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, tlspolicy.WrapHandshake(err, addr, "--tls12-destinations")
		}
		return conn, nil
	}
	legacy := strict.Clone()
	legacy.TLSClientConfig.MinVersion = tls.VersionTLS12
	return &http.Client{Transport: &s3Transport{strict: strict, legacy: legacy, policy: p}}
}

type s3Transport struct {
	strict, legacy *http.Transport
	policy         tlspolicy.Policy
}

func (s *s3Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	port := req.URL.Port()
	if port == "" {
		port = "443"
	}
	dest := net.JoinHostPort(req.URL.Hostname(), port)
	transport := s.strict
	if s.policy.MinVersionFor(dest) == tls.VersionTLS12 {
		transport = s.legacy
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return nil, tlspolicy.WrapHandshake(err, dest, "--tls12-destinations")
	}
	return resp, nil
}

func (s *s3Transport) CloseIdleConnections() {
	s.strict.CloseIdleConnections()
	s.legacy.CloseIdleConnections()
}
