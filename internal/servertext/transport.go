package servertext

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// MaxAnswer is the largest answer body, in bytes, that a client command reads.
const MaxAnswer = 64 << 20

// ErrAnswerTooLarge is the read error of an answer body above MaxAnswer.
var ErrAnswerTooLarge = errors.New("the server answer is too large")

// Transport is an http.RoundTripper that removes the credentials of each
// request from its answer: the status text, the headers and the body. It does
// the same for the text of an error, because net/http quotes the bytes of an
// answer that it cannot read. A command that uses it cannot print these
// credentials from an answer.
type Transport struct {
	// Next sends the request.
	Next http.RoundTripper
	// Proxy returns the proxy of a request, whose password is a credential too.
	// Nil is no proxy.
	Proxy func(*http.Request) (*url.URL, error)
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	filter := t.filter(req)

	resp, err := t.Next.RoundTrip(req)
	if err != nil {
		return nil, filter.Error(err)
	}

	resp.Status = filter.Redact(resp.Status)

	for _, values := range resp.Header {
		for i, value := range values {
			values[i] = filter.Redact(value)
		}
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxAnswer+1))
	err = errors.Join(err, resp.Body.Close())

	if len(raw) > MaxAnswer {
		err = errors.Join(err, fmt.Errorf("%w: over %d bytes", ErrAnswerTooLarge, MaxAnswer))
	}

	body := filter.Redact(string(raw))
	if len(body) != len(raw) {
		resp.ContentLength = int64(len(body))
	}

	var reader io.Reader = strings.NewReader(body)
	if err != nil {
		reader = io.MultiReader(reader, failedReader{err: filter.Error(err)})
	}

	resp.Body = io.NopCloser(reader)

	return resp, nil
}

// filter returns the filter of the credentials that go out with req.
func (t *Transport) filter(req *http.Request) *Filter {
	filter := New()
	for _, name := range []string{"Authorization", "Proxy-Authorization"} {
		for _, value := range req.Header.Values(name) {
			filter.addHeader(value)
		}
	}

	filter.addUser(req.URL)

	if t.Proxy == nil {
		return filter
	}

	// An error here is an error of the round trip too, which reports it.
	if proxy, err := t.Proxy(req); err == nil {
		filter.addUser(proxy)
	}

	return filter
}

// addUser adds the credential that net/http makes from the user information of
// u.
func (f *Filter) addUser(u *url.URL) {
	if u == nil || u.User == nil {
		return
	}

	password, ok := u.User.Password()
	if !ok {
		return
	}

	var header http.Request

	header.Header = http.Header{}
	header.SetBasicAuth(u.User.Username(), password)
	f.addHeader(header.Header.Get("Authorization"))
}

// failedReader returns its error on each read.
type failedReader struct{ err error }

func (r failedReader) Read([]byte) (int, error) { return 0, r.err }

// redactedError is an error with a text that holds no credential. It keeps the
// cause for errors.Is and errors.As.
type redactedError struct {
	cause error
	text  string
}

func (e *redactedError) Error() string { return e.text }

func (e *redactedError) Unwrap() error { return e.cause }

// Error returns err with no credential in its text. An error with no
// credential comes back without a change.
func (f *Filter) Error(err error) error {
	text := err.Error()

	clean := f.Redact(text)
	if clean == text {
		return err
	}

	return &redactedError{cause: err, text: clean}
}
