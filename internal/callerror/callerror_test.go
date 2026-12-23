package callerror_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/callerror"
	"opendustpan.org/opendustpan/internal/callerror/callerrortest"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// TestClientErrorsHoldNoByteOfThePeer calls each hostile peer with the secret in
// the URL too.
func TestClientErrorsHoldNoByteOfThePeer(t *testing.T) {
	t.Parallel()

	callerrortest.Run(t, func(t *testing.T, peer *callerrortest.Peer) string {
		t.Helper()

		tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: peer.Roots}}
		t.Cleanup(tr.CloseIdleConnections)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, peer.URL+"/?token="+peer.Secret, nil)
		if err != nil {
			t.Fatal(err)
		}

		resp, err := callerror.NewClient(tr, time.Minute).Do(req)
		if err != nil {
			return err.Error()
		}

		// No join here: the error of the body itself must be safe.
		_, err = io.Copy(io.Discard, resp.Body)
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("close the body: %v", closeErr)
		}

		if err == nil {
			t.Fatal("the read of the body gives no error")
		}

		return err.Error()
	})
}

// failingBody is a body whose read and close fail with err.
type failingBody struct{ err error }

func (b failingBody) Read([]byte) (int, error) { return 0, b.err }

func (b failingBody) Close() error { return b.err }

// oneAnswer is a transport with one answer.
type oneAnswer struct{ body io.ReadCloser }

func (a oneAnswer) RoundTrip(req *http.Request) (*http.Response, error) {
	var resp http.Response

	resp.StatusCode, resp.Body, resp.Request = http.StatusOK, a.body, req

	return &resp, nil
}

// TestTheBodyGivesSafeErrors checks the read and the close alone. A body that
// ends with an error that wraps io.EOF is not complete.
func TestTheBodyGivesSafeErrors(t *testing.T) {
	t.Parallel()

	secret := rand.Text()

	for name, cause := range map[string]error{
		"unknown": &quoting{secret, nil}, "wraps EOF": &quoting{secret, io.EOF},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://dustpan.example.com", nil)
		if err != nil {
			t.Fatal(err)
		}

		resp, err := callerror.NewClient(oneAnswer{failingBody{cause}}, time.Minute).Do(req)
		if err != nil {
			t.Fatal(err)
		}

		_, readErr := io.ReadAll(resp.Body)
		for part, got := range map[string]error{"read": readErr, "close": resp.Body.Close()} {
			if got == nil || !errors.Is(got, cause) || callerrortest.Holds(got.Error(), secret) {
				t.Errorf("%s: %s = %v, want a safe error with the cause", name, part, got)
			}
		}
	}
}

// quoting is an error with a secret in its text.
type quoting struct {
	secret string
	kind   error
}

func (e *quoting) Error() string { return "malformed answer " + e.secret }

func (e *quoting) Unwrap() error { return e.kind }

// timeoutError is a net.Error for the end of a time limit.
type timeoutError struct{ quoting }

func (*timeoutError) Timeout() bool   { return true }
func (*timeoutError) Temporary() bool { return true }

// TestSafeTexts gives an error of each class with a secret in each field that the
// class can hold, below a url.Error with the secret in its URL.
func TestSafeTexts(t *testing.T) {
	t.Parallel()

	secret := rand.Text()
	quoted := func(kind error) error { return &quoting{secret, kind} }
	addr := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 443, Zone: ""}
	op := func(name string, inner error) error {
		return &net.OpError{Op: name, Net: secret, Source: nil, Addr: addr, Err: inner}
	}

	var leaf x509.Certificate

	leaf.DNSNames = []string{secret}

	for name, tc := range map[string]struct {
		cause error
		want  string
	}{
		"unknown":    {quoted(nil), callerror.Unknown},
		"redirect":   {quoted(callerror.ErrRedirect), "the server answered a redirect"},
		"too large":  {quoted(callerror.ErrTooLarge), "the answer is larger than the limit"},
		"not sent":   {quoted(callerror.ErrNotSent), "the request is not valid, so the client did not send it"},
		"canceled":   {quoted(context.Canceled), "the call was canceled"},
		"deadline":   {quoted(context.DeadlineExceeded), "the call timed out"},
		"timeout":    {&timeoutError{quoting{secret, nil}}, "the call timed out"},
		"cut off":    {quoted(io.ErrUnexpectedEOF), "the answer is cut off"},
		"no answer":  {quoted(io.EOF), "the server closed the connection with no answer"},
		"TLS record": {tls.RecordHeaderError{Msg: secret, RecordHeader: [5]byte{}, Conn: nil}, "the server did not answer with TLS"},
		"TLS version": {
			tlspolicy.WrapHandshake(
				fmt.Errorf("tls: protocol version not supported: %w", quoted(nil)), "server.example:443", "--setting"),
			"TLS handshake with server.example:443: TLS 1.2 is not allowed for this destination: " +
				"set --setting server.example:443",
		},
		"certificate name": {
			x509.HostnameError{Certificate: &leaf, Host: secret}, "the certificate of the server is for another name",
		},
		"certificate authority": {
			x509.UnknownAuthorityError{Cert: &leaf}, "the certificate of the server is from an unknown authority",
		},
		"certificate time": {
			x509.CertificateInvalidError{Cert: &leaf, Reason: x509.Expired, Detail: secret},
			"the certificate of the server is expired or not yet valid",
		},
		"certificate": {
			&tls.CertificateVerificationError{UnverifiedCertificates: nil, Err: quoted(nil)},
			"the certificate of the server is not valid",
		},
		"refused": {
			op("dial", os.NewSyscallError(secret, syscall.ECONNREFUSED)),
			"the connection to the server or the proxy failed (192.0.2.1:443): connection refused",
		},
		"no name": {
			op("dial", &net.DNSError{
				UnwrapErr: nil, Err: secret, Name: secret, Server: secret, IsTimeout: false, IsTemporary: false,
				IsNotFound: true,
			}), "the connection to the server or the proxy failed (192.0.2.1:443): the name has no address",
		},
		"name lookup": {
			op("dial", &net.DNSError{
				UnwrapErr: nil, Err: secret, Name: secret, Server: secret, IsTimeout: false, IsTemporary: false,
				IsNotFound: false,
			}), "the connection to the server or the proxy failed (192.0.2.1:443): the name lookup failed",
		},
		"proxy": {op("proxyconnect", quoted(nil)), "the connection to the proxy failed (192.0.2.1:443)"},
		"alert": {op("remote error", quoted(nil)), "the server ended the TLS connection with an alert"},
		"read timeout": {
			op("read", &timeoutError{quoting{secret, nil}}), "the connection failed (192.0.2.1:443): timed out",
		},
		"unknown operation": {op(secret, quoted(nil)), "the connection failed (192.0.2.1:443)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			whole := &url.Error{Op: "Get", URL: "https://user:" + secret + "@example.com/?token=" + secret, Err: tc.cause}

			got := callerror.Safe(whole)
			if got == nil || got.Error() != tc.want {
				t.Fatalf("Safe = %v, want %q", got, tc.want)
			}

			if again := callerror.Safe(fmt.Errorf("%s: %w", secret, got)); again.Error() != tc.want {
				t.Errorf("Safe of a wrapped safe error = %v, want %q", again, tc.want)
			}

			if found, ok := errors.AsType[*url.Error](got); !ok || found != whole {
				t.Error("the cause is not available")
			}
		})
	}

	if err := callerror.Safe(nil); err != nil {
		t.Errorf("Safe(nil) = %v, want nil", err)
	}
}

// valueCause is a cause that is a struct and no pointer: a verb that writes the
// fields of the error around it would write its fields too.
type valueCause struct{ Secret string }

func (e valueCause) Error() string { return e.Secret }

// TestNoWriterReachesTheCause writes a safe error in each way in which a caller
// can write it, alone and below other errors.
func TestNoWriterReachesTheCause(t *testing.T) {
	t.Parallel()

	secret := rand.Text()
	safe := callerror.Safe(valueCause{secret})

	var out bytes.Buffer

	for name, err := range map[string]error{
		"alone": safe, "wrapped": fmt.Errorf("ask for the token: %w", safe),
		"joined": errors.Join(io.ErrClosedPipe, safe), "two": fmt.Errorf("%w: %w", io.ErrClosedPipe, safe),
	} {
		for _, verb := range []string{"%v", "%+v", "%s", "%q", "%x", "%d"} {
			fmt.Fprintf(&out, "%s "+verb+"\n", name, err)
		}

		for _, h := range []slog.Handler{slog.NewTextHandler(&out, nil), slog.NewJSONHandler(&out, nil)} {
			l := slog.New(h)
			l.Info("x", slog.Any("error", err), slog.Group("g", slog.Any("error", err)))
			l.Info("x", slog.Any("errors", []error{err}), slog.Any("in a struct", struct{ Err error }{err}))
		}

		log.New(&out, "", 0).Println(err, []error{err})
	}

	fmt.Fprintf(&out, "%#v %#v %d\n", safe, struct{ Err error }{safe}, struct{ Err error }{safe})

	if raw, err := json.Marshal(safe); err != nil {
		t.Error(err)
	} else {
		out.Write(raw)
	}

	if got := out.String(); callerrortest.Holds(got, secret) || !strings.Contains(got, callerror.Unknown) {
		t.Errorf("a writer reaches the cause: %s", got)
	}

	if !errors.Is(safe, valueCause{secret}) {
		t.Error("the cause is not available")
	}
}
