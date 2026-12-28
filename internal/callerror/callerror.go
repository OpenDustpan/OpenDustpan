// Package callerror gives an outgoing HTTP call errors with a safe text.
//
// net/http quotes the bytes of an answer that it cannot read, and url.Error
// quotes the complete URL. Both can hold a secret that no mask knows. The text
// of an error of this package is a fixed text for the class of the failure. A
// failure of no known class gets a text that says so. The cause stays available
// for errors.Is and errors.As.
package callerror

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// Errors of a call that the client itself ended.
var (
	// ErrRedirect reports an answer that redirects. A Client follows no redirect.
	ErrRedirect = errors.New("the server answered a redirect")
	// ErrTooLarge reports an answer that is larger than the limit of the caller,
	// see TooLarge.
	ErrTooLarge = errors.New("the answer is larger than the limit")
	// ErrNotSent reports a request that the caller refused to send, see NotSent.
	ErrNotSent = errors.New("the request is not valid, so the client did not send it")
	// ErrProxyClosed reports a proxy that closed the connection before it answered
	// the CONNECT.
	ErrProxyClosed = errors.New("the proxy closed the connection before it answered the CONNECT")
	// ErrContent reports a Content that the client could not read. The fault is on
	// this side, not at the server.
	ErrContent = errors.New("the client could not read the content to send")
	// ErrProxyRefused reports a proxy that refused the CONNECT, see
	// RefuseProxyStatus.
	ErrProxyRefused = errors.New("the proxy refused the connection")
)

// ownError is an error that a caller of this package made from its own values.
// Safe keeps its text.
type ownError struct {
	kind error
	text string
}

func (e *ownError) Error() string { return e.text }

func (e *ownError) Unwrap() error { return e.kind }

// TooLarge returns an ErrTooLarge that names limit, in bytes.
func TooLarge(limit int64) error {
	return &ownError{kind: ErrTooLarge, text: ErrTooLarge.Error() + " of " + strconv.FormatInt(limit, 10) + " bytes"}
}

// NotSent returns an ErrNotSent that names path, the path of the request. It leaves
// out the query, which can hold a secret. path must be a value of the caller and
// never a value of an answer.
func NotSent(path string) error {
	path, _, _ = strings.Cut(path, "?")

	return &ownError{kind: ErrNotSent, text: ErrNotSent.Error() + ": the path " + strconv.Quote(path)}
}

// RefuseProxyStatus is a hook for http.Transport.OnProxyConnectResponse. It returns
// an ErrProxyRefused for each status other than 200, and the error names the number
// only. With no hook, net/http makes an error of the status text of the proxy, which
// can quote the request with the password of the proxy. Safe gives that error the
// text Unknown, which does not say what the proxy answered.
func RefuseProxyStatus(_ context.Context, _ *url.URL, _ *http.Request, answer *http.Response) error {
	text := "the proxy refused the connection with the status " + strconv.Itoa(answer.StatusCode)

	switch answer.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusProxyAuthRequired:
		return &ownError{kind: ErrProxyRefused, text: text + ": check the user and the password of the proxy"}
	default:
		return &ownError{kind: ErrProxyRefused, text: text}
	}
}

// Unknown is the text of a failure of no known class.
const Unknown = "the answer is not valid HTTP, or a proxy refused the connection; " +
	"the text of the error is left out, because it can hold bytes of the answer"

// Error is the failure of a call.
type Error struct {
	cause error
	text  string
}

// Safe returns err as an *Error, whose text holds no byte of the peer and no
// part of the URL. A nil err gives nil.
func Safe(err error) error {
	if err == nil {
		return nil
	}

	return &Error{cause: err, text: classText(err)}
}

// Error implements error.
func (e *Error) Error() string { return e.text }

// Format implements fmt.Formatter: it writes the text for each verb. With no such
// method, a verb that is not for texts writes the fields, and so the cause.
func (e *Error) Format(f fmt.State, verb rune) {
	text := e.text
	if verb == 'q' {
		text = strconv.Quote(text)
	}

	if _, err := io.WriteString(f, text); err != nil {
		// The package fmt keeps the error of the writer.
		return
	}
}

// SafeText returns the text of e. A caller that cannot import this package finds
// a safe error by this method.
func (e *Error) SafeText() string { return e.text }

// Unwrap returns the cause, for errors.Is and errors.As. Its text is not safe:
// do not write it to a log.
func (e *Error) Unwrap() error { return e.cause }

// classText returns the text of the class of err.
func classText(err error) string {
	// This text holds the configured address and the name of the setting.
	if text, ok := tlspolicy.RefusalText(err); ok {
		return text
	}

	if own, ok := errors.AsType[*ownError](err); ok {
		return own.text
	}

	for _, own := range []error{ErrRedirect, ErrTooLarge, ErrNotSent, ErrProxyClosed, ErrContent, ErrProxyRefused} {
		if errors.Is(err, own) {
			return own.Error()
		}
	}

	if errors.Is(err, context.Canceled) {
		return "the call was canceled"
	}

	if text, ok := tlsText(err); ok {
		return text
	}

	if op, ok := errors.AsType[*net.OpError](err); ok {
		return connectionText(op)
	}

	switch {
	case timedOut(err):
		return "the call timed out"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "the answer is cut off"
	case errors.Is(err, io.EOF):
		return "the server closed the connection with no answer"
	default:
		return Unknown
	}
}

// tlsText returns the text of a failure of TLS. The text of the cause can hold a
// name of the certificate or the first bytes of the answer.
func tlsText(err error) (string, bool) {
	if _, ok := errors.AsType[x509.SystemRootsError](err); ok {
		return "this machine cannot load its root certificates, so it cannot check the certificate of the server", true
	}

	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return "the server did not answer with TLS", true
	}

	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return "the certificate of the server is for another name", true
	}

	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return "the certificate of the server is from an unknown authority", true
	}

	if invalid, ok := errors.AsType[x509.CertificateInvalidError](err); ok && invalid.Reason == x509.Expired {
		return "the certificate of the server is expired or not yet valid", true
	}

	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return "the certificate of the server is not valid", true
	}

	return "", false
}

// connectionText returns the text of a failure of the connection: the operation
// from a fixed list, the parsed address and the reason of the operating system.
func connectionText(op *net.OpError) string {
	var text string

	switch op.Op {
	case "dial":
		text = "the connection to the server or the proxy failed"
	case "proxyconnect":
		text = "the connection to the proxy failed"
	case "remote error":
		// The peer selects the alert, so the text does not name it.
		return "the server ended the TLS connection with an alert"
	default:
		text = "the connection failed"
	}

	if addr, ok := op.Addr.(*net.TCPAddr); ok && addr != nil {
		ip, port := addr.AddrPort().Addr(), addr.AddrPort().Port()
		text += " (" + netip.AddrPortFrom(ip.Unmap(), port).String() + ")"
	}

	return text + reasonText(op)
}

// reasonText returns the reason of op with a colon before it, or an empty text.
func reasonText(op *net.OpError) string {
	if dns, ok := errors.AsType[*net.DNSError](op); ok {
		if dns.IsNotFound {
			return ": the name has no address"
		}

		return ": the name lookup failed"
	}

	if errno, ok := errors.AsType[syscall.Errno](op); ok {
		return ": " + errno.Error()
	}

	if timedOut(op) {
		return ": timed out"
	}

	return ""
}

// timedOut reports whether err is the end of a time limit.
func timedOut(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	limit, ok := errors.AsType[net.Error](err)

	return ok && limit.Timeout()
}
