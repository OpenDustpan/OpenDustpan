package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// maxProxyHandoff is the largest document that the proxy mode reads from its
// standard input.
const maxProxyHandoff = 1 << 20

// proxyModeName is the name of the proxy mode in the command line of the
// binary.
const proxyModeName = "proxy"

// The listener flags of the proxy mode: the address or the Unix socket that
// the job proxy of the claim listens on. The mode takes exactly one of them.
const (
	proxyListenFlag       = "--listen"
	proxyListenSocketFlag = "--listen-socket"
)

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

// proxySessionKey is the proxy session of the claim, as the coordinator hands it
// to the proxy mode. The mode sends the records of the requests with it.
type proxySessionKey struct {
	// Server is the URL of the server.
	Server string `json:"server"`
	ID     string `json:"id"`
	// Seed is the Ed25519 seed of the key of the session, in base64.
	Seed []byte `json:"seed"`
}

// proxyHandoff is the document that the coordinator writes to the standard
// input of the proxy mode: the assignment of the claim, the session
// credential of the proxy, the credential of the upstream proxy of the pool, and
// the proxy session. The document holds secrets, so the mode reads it once and never
// echoes a part of it.
type proxyHandoff struct {
	Assignment protocol.ProxyAssignment `json:"assignment"`
	Credential string                   `json:"credential"`
	Upstream   *proxyUpstream           `json:"upstream"`
	Session    proxySessionKey          `json:"session"`
}

// proxyUIDRefused reports whether the proxy mode refuses to run with the
// effective user ID euid. The job proxy runs as a user of its own, with no
// capability: a user with every capability is not a user of its own.
func proxyUIDRefused(euid int) bool {
	return euid == 0
}

// launchProxy parses the command line of the proxy mode and runs it. The
// mode takes one listener flag and optional TLS flags, and reads the handoff of the coordinator from
// its standard input.
func launchProxy(argv []string, stderr io.Writer, log *slog.Logger) launcher.ExitCode {
	opts, err := parseProxyArgv(argv)
	if err != nil {
		log.Error("read the command line", slog.Any("error", err))

		return launcher.ExitUsage
	}

	return proxyModeWith(opts, os.Stdin, stderr, log, nil)
}

// proxyOptions is the checked command line of the proxy mode. Exactly one of
// listen and socket is set.
type proxyOptions struct {
	listen string
	socket string
	policy tlspolicy.Policy
}

// parseProxyArgv checks the listener and policy of the proxy process.
func parseProxyArgv(argv []string) (proxyOptions, error) {
	if len(argv) < 2 || argv[1] != proxyModeName {
		return proxyOptions{}, fmt.Errorf("%w: the mode is not %s", launcher.ErrUsage, proxyModeName)
	}
	flags, err := launcher.ParseProxyFlags(argv[2:])
	if err != nil {
		return proxyOptions{}, fmt.Errorf("read the flags of the proxy mode: %w", err)
	}

	if flags.Socket != "" {
		if err = runnerproxysvc.CheckSocketPath(flags.Socket); err != nil {
			return proxyOptions{}, fmt.Errorf("%w: %s: %w", launcher.ErrUsage, proxyListenSocketFlag, err)
		}

		return proxyOptions{listen: "", socket: flags.Socket, policy: flags.TLS}, nil
	}

	ap, err := netip.ParseAddrPort(flags.Listen)
	if err != nil {
		return proxyOptions{}, fmt.Errorf("%w: %s is not an address and a port", launcher.ErrUsage, proxyListenFlag)
	}

	// A proxy that listens on each interface of the host serves the claims of
	// other runners too, so the address is never unspecified.
	if !ap.IsValid() || ap.Addr().IsUnspecified() {
		return proxyOptions{}, fmt.Errorf("%w: %s needs one address, not each address of the host",
			launcher.ErrUsage, proxyListenFlag)
	}

	return proxyOptions{listen: ap.String(), socket: "", policy: flags.TLS}, nil
}

// proxyModeWith runs the job proxy of one claim on the listener of opts. The
// coordinator starts this mode as a user of its own, outside the step
// sandbox. The mode writes one line with its bound address to stderr, so
// that the coordinator knows that the proxy is ready, and serves until it gets SIGTERM or SIGINT. A test gives a stop
// channel; a nil stop channel ends the mode on the signals only.
func proxyModeWith(
	opts proxyOptions, stdin io.Reader, stderr io.Writer, log *slog.Logger, stop <-chan struct{},
) launcher.ExitCode {
	if proxyUIDRefused(os.Geteuid()) {
		log.Error(refusalRoot)

		return launcher.ExitSandbox
	}

	srv, credential, code := buildClaimProxy(stdin, stderr, log, opts.policy)
	if code != launcher.ExitOK {
		return code
	}

	defer func() {
		if cerr := srv.Close(); cerr != nil {
			log.Error("close the job proxy", slog.Any("error", cerr))
		}
	}()

	ln, err := listenProxy(opts)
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
func buildClaimProxy(
	stdin io.Reader,
	stderr io.Writer,
	log *slog.Logger,
	policy tlspolicy.Policy,
) (*runnerproxysvc.Server,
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

	records, err := recordSender(&handoff, policy)
	if err != nil {
		log.Error("configure the connection for the records of the job proxy", slog.Any("error", err))

		return nil, "", launcher.ExitHandoff
	}

	srv, err := runnerproxysvc.New(&runnerproxysvc.Config{
		TLS: policy, Assignment: handoff.Assignment, Upstream: upstream, Records: records, Log: stderr, Resolver: nil,
	})
	if err != nil {
		log.Error("build the job proxy of the claim", slog.Any("error", err))

		return nil, "", launcher.ExitSandbox
	}

	return srv, handoff.Credential, launcher.ExitOK
}

// recordSender returns the sender of the records with the proxy session of the
// handoff. The server must be the one that the assignment names: a
// connection to that host makes the job proxy send the records that wait.
func recordSender(h *proxyHandoff, policy tlspolicy.Policy) (*runnerproxysvc.SessionSender, error) {
	if h.Session.ID == "" || len(h.Session.Seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%w: it holds no proxy session", errProxyHandoff)
	}

	tr, err := newTransport(h.Session.Server, policy)
	if err != nil {
		return nil, err
	}

	// The assignment has no port when it is 443.
	want := h.Assignment.ServerHost
	if !strings.Contains(want, ":") {
		want = net.JoinHostPort(want, "443")
	}

	if !strings.EqualFold(want, serverAddress(tr.base)) {
		return nil, fmt.Errorf("%w: the server of the session is not the server of the assignment", errProxyHandoff)
	}

	client := &session.Client{Server: h.Session.Server, Transport: tr, Release: release(), Now: nil, StepUser: nil}

	return runnerproxysvc.NewSessionSender(client, h.Session.ID, ed25519.NewKeyFromSeed(h.Session.Seed)), nil
}

// listenProxy binds the listener of the proxy on the socket or the address of
// the command line.
func listenProxy(opts proxyOptions) (net.Listener, error) {
	if opts.socket != "" {
		ln, err := runnerproxysvc.ListenSocket(context.Background(), opts.socket)
		if err != nil {
			return nil, fmt.Errorf("listen for the job proxy: %w", err)
		}

		return ln, nil
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(context.Background(), "tcp", opts.listen)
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

	// The decode also refuses a name that comes twice and data after the document.
	if err := json.Unmarshal(data, &h, json.RejectUnknownMembers(true)); err != nil {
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
