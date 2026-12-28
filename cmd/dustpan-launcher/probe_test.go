package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/runner/runneronly/sandboxroute"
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
		[]string{"HTTPS_PROXY=" + fakecred.URL("http", "claim", "credential", "10.20.0.1:3128", "")}, srv.URL, log,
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
			[]string{
				"https_proxy=" + fakecred.URL("http", "claim", "credential", "10.20.0.1:3128", ""),
			},
			"https://127.0.0.1:1",
			slog.New(slog.NewTextHandler(&b, nil)),
		)
		if code != launcher.ExitCode(sandboxroute.ExitNetworkNotIsolated) {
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
				[]string{"HTTPS_PROXY=" + fakecred.URL("http", "claim", "credential", "10.20.0.1:3128", "")}, tc.server,
				slog.New(slog.NewTextHandler(&b, nil)),
			)
			if code != launcher.ExitCode(sandboxroute.ExitNetworkNotIsolated) {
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

// TestRunModeStopsOnAFailedProbe checks that a probe that does not prove the
// isolation ends the claim with its exit code before the phase runs.
func TestRunModeStopsOnAFailedProbe(t *testing.T) {
	t.Parallel()

	called := false
	runPhase := func(context.Context, *run.Config) launcher.ExitCode {
		called = true

		return launcher.ExitOK
	}

	failed := func(*launcher.Args, *slog.Logger) launcher.ExitCode {
		return launcher.ExitCode(sandboxroute.ExitNetworkNotIsolated)
	}

	var messages strings.Builder

	log := slog.New(slog.NewTextHandler(&messages, nil))
	code := runModeWith(argsOf(t.TempDir()), log, run.NewLogMask(), runPhase, failed)

	if code != launcher.ExitCode(sandboxroute.ExitNetworkNotIsolated) {
		t.Errorf("runModeWith = %d, want %d", code, sandboxroute.ExitNetworkNotIsolated)
	}

	if called {
		t.Error("the phase ran after a probe that did not prove the isolation")
	}
}

// TestServerAddrPort is the table of the address that the probe dials: an IP
// address with its port (443 when the URL has none), and the refusal of a
// name and of a URL with no host.
func TestServerAddrPort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		server string
		want   string
		err    error
	}{
		{"ipv4, default port", "https://10.0.0.1", "10.0.0.1:443", nil},
		{"ipv4 with a port", "https://10.0.0.1:8443", "10.0.0.1:8443", nil},
		{"ipv6 with a port", "https://[::1]:8443", "[::1]:8443", nil},
		{"a name", "https://host.example", "", errServerName},
		{"no host", "https:///x", "", errServerAddr},
		{"not a URL", "://bad", "", errServerAddr},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := serverAddrPort(tt.server)
			if !errors.Is(err, tt.err) {
				t.Fatalf("serverAddrPort(%q) error = %v, want %v", tt.server, err, tt.err)
			}

			if got != tt.want {
				t.Errorf("serverAddrPort(%q) = %q, want %q", tt.server, got, tt.want)
			}
		})
	}
}
