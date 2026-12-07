package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

	t.Run("connection refused", func(t *testing.T) {
		t.Parallel()

		var b strings.Builder

		code := probeIsolationWith(
			[]string{"https_proxy=http://claim:credential@10.20.0.1:3128"}, "https://127.0.0.1:1", log,
		)
		if code != launcher.ExitOK {
			t.Errorf("probeIsolationWith = %d, want the run to go on", code)
		}

		if b.String() != "" {
			t.Errorf("the log = %q, want empty for an isolated claim", b.String())
		}
	})
}
