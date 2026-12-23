package callerror

import (
	"io"
	"net/http"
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

// Do sends req. The caller closes the body of the answer.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, Safe(err)
	}

	resp.Body = &body{next: resp.Body}

	return resp, nil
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
