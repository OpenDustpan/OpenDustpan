package dustpan

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/defaultlog"
)

// peerText stands for the bytes of a peer.
const peerText = "fake-peer-bytes"

// TestTheLogOfTheHTTPServerShowsNoText checks that a line of net/http becomes a
// record of the logger of the server, with no text of the line.
func TestTheLogOfTheHTTPServerShowsNoText(t *testing.T) {
	t.Parallel()

	var (
		out bytes.Buffer
		lc  net.ListenConfig
		s   Server
	)

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil {
			t.Errorf("close the listener: %v", closeErr)
		}
	})

	s.logger = slog.New(slog.NewTextHandler(&out, nil))
	s.newHTTPServer(ln, nil).ErrorLog.Print("http2: invalid header: " + peerText)

	got := out.String()
	if strings.Contains(got, peerText) || !strings.Contains(got, defaultlog.Message) ||
		!strings.Contains(got, "library_line=default_log_internal_test.go:") {
		t.Errorf("record = %q, want the fixed message, the source line and no text", got)
	}
}

// TestServeLoggedKeepsThePanic checks that a panic of a handler has a record with
// the stack and the type, and not with the value, and that it stops the request.
func TestServeLoggedKeepsThePanic(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		value any
		logs  bool
	}{
		"text":  {peerText, true},
		"error": {io.ErrUnexpectedEOF, true},
		"abort": {http.ErrAbortHandler, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			got := panicOf(t, tc.value, slog.New(slog.NewTextHandler(&out, nil)))
			if err, ok := got.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
				t.Errorf("panic = %v, want http.ErrAbortHandler", got)
			}

			if strings.Contains(out.String(), peerText) {
				t.Errorf("the record holds the value of the panic: %s", out.String())
			}

			if logged := strings.Contains(out.String(), "default_log_internal_test.go"); logged != tc.logs {
				t.Errorf("record with a stack = %t, want %t: %s", logged, tc.logs, out.String())
			}
		})
	}
}

// panicOf serves one request whose handler panics with value, and returns the
// panic that leaves serveLogged.
func panicOf(t *testing.T, value any, log *slog.Logger) any {
	t.Helper()

	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(value) })
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	got := make(chan any, 1)

	func() {
		defer func() { got <- recover() }()

		serveLogged(t.Context(), httptest.NewRecorder(), req, handler, log)
	}()

	return <-got
}

// TestARequestThatPanicsHasARecord checks that the handler of the server gives a
// panic to serveLogged: the record has the ID that the answer header holds.
func TestARequestThatPanicsHasARecord(t *testing.T) {
	t.Parallel()

	var (
		out     bytes.Buffer
		callers requestCaller
		labels  labelSet
	)

	root := &rootMux{mux: http.NewServeMux(), patterns: nil, mounted: nil, labels: labels}
	handler := withRequestLog(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(peerText) }),
		requestAddr{resolver: nil, warns: nil}, slog.New(slog.NewTextHandler(&out, nil)), callers,
		requestMetrics{observed: nil, root: root, labels: nil},
	)
	rec := httptest.NewRecorder()

	func() {
		defer func() {
			if err, ok := recover().(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
				t.Errorf("panic = %v, want http.ErrAbortHandler", err)
			}
		}()

		handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", http.NoBody))
	}()

	id := strings.Join(rec.Header()[requestIDHeader], ",")
	if got := out.String(); id == "" || !strings.Contains(got, "request_id="+id) || strings.Contains(got, peerText) {
		t.Errorf("record = %q, want the request ID %q and no value of the panic", got, id)
	}
}
