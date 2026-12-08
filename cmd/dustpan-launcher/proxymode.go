package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"syscall"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// maxProxyHandoff is the largest document that the proxy mode reads from its
// standard input.
const maxProxyHandoff = 1 << 20

// proxyModeName is the name of the proxy mode in the command line of the
// binary.
const proxyModeName = "proxy"

// proxyListenFlag is the flag of the proxy mode: the address that the job
// proxy of the claim listens on.
const proxyListenFlag = "--listen"

// refusalRoot is the message of the refusal of the user of the process. The
// job proxy runs as a user of its own, with no capability: a user with every
// capability is not a user of its own.
const refusalRoot = "the job proxy of a claim runs as a user of its own, with no capability; it does not run as root"

// errProxyHandoff reports a document of the coordinator that the proxy mode
// cannot use. Its text holds no value of the document.
var errProxyHandoff = errors.New("the handoff of the job proxy is not valid")

// proxyUpstream is the credential of the upstream proxy of the pool, as the
// coordinator hands it to the proxy mode.
type proxyUpstream struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// proxyHandoff is the document that the coordinator writes to the standard
// input of the proxy mode: the assignment of the claim, the session
// credential of the proxy, and the credential of the upstream proxy of the
// pool. The document holds secrets, so the mode reads it once and never
// echoes a part of it.
type proxyHandoff struct {
	Assignment protocol.ProxyAssignment `json:"assignment"`
	Credential string                   `json:"credential"`
	Upstream   *proxyUpstream           `json:"upstream"`
}

// proxyUIDRefused reports whether the proxy mode refuses to run with the
// effective user ID euid. The job proxy runs as a user of its own, with no
// capability: a user with every capability is not a user of its own.
func proxyUIDRefused(euid int) bool {
	return euid == 0
}

// launchProxy parses the command line of the proxy mode and runs it. The
// mode takes --listen only, and reads the handoff of the coordinator from
// its standard input.
func launchProxy(argv []string, stderr io.Writer, log *slog.Logger) launcher.ExitCode {
	listen, err := parseProxyArgv(argv)
	if err != nil {
		log.Error("read the command line", slog.Any("error", err))

		return launcher.ExitUsage
	}

	return proxyModeWith(listen, os.Stdin, stderr, log, nil)
}

// parseProxyArgv parses the command line of the proxy mode: the program, the
// mode name, and --listen with the address and the port of the proxy. The
// mode takes that flag only: each other flag is a command line of another
// mode.
func parseProxyArgv(argv []string) (string, error) {
	if len(argv) < 2 || argv[1] != proxyModeName {
		return "", fmt.Errorf("%w: the mode is not %s", launcher.ErrUsage, proxyModeName)
	}

	rest := argv[2:]
	if len(rest) != 2 || rest[0] != proxyListenFlag || rest[1] == "" {
		return "", fmt.Errorf("%w: mode %s takes only %s with an address and a port",
			launcher.ErrUsage, proxyModeName, proxyListenFlag)
	}

	ap, err := netip.ParseAddrPort(rest[1])
	if err != nil {
		return "", fmt.Errorf("%w: %s is not an address and a port", launcher.ErrUsage, proxyListenFlag)
	}

	// The plan of the claim names the address of the proxy; a proxy that
	// listens on each interface of the host serves the claims of other
	// runners too, so the address is never unspecified.
	if !ap.IsValid() || ap.Addr().IsUnspecified() {
		return "", fmt.Errorf("%w: %s needs the address of the host on the network of the sandbox",
			launcher.ErrUsage, proxyListenFlag)
	}

	return ap.String(), nil
}

// proxyModeWith runs the job proxy of one claim on the address listen. The
// coordinator starts this mode as a user of its own, outside the step
// sandbox. The mode writes one line with its bound address to stderr, so
// that the coordinator can name the address in the environment of the
// sandbox, and serves until it gets SIGTERM or SIGINT. A test gives a stop
// channel; a nil stop channel ends the mode on the signals only.
func proxyModeWith(
	listen string, stdin io.Reader, stderr io.Writer, log *slog.Logger, stop <-chan struct{},
) launcher.ExitCode {
	if proxyUIDRefused(os.Geteuid()) {
		log.Error(refusalRoot)

		return launcher.ExitSandbox
	}

	srv, credential, code := buildClaimProxy(stdin, stderr, log)
	if code != launcher.ExitOK {
		return code
	}

	defer func() {
		if cerr := srv.Close(); cerr != nil {
			log.Error("close the job proxy", slog.Any("error", cerr))
		}
	}()

	ln, err := listenProxy(listen)
	if err != nil {
		log.Error("listen for the job proxy", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	// The stop comes before the coordinator reads the bound address, so the
	// signals are bound before the line is written.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)

	defer signal.Stop(sigs)

	log.Info("the job proxy of the claim listens", slog.String("addr", ln.Addr().String()))

	served := make(chan error, 1)

	go func() { served <- srv.Serve(ln, credential) }()

	return waitProxy(served, stop, sigs, ln, log)
}

// buildClaimProxy reads the handoff of the coordinator and builds the job
// proxy of the claim. It returns the exit code of a refusal, and the server
// and the session credential of an accepted document.
func buildClaimProxy(stdin io.Reader, stderr io.Writer, log *slog.Logger) (*runnerproxysvc.Server,
	string, launcher.ExitCode,
) {
	handoff, err := readProxyHandoff(stdin)
	if err != nil {
		log.Error("read the handoff of the job proxy", slog.Any("error", err))

		return nil, "", launcher.ExitHandoff
	}

	var upstream *protocol.UpstreamCredentialResponse
	if handoff.Upstream != nil {
		upstream = &protocol.UpstreamCredentialResponse{
			Username: handoff.Upstream.Username, Password: handoff.Upstream.Password,
		}
	}

	srv, err := runnerproxysvc.New(&runnerproxysvc.Config{
		Assignment: handoff.Assignment, Upstream: upstream, Log: stderr, Resolver: nil,
	})
	if err != nil {
		log.Error("build the job proxy of the claim", slog.Any("error", err))

		return nil, "", launcher.ExitSandbox
	}

	return srv, handoff.Credential, launcher.ExitOK
}

// listenProxy binds the listener of the proxy on the address of the command
// line.
func listenProxy(addr string) (net.Listener, error) {
	var lc net.ListenConfig

	ln, err := lc.Listen(context.Background(), "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen for the job proxy: %w", err)
	}

	return ln, nil
}

// waitProxy waits for the end of the serve, for a stop of the tests, or for
// SIGTERM and SIGINT. A stop closes the listener, waits for the serve and
// leaves the flush of the records to the caller.
func waitProxy(
	served <-chan error, stop <-chan struct{}, sigs <-chan os.Signal, ln net.Listener, log *slog.Logger,
) launcher.ExitCode {
	select {
	case err := <-served:
		if err != nil {
			log.Error("serve the job proxy", slog.Any("error", err))

			return launcher.ExitInternal
		}

		return launcher.ExitOK
	case <-sigs:
		return stopProxy(served, ln, log)
	case <-stop:
		return stopProxy(served, ln, log)
	}
}

// stopProxy closes the listener of the proxy, waits for the serve to end and
// answers the exit code of the mode.
func stopProxy(served <-chan error, ln net.Listener, log *slog.Logger) launcher.ExitCode {
	if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		log.Error("close the listener of the job proxy", slog.Any("error", err))
	}

	// The close above ends the serve with a closed-listener error. That error
	// is the stop that this function asked for, not a failure of the proxy.
	if err := <-served; err != nil && !errors.Is(err, net.ErrClosed) {
		log.Error("serve the job proxy", slog.Any("error", err))

		return launcher.ExitInternal
	}

	return launcher.ExitOK
}

// readProxyHandoff reads the document of the coordinator from stdin, with a
// limit on its size and a strict decode that refuses a field it does not
// know. The text of an error never holds a value of the document.
func readProxyHandoff(stdin io.Reader) (proxyHandoff, error) {
	var none proxyHandoff

	data, err := io.ReadAll(io.LimitReader(stdin, maxProxyHandoff+1))
	if err != nil {
		return none, fmt.Errorf("read the handoff: %w", err)
	}

	if len(data) > maxProxyHandoff {
		return none, fmt.Errorf("%w: it is longer than %d bytes", errProxyHandoff, maxProxyHandoff)
	}

	var h proxyHandoff

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&h); err != nil {
		return none, fmt.Errorf("%w: it is not a handoff", errProxyHandoff)
	}

	if h.Credential == "" {
		return none, fmt.Errorf("%w: it holds no session credential", errProxyHandoff)
	}

	if !runnerproxysvc.Needed(&h.Assignment) {
		return none, fmt.Errorf("%w: the assignment holds no proxy rule", errProxyHandoff)
	}

	if h.Upstream != nil && h.Assignment.UpstreamURL == "" {
		return none, fmt.Errorf("%w: it holds an upstream credential with no upstream proxy", errProxyHandoff)
	}

	return h, nil
}
