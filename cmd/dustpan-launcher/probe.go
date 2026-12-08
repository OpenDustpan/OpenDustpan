package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"

	"opendustpan.org/opendustpan/internal/runnerroute"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// probeIsolation runs the isolation probe of a proxied claim: it opens one
// direct connection to the server, with the limit of the probe. A connection
// that opens means the sandbox of the claim has a route around the job
// proxy, so the launcher runs no step and ends the claim closed with the
// reason network-not-isolated and the exit code 72. A claim whose
// environment holds no proxy variable is not proxied: its launcher runs no
// probe, and its sandbox behaves as it does without rules.
func probeIsolation(args *launcher.Args, log *slog.Logger) launcher.ExitCode {
	return probeIsolationWith(os.Environ(), args.Server, log)
}

// probeIsolationWith is probeIsolation with the environment as a parameter,
// so that a test gives one.
func probeIsolationWith(environ []string, server string, log *slog.Logger) launcher.ExitCode {
	if !hasProxyEnv(environ) {
		return launcher.ExitOK
	}

	addr, err := serverAddrPort(server)
	if err != nil {
		log.Error("read the address of the server", slog.Any("error", err))

		return launcher.ExitUsage
	}

	res, err := runnerroute.Probe(context.Background(), addr, runnerroute.ProbeLimit)
	if err != nil {
		log.Error("run the isolation probe", slog.Any("error", err))

		return launcher.ExitInternal
	}

	if res.Isolated {
		return launcher.ExitOK
	}

	log.Error("the sandbox has a direct route to the server, so it is not isolated; run no step",
		slog.String("reason", runnerroute.ReasonNetworkNotIsolated),
		slog.Int("exit_code", runnerroute.ExitNetworkNotIsolated))

	return launcher.ExitCode(runnerroute.ExitNetworkNotIsolated)
}

// serverAddrPort returns the address and the port of an https URL of the
// server, with 443 for a URL that names no port.
func serverAddrPort(server string) (string, error) {
	u, err := url.Parse(server)
	if err != nil || u.Hostname() == "" {
		return "", errServerAddr
	}

	port := u.Port()
	if port == "" {
		port = "443"
	}

	return net.JoinHostPort(u.Hostname(), port), nil
}

// errServerAddr reports a server URL with no host.
var errServerAddr = errors.New("the server URL names no host")

// hasProxyEnv reports whether environ holds one of the four proxy variables.
// The launcher of a claim whose unit has no proxy rules gets none, and runs
// no probe and no route: its sandbox behaves as it does without rules.
func hasProxyEnv(environ []string) bool {
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if name == "HTTP_PROXY" || name == "HTTPS_PROXY" || name == "http_proxy" || name == "https_proxy" {
			return true
		}
	}

	return false
}
