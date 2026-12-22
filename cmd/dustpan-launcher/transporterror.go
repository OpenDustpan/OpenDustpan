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
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strings"
	"sync"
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
func refuseProxyStatus(ctx context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
	setConnecting(ctx, false)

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

// callTraceKey is the context key of the callTrace of a call.
type callTraceKey struct{}

// callTrace records how far one call came. net/http gives no such fact in its
// error, and the text of the error can be text of a proxy.
type callTrace struct {
	mu sync.Mutex
	// handshake is the error of the TLS handshake with the server through a
	// proxy, as crypto/tls gave it.
	handshake error
	// connecting is set from the CONNECT to the answer of the proxy.
	connecting bool
	// connected is set when the last try has a connection to the server.
	connected bool
}

// watch returns ctx with the trace of one call, and the trace.
func watch(ctx context.Context) (context.Context, *callTrace) {
	c := new(callTrace)
	hooks := new(httptrace.ClientTrace)
	hooks.TLSHandshakeDone = func(_ tls.ConnectionState, err error) { c.set(func() { c.handshake = err }) }
	// net/http can try again after a reused connection ended. Each try starts
	// here, so the facts of the last try do not describe the new one. The reset
	// is not in noteConnect: a dial can send its CONNECT after its call already
	// got another connection.
	hooks.GetConn = func(string) {
		c.set(func() { c.handshake, c.connecting, c.connected = nil, false, false })
	}
	hooks.GotConn = func(httptrace.GotConnInfo) { c.set(func() { c.connected = true }) }

	return httptrace.WithClientTrace(context.WithValue(ctx, callTraceKey{}, c), hooks), c
}

// set changes the trace under its lock: a dial can outlive its call.
func (c *callTrace) set(change func()) {
	c.mu.Lock()
	defer c.mu.Unlock()

	change()
}

// setConnecting records the start or the end of a CONNECT in the trace of ctx.
func setConnecting(ctx context.Context, on bool) {
	if c, ok := ctx.Value(callTraceKey{}).(*callTrace); ok {
		c.set(func() { c.connecting = on })
	}
}

// noteConnect is the GetProxyConnectHeader hook of the transport. net/http
// calls it before each CONNECT. It adds no header.
func noteConnect(ctx context.Context, _ *url.URL, _ string) (http.Header, error) {
	setConnecting(ctx, true)

	return http.Header{}, nil
}

// describe returns the callError of err, the error of the call that c traced.
func (c *callTrace) describe(err error, dest string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	e := describeCall(err, c.handshake, dest)

	// The proxy gave no answer to the CONNECT, and the call got no other
	// connection, so the failure is at the proxy.
	if c.connecting && !c.connected {
		return newCallError("connect through the proxy: "+e.Error(), e)
	}

	return e
}

// describeCall returns the callError of err, an error of net/http for a call
// or a dial to dest. handshake is the error of a TLS handshake with dest as
// crypto/tls gave it, or nil. For a nil err it returns nil.
func describeCall(err, handshake error, dest string) error {
	if err == nil {
		return nil
	}

	text := kindOf(err)

	if known, ok := errors.AsType[*callError](err); ok {
		text = known.text
	} else if errors.Is(err, handshake) {
		if refused := versionRefusal(handshake, dest); refused != nil {
			text, err = refused.Error(), refused
		} else if text == textOther {
			text = "the TLS handshake failed"
		}
	}

	return newCallError(nameProxy(text, err), err)
}

// nameProxy returns text with the name of the proxy step that failed, when
// net/http marks err as a failure of that step.
func nameProxy(text string, err error) string {
	op, ok := errors.AsType[*net.OpError](err)

	switch {
	case ok && op.Op == "proxyconnect":
		return "connect to the proxy: " + text
	case ok && op.Op == "socks connect" && text == textOther:
		return "connect through the SOCKS proxy: the SOCKS handshake failed"
	case ok && op.Op == "socks connect":
		return "connect through the SOCKS proxy: " + text
	default:
		return text
	}
}

// unsupportedVersion is the whole text of the error of crypto/tls for a server
// that selects a TLS version that the launcher did not offer.
var unsupportedVersion = regexp.MustCompile(`^tls: server selected unsupported protocol version [0-9a-f]{1,4}$`)

// versionAlert is the whole text of the TLS alert for the version.
const versionAlert = "tls: protocol version not supported"

// versionRefusal returns the refusal of tlspolicy for a handshake with dest
// that failed on the TLS version, or nil for another error. handshake comes
// from crypto/tls, never from net/http.
//
// tlspolicy finds the failure in a part of the text. The text of a certificate
// must not make the launcher advise a weaker TLS version, so versionRefusal
// takes only the whole text of the two errors of crypto/tls for the version. A
// call with no failed handshake has a nil handshake and gets no refusal.
func versionRefusal(handshake error, dest string) error {
	if handshake == nil {
		return nil
	}

	alert, ok := errors.AsType[*net.OpError](handshake)
	ok = ok && alert.Op == opAlert && alert.Err != nil && alert.Err.Error() == versionAlert

	if !ok && !unsupportedVersion.MatchString(handshake.Error()) {
		return nil
	}

	return tlspolicy.WrapHandshake(handshake, dest, tls12Setting)
}

// opAlert is the Op of the error of crypto/tls for an alert of the other side.
const opAlert = "remote error"

// textOther is the text for an error of no other kind.
const textOther = "the HTTP exchange failed"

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
		alert     *net.OpError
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
	case errors.As(err, &alert) && alert.Op == opAlert:
		return "the other side ended the connection with a TLS alert"
	default:
		return ""
	}
}

// connectionKind returns the fixed text for a failure of the connection or of
// the answer.
func connectionKind(err error) string {
	var dial *net.OpError

	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return "the connection was reset"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "the network has no route to the host"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection ended before the end of the answer"
	case strings.Contains(err.Error(), "malformed"):
		return "the other side sent a malformed answer"
	case errors.As(err, &dial) && dial.Op == "dial":
		return "the connection did not open"
	default:
		return textOther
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
