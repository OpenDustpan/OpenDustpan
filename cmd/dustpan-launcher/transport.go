package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// Errors of the transport.
var (
	// errRedirect reports an answer that redirects: the proof of a request
	// is for one path of one server.
	errRedirect = errors.New("the server answered a redirect")
	// errTransport reports a request or an answer that the transport
	// refuses.
	errTransport = errors.New("the launcher refused the call")
)

// Limits of a call.
const (
	callTimeout = 2 * time.Minute
	// maxAnswer is the largest body of an answer that the launcher reads,
	// unless the request asks for more.
	maxAnswer = protocol.MaxBody
	// maxRaisedAnswer is the most that a request can raise maxAnswer to: the
	// largest part of a plan.
	maxRaisedAnswer = job.MaxPlanPart
	// slowestRate is the slowest transfer of a large body that the launcher
	// waits for, in bytes each second. It adds to callTimeout.
	slowestRate = 512 << 10
)

// answerLimit returns the largest body of the answer to req that the launcher
// reads.
//
// Defense in depth: the session client checks the size of a plan part before
// it asks for it; the cap here stays so that no request makes the launcher
// read an answer of any length into its memory.
func answerLimit(req *session.Request) int64 {
	return min(max(req.AnswerLimit, maxAnswer), maxRaisedAnswer)
}

// timeoutOf returns the longest time of the call req: callTimeout, and at
// slowestRate the time of its body and of the answer above maxAnswer that it
// asks for. The launcher renews its claim during a call.
func timeoutOf(req *session.Request) time.Duration {
	size := int64(len(req.Body)) + answerLimit(req) - maxAnswer

	return callTimeout + time.Duration(size/slowestRate)*time.Second
}

// httpTransport sends the requests of the session over HTTPS.
type httpTransport struct {
	base   *url.URL
	client *http.Client
}

// newTransport returns the transport to the server at base, an https URL.
func newTransport(base string, policy tlspolicy.Policy) (*httpTransport, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%w: the server URL %q is not an https URL", errTransport, base)
	}

	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("%w: the default HTTP transport has an unknown type", errTransport)
	}

	tr = tr.Clone()
	// After a CONNECT through a proxy, net/http uses this configuration for
	// the TLS connection to the server, so it has the minimum of the server.
	tr.TLSClientConfig = &tls.Config{MinVersion: policy.MinVersionFor(serverAddress(u))}
	tr.DialTLSContext = policyDialTLS(tr, policy)

	return &httpTransport{base: u, client: &http.Client{
		Transport: tr, Timeout: 0, Jar: nil,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
	}}, nil
}

// dialTimeout limits the TCP connect and the TLS handshake of one dial.
const dialTimeout = 30 * time.Second

// policyDialTLS returns the TLS dial of tr. It takes the minimum version from
// the policy for the dial address. With an HTTPS proxy, net/http dials the
// proxy with it, so a key for the server never lowers the minimum of the
// connection to the proxy. A version failure names the dial address.
func policyDialTLS(
	tr *http.Transport, policy tlspolicy.Policy,
) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		cfg := tr.TLSClientConfig.Clone()
		cfg.MinVersion = policy.MinVersionFor(addr)

		var netDialer net.Dialer

		netDialer.Timeout = dialTimeout
		dialer := tls.Dialer{NetDialer: &netDialer, Config: cfg}

		conn, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, tlspolicy.WrapHandshake(err, addr, "--tls12-destinations")
		}

		return conn, nil
	}
}

func serverAddress(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// Do implements session.Transport.
func (t *httpTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	// Defense in depth: the session client builds each path from the
	// protocol constants; this check stays so that a path never names
	// another host.
	if !strings.HasPrefix(req.Path, "/") || strings.HasPrefix(req.Path, "//") {
		return nil, fmt.Errorf("%w: the path %q is not a path of the server", errTransport, req.Path)
	}

	origin := url.URL{Scheme: t.base.Scheme, Host: t.base.Host}

	full, err := url.Parse(origin.String() + req.Path)
	if err != nil || full.Host != t.base.Host {
		return nil, fmt.Errorf("%w: the path %q is not a path of the server", errTransport, req.Path)
	}

	// The deadline covers the whole call, also the read of the answer.
	ctx, cancel := context.WithTimeout(ctx, timeoutOf(req))
	defer cancel()

	hr, err := http.NewRequestWithContext(ctx, req.Method, full.String(), bytes.NewReader(req.Body))
	if err != nil {
		return nil, fmt.Errorf("build the request: %w", err)
	}

	for k, v := range req.Header {
		hr.Header.Set(k, v)
	}

	resp, err := t.client.Do(hr)
	if err != nil {
		return nil, fmt.Errorf(
			"send the request: %w",
			tlspolicy.WrapHandshake(err, serverAddress(t.base), "--tls12-destinations"),
		)
	}

	limit := answerLimit(req)

	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return nil, fmt.Errorf("read the answer: %w", err)
	}

	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%w: the answer has more than %d bytes", errTransport, limit)
	}

	return &session.Response{Status: resp.StatusCode, Body: body, RetryAfter: retryAfter(resp.Header)}, nil
}

// maxRetryAfter caps the wait that a Retry-After header asks for. It is the
// shortest claim lease, so one wait never outlasts a lease. Defense in depth:
// the retry of the launcher caps the wait too.
const maxRetryAfter = runner.MinLease

// retryAfter returns the wait of the header Retry-After in seconds, capped at
// maxRetryAfter. A missing or negative value gives 0. A value that is too large
// to parse gives the cap.
func retryAfter(h http.Header) time.Duration {
	s, err := strconv.ParseInt(h.Get("Retry-After"), 10, 64)
	switch {
	case errors.Is(err, strconv.ErrRange) && s < 0:
		// ParseInt returns the lowest int64 for a negative value that overflows.
		return 0
	case errors.Is(err, strconv.ErrRange):
		return maxRetryAfter
	case err != nil || s < 0:
		return 0
	}

	// Compare in whole seconds before the multiplication, so that the product
	// cannot overflow time.Duration.
	if s > int64(maxRetryAfter/time.Second) {
		return maxRetryAfter
	}

	return time.Duration(s) * time.Second
}
