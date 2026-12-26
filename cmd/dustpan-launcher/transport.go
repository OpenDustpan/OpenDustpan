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
	// maxAnswer is the largest body of an answer that the launcher reads.
	maxAnswer = protocol.MaxBody
	// streamTimeout is the longest time of one upload or download of a plan
	// part: 256 MiB at 300 KiB each second.
	streamTimeout = 15 * time.Minute
	// pingAfter and pingTimeout close an HTTP/2 connection that gives no answer.
	// Together they are shorter than the limit of one renewal.
	pingAfter   = 4 * time.Second
	pingTimeout = 4 * time.Second
)

// httpTransport sends the requests of the session over HTTPS.
type httpTransport struct {
	base   *url.URL
	client *http.Client
	// stream is client with streamTimeout.
	stream *http.Client
}

// newTransport returns the transport to the server at base, an https URL.
func newTransport(base string, policy tlspolicy.Policy) (*httpTransport, error) {
	u, err := url.Parse(base)
	// Defense in depth: the parser of the command line refuses the same URLs;
	// this check stays so that another caller cannot give a URL with a
	// credential. The error does not hold the URL, which can hold a password.
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, fmt.Errorf("%w: the server URL must be an https URL with a host and no user", errTransport)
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
	tr.GetProxyConnectHeader = noteConnect
	tr.OnProxyConnectResponse = refuseProxyStatus

	// Without the ping, the transport uses a dead HTTP/2 connection for each
	// later call. Then no renewal arrives, and the launcher ends a step although
	// the server is reachable on a new connection.
	var http2 http.HTTP2Config
	if tr.HTTP2 != nil {
		http2 = *tr.HTTP2
	}

	http2.SendPingTimeout, http2.PingTimeout = pingAfter, pingTimeout
	tr.HTTP2 = &http2

	newClient := func(timeout time.Duration) *http.Client {
		return &http.Client{
			Transport: tr, Timeout: timeout, Jar: nil,
			CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
		}
	}

	return &httpTransport{base: u, client: newClient(callTimeout), stream: newClient(streamTimeout)}, nil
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
			return nil, describeCall(err, err, addr)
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

// Do implements session.Transport. An error names the part of the call that
// failed and the kind of the failure. It never holds text of the server or of a
// proxy, or a credential: see callError.
func (t *httpTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	resp, err := t.send(ctx, t.client, req, bytes.NewReader(req.Body), int64(len(req.Body)))
	if err != nil {
		return nil, err
	}

	return t.readAnswer(resp)
}

// Stream implements session.StreamTransport.
func (t *httpTransport) Stream(ctx context.Context, req *session.StreamRequest) (*session.Response, error) {
	resp, err := t.send(ctx, t.stream, &req.Request, req.Body, req.Size)
	if err != nil {
		return nil, err
	}

	if req.Sink == nil || resp.StatusCode != http.StatusOK {
		return t.readAnswer(resp)
	}

	// The answer ends the copy at SinkMax bytes. One byte more shows a longer
	// answer, and it never reaches the sink. An error of the sink keeps its text:
	// it comes from this machine.
	answer := describedReader{body: resp.Body, addr: serverAddress(t.base)}

	_, err = io.Copy(req.Sink, io.LimitReader(answer, req.SinkMax))
	if err == nil {
		var extra int64

		if extra, err = io.CopyN(io.Discard, answer, 1); errors.Is(err, io.EOF) {
			err = nil
		}

		if extra != 0 {
			err = fmt.Errorf("%w: the answer has more than %d bytes", errTransport, req.SinkMax)
		}
	}

	if closeErr := resp.Body.Close(); closeErr != nil {
		err = errors.Join(err, describeCall(closeErr, nil, answer.addr))
	}

	if err != nil {
		return nil, fmt.Errorf("read the answer: %w", err)
	}

	return &session.Response{Status: resp.StatusCode, Body: nil, RetryAfter: retryAfter(resp.Header)}, nil
}

// describedReader reads the body of an answer. Its errors hold no text of the
// server or of a proxy.
type describedReader struct {
	body io.Reader
	addr string
}

// Read implements io.Reader.
func (r describedReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = describeCall(err, nil, r.addr)
	}

	return n, err
}

// send sends req with the body of size bytes through client. The body of req
// itself is not sent.
func (t *httpTransport) send(
	ctx context.Context, client *http.Client, req *session.Request, body io.Reader, size int64,
) (*http.Response, error) {
	// Defense in depth: the session client builds each path from the
	// protocol constants; this check stays so that a path never names
	// another host.
	if !strings.HasPrefix(req.Path, "/") || strings.HasPrefix(req.Path, "//") {
		return nil, fmt.Errorf("%w: the path is not a path of the server", errTransport)
	}

	origin := url.URL{Scheme: t.base.Scheme, Host: t.base.Host}

	full, err := url.Parse(origin.String() + req.Path)
	if err != nil || full.Host != t.base.Host {
		return nil, fmt.Errorf("%w: the path is not a path of the server", errTransport)
	}

	ctx, trace := watch(ctx)

	// A body with no byte must be http.NoBody: another reader with the length 0
	// has an unknown length.
	if size == 0 {
		body = http.NoBody
	}

	hr, err := http.NewRequestWithContext(ctx, req.Method, full.String(), body)
	if err != nil {
		return nil, fmt.Errorf("build the request: %w", newCallError("the method or the URL is not valid", err))
	}

	hr.ContentLength = size

	for k, v := range req.Header {
		hr.Header.Set(k, v)
	}

	resp, err := client.Do(hr)
	if err != nil {
		return nil, fmt.Errorf("send the request: %w", trace.describe(err, serverAddress(t.base)))
	}

	return resp, nil
}

// readAnswer reads the body of resp into memory and closes it.
func (t *httpTransport) readAnswer(resp *http.Response) (*session.Response, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return nil, fmt.Errorf("read the answer: %w", describeCall(err, nil, serverAddress(t.base)))
	}

	if len(body) > maxAnswer {
		return nil, fmt.Errorf("%w: the answer has more than %d bytes", errTransport, maxAnswer)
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
