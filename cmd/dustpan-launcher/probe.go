package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/runneronly/sandboxroute"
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
		return notProved(log, "read the address of the server", err)
	}

	res, err := sandboxroute.Probe(context.Background(), addr, sandboxroute.ProbeLimit)
	if err != nil {
		return notProved(log, "run the isolation probe", err)
	}

	if res.Isolated {
		return launcher.ExitOK
	}

	log.Error("the sandbox has a direct route to the server, so it is not isolated; run no step",
		slog.String("reason", sandboxroute.ReasonNetworkNotIsolated),
		slog.Int("exit_code", sandboxroute.ExitNetworkNotIsolated))

	return launcher.ExitCode(sandboxroute.ExitNetworkNotIsolated)
}

// notProved fails closed for a probe that could not prove the drop: the
// claim ends with the reason network-not-isolated and the exit code 72, as for
// an open connection, and the log line says why. The text of err holds no
// credential.
func notProved(log *slog.Logger, what string, err error) launcher.ExitCode {
	log.Error("the isolation is not proved, so no step runs",
		slog.String("failed", what),
		slog.Any("error", err),
		slog.String("reason", sandboxroute.ReasonNetworkNotIsolated),
		slog.Int("exit_code", sandboxroute.ExitNetworkNotIsolated))

	return launcher.ExitCode(sandboxroute.ExitNetworkNotIsolated)
}

// serverAddrPort returns the IP address and the port of an https URL of the
// server, with 443 for a URL that names no port. The probe dials an address
// and never resolves a name: in a sandbox with a drop of other packets a
// lookup fails, and that failure would read as a drop. So the host of the
// URL is an IP address. A host that is a name is refused, and the claim
// fails closed instead of passing on an unproved isolation.
func serverAddrPort(server string) (string, error) {
	u, err := url.Parse(server)
	// Defense in depth: the IP address check below refuses an empty host
	// too. This check stays so that a change of that check cannot let a URL
	// with no host reach the dial. It does not rely on the IP address check.
	if err != nil || u.Hostname() == "" {
		return "", errServerAddr
	}

	if _, perr := netip.ParseAddr(u.Hostname()); perr != nil {
		return "", errServerName
	}

	port := u.Port()
	if port == "" {
		port = "443"
	}

	return net.JoinHostPort(u.Hostname(), port), nil
}

// errServerAddr reports a server URL with no host.
var errServerAddr = errors.New("the server URL names no host")

// errServerName reports a server URL whose host is a name and not an IP
// address, so that the probe has nothing to dial that proves the drop.
var errServerName = errors.New(
	"the server URL names a host that is not an IP address, so the isolation cannot be proved",
)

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
