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

	"opendustpan.org/opendustpan/internal/callerror"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// errTransport reports a server URL that the launcher cannot use.
var errTransport = errors.New("the launcher cannot call the server")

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

// httpTransport sends the requests of the session over HTTPS. It is the only HTTP
// client of the launcher.
type httpTransport struct {
	base   *url.URL
	client *callerror.Client
	// once sends each request on a new connection, and closes it after the
	// answer.
	once *callerror.Client
	// stream is client with streamTimeout.
	stream *callerror.Client
	// download is client with no limit of its own: the context of the call ends it.
	download *callerror.Client
	// tr is the transport of client, stream and download, and onceTr is the one of
	// once.
	tr     *http.Transport
	onceTr *http.Transport
}

// newTransport returns the transport to the server at base, an https URL.
func newTransport(base string, policy tlspolicy.Policy) (*httpTransport, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%w: the server URL is not an https URL", errTransport)
	}

	tr, err := newTLSTransport(u, policy)
	if err != nil {
		return nil, err
	}

	once, err := newTLSTransport(u, policy)
	if err != nil {
		return nil, err
	}

	once.DisableKeepAlives = true

	// The clients follow no redirect: the proof of a request is for one path of
	// one server.
	return &httpTransport{
		base: u, client: callerror.NewClient(tr, callTimeout), once: callerror.NewClient(once, callTimeout),
		stream:   callerror.NewClient(tr, streamTimeout),
		download: callerror.NewClient(tr, 0), tr: tr, onceTr: once,
	}, nil
}

// newTLSTransport returns an HTTP transport to the server u with the minimum TLS versions
// of policy.
func newTLSTransport(u *url.URL, policy tlspolicy.Policy) (*http.Transport, error) {
	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("%w: the default HTTP transport has an unknown type", errTransport)
	}

	tr = tr.Clone()
	// After a CONNECT through a proxy, net/http uses this configuration for
	// the TLS connection to the server, so it has the minimum of the server.
	tr.TLSClientConfig = &tls.Config{MinVersion: policy.MinVersionFor(serverAddress(u))}
	tr.DialTLSContext = policyDialTLS(tr, policy)
	tr.OnProxyConnectResponse = callerror.RefuseProxyStatus

	// Without the ping, the transport uses a dead HTTP/2 connection for each
	// later call. Then no renewal arrives, and the launcher ends a step although
	// the server is reachable on a new connection.
	var http2 http.HTTP2Config
	if tr.HTTP2 != nil {
		http2 = *tr.HTTP2
	}

	http2.SendPingTimeout, http2.PingTimeout = pingAfter, pingTimeout
	tr.HTTP2 = &http2

	return tr, nil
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

// Do implements session.Transport. The text of each error is safe for a log.
func (t *httpTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	resp, err := t.call(ctx, req)
	if err != nil {
		// Defense in depth: the client gives safe errors, and the session client
		// leaves out an unsafe text. This layer does not rely on them, so that no
		// path through call gives another error.
		return nil, callerror.Safe(err)
	}

	return resp, nil
}

// Stream implements session.StreamTransport. The text of each error is safe for a
// log, also the text of an error of the sink.
func (t *httpTransport) Stream(ctx context.Context, req *session.StreamRequest) (*session.Response, error) {
	resp, err := t.transfer(ctx, req)
	if err != nil {
		// Defense in depth: see Do.
		return nil, callerror.Safe(err)
	}

	return resp, nil
}

// Download implements session.Downloader. The text of each error is safe for a log,
// also the text of an error of the writer.
func (t *httpTransport) Download(
	ctx context.Context, req *session.Request, w io.Writer, limit int64,
) (*session.Download, error) {
	got, err := t.fetch(ctx, req, w, limit)
	if err != nil {
		// Defense in depth: see Do.
		return nil, callerror.Safe(err)
	}

	return got, nil
}

// call is Do with the errors of each step.
func (t *httpTransport) call(ctx context.Context, req *session.Request) (*session.Response, error) {
	client := t.client
	if req.NewConn {
		client = t.once
	}

	resp, err := t.send(req, func(target string, header http.Header) (*http.Response, error) {
		// A *bytes.Reader: net/http can send it again when an idle connection ended.
		return client.Do(ctx, req.Method, target, header, bytes.NewReader(req.Body))
	})
	if err != nil {
		return nil, err
	}

	return readAnswer(resp)
}

// fetch is Download with the errors of each step. The limit of a call is too short for a
// large body, so only ctx ends this one.
func (t *httpTransport) fetch(
	ctx context.Context, req *session.Request, w io.Writer, limit int64,
) (*session.Download, error) {
	resp, err := t.send(req, func(target string, header http.Header) (*http.Response, error) {
		return t.download.Do(ctx, req.Method, target, header, bytes.NewReader(req.Body))
	})
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		answer, readErr := readAnswer(resp)
		if readErr != nil {
			return nil, readErr
		}

		return &session.Download{Response: *answer, Header: resp.Header.Get, Written: 0}, nil
	}

	n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return nil, fmt.Errorf("read the body: %w", err)
	}

	return &session.Download{
		Response: session.Response{Status: resp.StatusCode, Body: nil, RetryAfter: 0},
		Header:   resp.Header.Get, Written: n,
	}, nil
}

// transfer is Stream with the errors of each step.
func (t *httpTransport) transfer(ctx context.Context, req *session.StreamRequest) (*session.Response, error) {
	resp, err := t.send(&req.Request, func(target string, header http.Header) (*http.Response, error) {
		content := callerror.Content{Reader: req.Body, Size: req.Size}

		return t.stream.DoSized(ctx, req.Request.Method, target, header, content)
	})
	if err != nil {
		return nil, err
	}

	if req.Sink == nil || resp.StatusCode != http.StatusOK {
		return readAnswer(resp)
	}

	// The answer ends the copy at SinkMax bytes. One byte more shows a longer
	// answer, and it never reaches the sink.
	_, err = io.Copy(req.Sink, io.LimitReader(resp.Body, req.SinkMax))
	if err == nil {
		var extra int64

		if extra, err = io.CopyN(io.Discard, resp.Body, 1); errors.Is(err, io.EOF) {
			err = nil
		}

		if extra != 0 {
			err = callerror.TooLarge(req.SinkMax)
		}
	}

	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return nil, fmt.Errorf("read the answer: %w", err)
	}

	return &session.Response{Status: resp.StatusCode, Body: nil, RetryAfter: retryAfter(resp.Header)}, nil
}

// send gives the URL and the header of req to call, which sends the request.
func (t *httpTransport) send(
	req *session.Request, call func(target string, header http.Header) (*http.Response, error),
) (*http.Response, error) {
	// Defense in depth: the session client builds each path from the
	// protocol constants; this check stays so that a path never names
	// another host.
	if !strings.HasPrefix(req.Path, "/") || strings.HasPrefix(req.Path, "//") {
		return nil, callerror.NotSent(req.Path)
	}

	origin := url.URL{Scheme: t.base.Scheme, Host: t.base.Host}

	full, err := url.Parse(origin.String() + req.Path)
	if err != nil || full.Host != t.base.Host {
		return nil, callerror.NotSent(req.Path)
	}

	header := http.Header{}
	for k, v := range req.Header {
		header.Set(k, v)
	}

	resp, err := call(full.String(), header)
	if err != nil {
		return nil, fmt.Errorf("send the request: %w", t.namedVersion(err))
	}

	return resp, nil
}

// namedVersion returns the refusal of the TLS version when the handshake with the
// server behind a proxy failed on it, and else err. The text of err does not show
// that failure, because the client made it safe. With no proxy, and for the
// connection to the proxy, policyDialTLS names the failure.
func (t *httpTransport) namedVersion(err error) error {
	refused := tlspolicy.WrapHandshake(callerror.Handshake(err), serverAddress(t.base), "--tls12-destinations")
	if errors.Is(refused, tlspolicy.ErrVersionRefused) {
		return refused
	}

	return err
}

// readAnswer reads the body of resp into memory and closes it.
func readAnswer(resp *http.Response) (*session.Response, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return nil, fmt.Errorf("read the answer: %w", err)
	}

	if len(body) > maxAnswer {
		return nil, callerror.TooLarge(maxAnswer)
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
