package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/runnerroute"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// handlerOK is a handler of the probe tests: the probe reads the connection
// only, so any answer works.
func handlerOK() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

// TestProbeIsolation checks the probe of a proxied claim in the run mode: an
// environment with a proxy variable and a server whose connection opens ends
// the claim closed with the exit code 72 and the reason
// network-not-isolated, and an environment without a proxy variable runs no
// probe.
func TestProbeIsolation(t *testing.T) {
	t.Parallel()

	// A server that takes the connection, as a host with no drop rule does.
	srv := httptest.NewServer(handlerOK())
	t.Cleanup(srv.Close)

	var b strings.Builder

	log := slog.New(slog.NewTextHandler(&b, nil))

	code := probeIsolationWith(
		[]string{"HTTPS_PROXY=http://claim:credential@10.20.0.1:3128"}, srv.URL, log,
	)
	if code != launcher.ExitCode(72) {
		t.Fatalf("probeIsolationWith = %d, want 72", code)
	}

	out := b.String()

	if !strings.Contains(out, "network-not-isolated") {
		t.Errorf("the log = %q, want the reason network-not-isolated", out)
	}

	if strings.Contains(out, "credential") {
		t.Errorf("the log = %q, holds a credential", out)
	}

	t.Run("no proxy variable", func(t *testing.T) {
		t.Parallel()

		var b strings.Builder

		code := probeIsolationWith(nil, srv.URL, slog.New(slog.NewTextHandler(&b, nil)))
		if code != launcher.ExitOK || b.String() != "" {
			t.Errorf("probeIsolationWith = %d %q, want no probe", code, b.String())
		}
	})

	// A refusal is no proof of a drop: a host answered.
	t.Run("connection refused", func(t *testing.T) {
		t.Parallel()

		var b strings.Builder

		code := probeIsolationWith(
			[]string{"https_proxy=http://claim:credential@10.20.0.1:3128"}, "https://127.0.0.1:1",
			slog.New(slog.NewTextHandler(&b, nil)),
		)
		if code != launcher.ExitCode(runnerroute.ExitNetworkNotIsolated) {
			t.Errorf("probeIsolationWith = %d, want 72", code)
		}

		if b.String() == "" {
			t.Error("the refusal wrote no log line")
		}
	})
}

// TestProbeIsolationFailsClosed is the table of server URLs that the probe
// cannot dial. Each ends the claim closed with the reason network-not-isolated, the exit code 72 and a log
// line, and never lets the run go on. Guards under test: the host check and
// the IP check of serverAddrPort. Without them a URL with no host, or a host
// that is a name that the sandbox cannot resolve, would read as a drop.
func TestProbeIsolationFailsClosed(t *testing.T) {
	t.Parallel()

	cases := []struct{ name, server string }{
		{"empty", ""},
		{"no host", "https://:443"},
		{"not a URL", "://bad"},
		{"a name", "https://server.invalid:443"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var b strings.Builder

			code := probeIsolationWith(
				[]string{"HTTPS_PROXY=http://claim:credential@10.20.0.1:3128"}, tc.server,
				slog.New(slog.NewTextHandler(&b, nil)),
			)
			if code != launcher.ExitCode(runnerroute.ExitNetworkNotIsolated) {
				t.Errorf("probeIsolationWith(%q) = %d, want 72", tc.server, code)
			}

			if b.String() == "" {
				t.Error("the refusal wrote no log line")
			}

			if strings.Contains(b.String(), "credential") {
				t.Errorf("the log = %q, holds a credential", b.String())
			}
		})
	}
}
