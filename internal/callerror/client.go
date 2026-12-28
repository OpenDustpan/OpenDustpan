package callerror

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"
)

// Client is an HTTP client that returns only errors of Safe: from the call, and
// from the read and the close of the body. It follows no redirect.
type Client struct {
	http http.Client
}

// NewClient returns a Client that sends its requests through transport. timeout
// limits a call with the read of its body.
func NewClient(transport http.RoundTripper, timeout time.Duration) *Client {
	return &Client{http: http.Client{
		Transport: transport, Timeout: timeout, Jar: nil,
		CheckRedirect: func(*http.Request, []*http.Request) error { return ErrRedirect },
	}}
}

// Do sends a request with header to target, a URL. The caller closes the body of
// the answer. Do makes the request itself, because the error of net/http for a
// target that is no URL quotes it too: that error is ErrNotSent.
func (c *Client) Do(
	ctx context.Context, method, target string, header http.Header, content io.Reader,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, content)
	if err != nil {
		return nil, Safe(fmt.Errorf("%w: %w", ErrNotSent, err))
	}

	return c.send(req, header)
}

// Content is a body of Size bytes that net/http cannot measure, for example a part
// of a file.
type Content struct {
	Reader io.Reader
	Size   int64
}

// contentReader reads a Content for one request, and keeps its failure. Its errors wrap
// ErrContent, so that the failure of a file here does not look like a failure of the
// server.
type contentReader struct {
	next io.Reader
	// left is the number of bytes that next still has to give.
	left int64
	// failed is the failure. The transport can read the content after the
	// answer came, on another goroutine.
	failed atomic.Pointer[error]
}

// Read implements io.Reader. A content that ends before its size is a failure too.
func (c *contentReader) Read(p []byte) (int, error) {
	n, err := c.next.Read(p)
	c.left -= int64(n)

	switch err {
	case nil:
		return n, nil
	case io.EOF:
		if c.left <= 0 {
			return n, io.EOF
		}

		return n, c.fail(io.ErrUnexpectedEOF)
	default:
		return n, c.fail(err)
	}
}

// fail returns err as an ErrContent, and keeps it.
func (c *contentReader) fail(err error) error {
	err = fmt.Errorf("%w: %w", ErrContent, err)
	c.failed.Store(&err)

	return err
}

// failure returns the failure, or nil.
func (c *contentReader) failure() error {
	if err := c.failed.Load(); err != nil {
		return *err
	}

	return nil
}

// DoSized is Do for a Content. The request names its size. When the content failed
// before the answer came, DoSized returns an ErrContent and not the answer: a server
// that gets a broken body can answer 400, and net/http then gives either that answer
// or the error of the content.
func (c *Client) DoSized(
	ctx context.Context, method, target string, header http.Header, content Content,
) (*http.Response, error) {
	source := &contentReader{next: content.Reader, left: content.Size, failed: atomic.Pointer[error]{}}

	// A content with no byte must be http.NoBody: another reader with the length 0
	// has an unknown length.
	var body io.Reader = http.NoBody
	if content.Size != 0 {
		body = source
	}

	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, Safe(fmt.Errorf("%w: %w", ErrNotSent, err))
	}

	req.ContentLength = content.Size

	resp, err := c.send(req, header)

	// The reader keeps its failure before the server can see the broken body, so an
	// answer to that body never comes first.
	failure := source.failure()
	if failure == nil {
		return resp, err
	}

	if err == nil {
		failure = errors.Join(failure, resp.Body.Close())
	}

	return nil, Safe(failure)
}

// send sends req with a copy of header.
func (c *Client) send(req *http.Request, header http.Header) (*http.Response, error) {
	if header != nil {
		req.Header = header.Clone()
	}

	var phase connectPhase

	resp, err := c.http.Do(req.WithContext(phase.watch(req.Context())))
	if err != nil {
		if c.throughProxy(req) && phase.endedEarly(err) {
			err = fmt.Errorf("%w: %w", ErrProxyClosed, err)
		}

		// A call can take the connection of another call while its own dial still
		// runs. The handshake of that dial is not the failure of the call.
		if failed := phase.handshake.Load(); failed != nil && errors.Is(err, *failed) {
			err = &handshakeError{cause: err, handshake: *failed}
		}

		return nil, Safe(err)
	}

	// net/http does not ask CheckRedirect when it cannot send the body of a request
	// again: it returns the redirect as the answer.
	if redirects(resp.StatusCode) {
		return nil, Safe(errors.Join(ErrRedirect, resp.Body.Close()))
	}

	resp.Body = &body{next: resp.Body}

	return resp, nil
}

// redirects reports whether status is one of the redirects that net/http follows.
func redirects(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

// throughProxy reports whether the transport sends req through a proxy.
func (c *Client) throughProxy(req *http.Request) bool {
	tr, ok := c.http.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		return false
	}

	proxy, err := tr.Proxy(req)

	return err == nil && proxy != nil
}

// connectPhase records how far the connection of a call came. net/http gives the
// same io.EOF for a proxy that closes before its answer to the CONNECT and for a
// server that closes after the request.
type connectPhase struct {
	// server is true when the TLS handshake with the server started, or when the
	// connection was ready for the request.
	server atomic.Bool
	// handshake is the error of the TLS handshake that net/http made. It is atomic,
	// because net/http can end a dial after the call ended.
	handshake atomic.Pointer[error]
}

// handshakeError is the failure of a call after a failed TLS handshake.
type handshakeError struct{ cause, handshake error }

func (e *handshakeError) Error() string { return e.cause.Error() }

func (e *handshakeError) Unwrap() error { return e.cause }

// Handshake returns the error of the TLS handshake of net/http that ended a call of
// a Client, or nil. For a transport with its own TLS dial, that is the handshake with
// the server behind a proxy: the transport makes each other one itself. The text of
// the error is not safe: do not write it to a log.
func Handshake(err error) error {
	if failed, ok := errors.AsType[*handshakeError](err); ok {
		return failed.handshake
	}

	return nil
}

// watch returns ctx with a trace that sets p.
func (p *connectPhase) watch(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn:              nil,
		GotConn:              func(httptrace.GotConnInfo) { p.server.Store(true) },
		PutIdleConn:          nil,
		GotFirstResponseByte: nil,
		Got100Continue:       nil,
		Got1xxResponse:       nil,
		DNSStart:             nil,
		DNSDone:              nil,
		ConnectStart:         nil,
		ConnectDone:          nil,
		TLSHandshakeStart:    func() { p.server.Store(true) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err != nil {
				p.handshake.Store(&err)
			}
		},
		WroteHeaderField: nil,
		WroteHeaders:     nil,
		Wait100Continue:  nil,
		WroteRequest:     nil,
	})
}

// endedEarly reports whether err is the end of the connection before the client
// spoke to the server.
func (p *connectPhase) endedEarly(err error) bool {
	return !p.server.Load() && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF))
}

// body is the body of an answer with the errors of Safe.
type body struct{ next io.ReadCloser }

// Read implements io.Reader. It returns io.EOF as it is.
func (b *body) Read(p []byte) (int, error) {
	n, err := b.next.Read(p)

	// Only the plain io.EOF is the end of the body. An error that wraps it is a
	// failure, and the caller must not take it for a complete answer.
	if err == io.EOF {
		return n, io.EOF
	}

	return n, Safe(err)
}

// Close implements io.Closer.
func (b *body) Close() error { return Safe(b.next.Close()) }
