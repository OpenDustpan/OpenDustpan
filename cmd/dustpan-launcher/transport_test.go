package main

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func TestTransport(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(transportHandler))
	t.Cleanup(srv.Close)

	tr, err := newTransport(srv.URL, tlspolicy.Policy{})
	if err != nil {
		t.Fatalf("newTransport: %v", err)
	}

	tr.client.Transport = srv.Client().Transport

	resp, err := tr.Do(t.Context(), &session.Request{
		Method: http.MethodPost, Path: "/runner/v1/session/renew", Body: nil,
		Header: map[string]string{"Dustpan-Release": "0.0.1"}, NewConn: false,
	})
	if err != nil || resp.Status != http.StatusServiceUnavailable || resp.RetryAfter.Seconds() != 7 {
		t.Fatalf("Do = %+v, %v; want 503 with a wait of 7s", resp, err)
	}

	for _, path := range []string{"/big", "/redirect", "//elsewhere.example.com/x", "relative", "@evil/x"} {
		req := &session.Request{Method: http.MethodGet, Path: path, Body: nil, Header: nil, NewConn: false}
		if resp, err := tr.Do(t.Context(), req); err == nil {
			t.Errorf("Do(%q) = %+v, want an error", path, resp)
		}
	}

	for _, base := range []string{"http://dustpan.example.com", "dustpan.example.com", "https://"} {
		if _, err := newTransport(base, tlspolicy.Policy{}); err == nil {
			t.Errorf("newTransport(%q) = nil error", base)
		}
	}
}

// TestRetryAfterCap checks the wait that the transport reads from a
// Retry-After header. A wait above maxRetryAfter gives the cap, also a value
// that overflows the parser. A missing or negative value gives 0.
func TestRetryAfterCap(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(transportHandler))
	t.Cleanup(srv.Close)

	tr, err := newTransport(srv.URL, tlspolicy.Policy{})
	if err != nil {
		t.Fatalf("newTransport: %v", err)
	}

	tr.client.Transport = srv.Client().Transport

	cases := []struct {
		path string
		want time.Duration
	}{
		{"/retry/far", maxRetryAfter},
		{"/retry/overflow", maxRetryAfter},
		{"/retry/at-cap", maxRetryAfter},
		{"/retry/short", 5 * time.Second},
		{"/retry/negative", 0},
		{"/retry/negative-overflow", 0},
		{"/retry/bad", 0},
		{"/retry/none", 0},
	}

	for _, tc := range cases {
		resp, err := tr.Do(t.Context(), &session.Request{
			Method: http.MethodPost, Path: tc.path, Body: nil,
			Header: map[string]string{"Dustpan-Release": "0.0.1"}, NewConn: false,
		})
		if err != nil {
			t.Fatalf("Do(%q): %v", tc.path, err)
		}

		if resp.RetryAfter != tc.want {
			t.Errorf("Do(%q).RetryAfter = %s, want %s", tc.path, resp.RetryAfter, tc.want)
		}
	}
}

// retryHeader returns the Retry-After value of a path of TestRetryAfterCap,
// and whether the path is one of them. An empty value sends no header.
func retryHeader(path string) (string, bool) {
	switch path {
	case "/retry/far":
		return "86400", true
	case "/retry/overflow":
		return "99999999999999999999", true
	case "/retry/at-cap":
		return "30", true
	case "/retry/short":
		return "5", true
	case "/retry/negative":
		return "-5", true
	case "/retry/negative-overflow":
		return "-99999999999999999999", true
	case "/retry/bad":
		return "soon", true
	case "/retry/none":
		return "", true
	default:
		return "", false
	}
}

// transportHandler answers the paths of TestTransport: a redirect, an answer
// above the cap, and 503 with a Retry-After for a call with the release. The
// paths of TestRetryAfterCap answer 503 with the header of retryHeader.
func transportHandler(w http.ResponseWriter, r *http.Request) {
	if value, ok := retryHeader(r.URL.Path); ok {
		if value != "" {
			w.Header().Set("Retry-After", value)
		}

		w.WriteHeader(http.StatusServiceUnavailable)

		return
	}

	switch r.URL.Path {
	case "/redirect":
		http.Redirect(w, r, "https://elsewhere.example.com/", http.StatusFound)
	case "/big":
		if _, err := w.Write(bytes.Repeat([]byte("x"), maxAnswer+1)); err != nil {
			return
		}
	default:
		if r.Header.Get("Dustpan-Release") != "0.0.1" {
			w.WriteHeader(http.StatusBadRequest)

			return
		}

		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusServiceUnavailable)
	}
}

// TestTransportNewConn checks that a request with NewConn makes a new CONNECT
// through the job proxy, and that the next request does not use its connection.
// A server with HTTP/2 shares one connection between requests, so it has a case
// of its own.
func TestTransportNewConn(t *testing.T) {
	t.Parallel()

	for name, h2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tr, conns := countingTransport(t, h2)

			for i, step := range []struct {
				newConn bool
				want    int64
			}{{false, 1}, {false, 1}, {true, 2}, {true, 3}, {false, 3}} {
				resp, err := tr.Do(t.Context(), &session.Request{
					Method: http.MethodPost, Path: "/x", Body: nil, Header: nil, NewConn: step.newConn,
				})
				if err != nil || resp.Status != http.StatusNoContent || conns.Load() != step.want {
					t.Fatalf(
						"request %d = %+v, %v after %d connections, want 204 after %d",
						i,
						resp,
						err,
						conns.Load(),
						step.want,
					)
				}
			}
		})
	}
}

// countingTransport returns a transport to a test server, and the number of
// connections that the server got.
func countingTransport(t *testing.T, h2 bool) (*httpTransport, *atomic.Int64) {
	t.Helper()

	conns := new(atomic.Int64)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.EnableHTTP2 = h2
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	tr, err := newTransport(srv.URL, tlspolicy.Policy{})
	if err != nil {
		t.Fatal(err)
	}

	tr.client.Transport, tr.once.Transport = trusting(t, tr.client, srv), trusting(t, tr.once, srv)

	return tr, conns
}

// trusting returns the transport of c with the roots and the protocols of the
// client of srv. It keeps the use of connections of c.
func trusting(t *testing.T, c *http.Client, srv *httptest.Server) *http.Transport {
	t.Helper()

	own, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatal("the transport has an unknown type")
	}

	of, ok := srv.Client().Transport.(*http.Transport)
	if !ok {
		t.Fatal("the transport of the test server has an unknown type")
	}

	out := of.Clone()
	out.DisableKeepAlives = own.DisableKeepAlives

	return out
}
