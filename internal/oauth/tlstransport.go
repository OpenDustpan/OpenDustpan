package oauth

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"

	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// tlsSetting is the setting that a version refusal names.
const tlsSetting = "--tls12-destinations"

// policyTransport sends each request to a sign-in provider with the TLS
// minimum that the policy gives for the host:port of the request. It keeps
// two connection pools, one with TLS 1.3 and one with TLS 1.2, and selects
// the pool for each request, so a redirect to another host gets its own
// minimum. The TLS dial takes the minimum from the dial address, so a key
// for a provider never lowers the minimum of the connection to an HTTPS
// proxy.
type policyTransport struct {
	strict, legacy *http.Transport
	policy         tlspolicy.Policy
}

// newPolicyTransport returns the transport of policy. It keeps the proxy of
// the environment, as the default transport does.
func newPolicyTransport(policy tlspolicy.Policy) *policyTransport {
	strict := &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		strict = base.Clone()
	}

	strict.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{"h2", "http/1.1"}}
	strict.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		cfg := strict.TLSClientConfig.Clone()
		cfg.MinVersion = policy.MinVersionFor(addr)

		var netDialer net.Dialer

		netDialer.Timeout = defaultTimeout
		dialer := tls.Dialer{NetDialer: &netDialer, Config: cfg}

		conn, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, tlspolicy.WrapHandshake(err, addr, tlsSetting)
		}

		return conn, nil
	}

	legacy := strict.Clone()
	legacy.TLSClientConfig.MinVersion = tls.VersionTLS12

	return &policyTransport{strict: strict, legacy: legacy, policy: policy}
}

// RoundTrip implements http.RoundTripper.
func (t *policyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	port := req.URL.Port()
	if port == "" {
		port = "443"
		if req.URL.Scheme == "http" {
			port = "80"
		}
	}

	dest := net.JoinHostPort(req.URL.Hostname(), port)

	transport := t.strict
	if t.policy.MinVersionFor(dest) < tls.VersionTLS13 {
		transport = t.legacy
	}

	resp, err := transport.RoundTrip(req)
	if err != nil {
		return nil, tlspolicy.WrapHandshake(err, dest, tlsSetting)
	}

	return resp, nil
}

// CloseIdleConnections closes the idle connections of both pools.
func (t *policyTransport) CloseIdleConnections() {
	t.strict.CloseIdleConnections()
	t.legacy.CloseIdleConnections()
}
