package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// tls12Setting is the flag that a refusal of TLS 1.2 names.
const tls12Setting = "--tls12-destinations"

// callError is the error of a call that got no usable answer. An error of
// net/http can hold text of the server or of a proxy, also the credential that
// a proxy sends back, so the text of a callError is one of the fixed texts of
// this file. It names a host only when the launcher itself chose the host.
//
// errors.Is and errors.As reach the cause. The type has no Unwrap method, and
// it holds the cause in a function: a log of the unwrapped error and a format
// verb that prints the fields cannot show the cause.
type callError struct {
	text  string
	cause func() error
}

// newCallError returns the callError with text for cause.
func newCallError(text string, cause error) *callError {
	return &callError{text: text, cause: func() error { return cause }}
}

// Error returns the fixed text.
func (e *callError) Error() string { return e.text }

// Is reports whether the cause matches target.
func (e *callError) Is(target error) bool { return errors.Is(e.cause(), target) }

// As finds target in the cause. A caller must not print what it finds.
func (e *callError) As(target any) bool { return errors.As(e.cause(), target) }

// errProxyStatus reports a proxy that answered with a status other than 200.
var errProxyStatus = errors.New("the proxy refused the connection")

// refuseProxyStatus is the OnProxyConnectResponse hook of the transport. It
// refuses each status of a proxy other than 200, and keeps only the number.
// Without it, net/http makes an error of the status text of the proxy.
//
// Defense in depth: describeCall gives each error of net/http a fixed text
// too; this check stays so that the status text never gets into an error. It
// does not rely on describeCall.
func refuseProxyStatus(_ context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
	switch res.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusProxyAuthRequired:
		return newCallError(
			"the proxy answered with the status 407: check the user and the password in HTTPS_PROXY", errProxyStatus,
		)
	default:
		return newCallError(fmt.Sprintf("the proxy answered with the status %d", res.StatusCode), errProxyStatus)
	}
}

// describeCall returns the callError of err, an error of net/http for a call
// or a dial to dest. For a nil error it returns nil.
func describeCall(err error, dest string) error {
	if err == nil {
		return nil
	}

	text := kindOf(err)

	if known, ok := errors.AsType[*callError](err); ok {
		text = known.text
	} else if refused := versionRefusal(err, dest); refused != nil {
		text, err = refused.Error(), refused
	}

	if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "proxyconnect" {
		text = "connect to the proxy: " + text
	}

	return newCallError(text, err)
}

// versionRefusal returns the refusal of tlspolicy for a handshake with dest
// that failed on the TLS version, or nil for another error.
//
// tlspolicy finds the failure in the text of the error. The text of an answer
// or of a certificate must not make the launcher advise a weaker TLS version,
// so tlspolicy gets only an alert or an error that crypto/tls wrote itself.
func versionRefusal(err error, dest string) error {
	own := remoteAlert(err)
	if own == nil {
		own = localTLSError(err)
	}

	refused := tlspolicy.WrapHandshake(own, dest, tls12Setting)
	if !errors.Is(refused, tlspolicy.ErrVersionRefused) {
		return nil
	}

	return refused
}

// localTLSError returns the error in err that crypto/tls wrote itself, or nil.
// The text of a certificate error can hold text of the certificate, so it is
// not one of them. An answer that holds "tls: " is not one either: net/http
// puts its own words before the text of an answer.
func localTLSError(err error) error {
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return nil
	}

	for ; err != nil; err = errors.Unwrap(err) {
		if errors.Unwrap(err) == nil && strings.HasPrefix(err.Error(), "tls: ") {
			return err
		}
	}

	return nil
}

// remoteAlert returns the TLS alert of the other side in err, or nil.
func remoteAlert(err error) error {
	for ; err != nil; err = errors.Unwrap(err) {
		if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "remote error" {
			return op
		}
	}

	return nil
}

// kindOf returns the fixed text for the kind of err. Text of the server or of
// a proxy can select one of the texts, but it never becomes a part of one.
func kindOf(err error) string {
	var dns *net.DNSError

	var timeout net.Error

	switch {
	case errors.Is(err, errRedirect):
		return errRedirect.Error()
	case errors.Is(err, context.Canceled):
		return "the call was canceled"
	case errors.As(err, &dns) && dns.IsNotFound:
		return "the DNS lookup found no such host"
	case errors.As(err, &dns):
		return "the DNS lookup failed"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "the call timed out"
	}

	if text := tlsKind(err); text != "" {
		return text
	}

	return connectionKind(err)
}

// tlsKind returns the fixed text for a TLS failure, or "" for another error.
func tlsKind(err error) string {
	var (
		authority x509.UnknownAuthorityError
		host      x509.HostnameError
		invalid   x509.CertificateInvalidError
		verify    *tls.CertificateVerificationError
		record    tls.RecordHeaderError
	)

	switch {
	case errors.As(err, &authority):
		return "the TLS certificate is from an unknown authority"
	case errors.As(err, &host):
		return "the TLS certificate is for another host"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return "the TLS certificate is expired or not yet valid"
	case errors.As(err, &verify):
		return "the TLS certificate is not valid"
	case errors.As(err, &record), errors.Is(err, http.ErrSchemeMismatch):
		return "the TLS handshake failed: the answer is not TLS"
	case remoteAlert(err) != nil:
		return "the TLS handshake failed: the other side refused it"
	case localTLSError(err) != nil:
		return "the TLS handshake failed"
	default:
		return ""
	}
}

// connectionKind returns the fixed text for a failure of the connection or of
// the answer.
func connectionKind(err error) string {
	var header textproto.ProtocolError

	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return "the connection was reset"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "the network has no route to the host"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection ended before the end of the answer"
	case errors.As(err, &header), strings.Contains(err.Error(), "malformed"):
		return "the server or the proxy sent a malformed answer"
	default:
		return "the HTTP exchange failed"
	}
}

// libraryLog is the output of the standard logger of the process. net/http
// writes bytes of an answer to that logger, for example of an answer that no
// call asked for. libraryLog writes one fixed line for each message instead,
// so that the message leaves a record and its text does not.
type libraryLog struct {
	log *slog.Logger
}

// Write implements io.Writer.
func (l libraryLog) Write(p []byte) (int, error) {
	l.log.Warn("a library wrote a log message; its text is not shown, because it can hold bytes of an answer",
		slog.Int("bytes", len(p)))

	return len(p), nil
}

// guardStandardLogger sends the standard logger of the process to libraryLog.
func guardStandardLogger(log *slog.Logger) {
	stdlog.SetOutput(libraryLog{log: log})
}
