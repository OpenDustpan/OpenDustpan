package runnerproxysvc

import (
	"fmt"
	"io"
	"net"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// claimCALifetime is the lifetime of the CA that the job proxy of a claim
// makes for its inspect rules. The CA lives in the memory of the proxy only.
const claimCALifetime = 12 * time.Hour

// Config is the configuration of the job proxy of one claim.
type Config struct {
	// Assignment is the proxy assignment of the claim. It is required, and it
	// must have at least one proxy rule.
	Assignment protocol.ProxyAssignment
	// Upstream is the credential of the upstream proxy of the pool. It is nil
	// when the pool has no upstream proxy, or when that proxy needs none.
	Upstream *protocol.UpstreamCredentialResponse
	// Log is the job log. The job proxy writes the blocked line of each refused
	// request to it. It is required.
	Log io.Writer
	// Resolver resolves host names. Nil means the resolver of the system.
	Resolver proxy.Resolver

	// loopbackForTests lets the loopback addresses pass the outbound guard.
	// Only the tests set it.
	loopbackForTests bool
}

// Server is the job proxy of one claim. Build it with New.
type Server struct {
	core *proxy.Proxy
}

// New builds the job proxy of one claim from its assignment. It returns
// ErrNoRules when the assignment has no proxy rules: a unit with no proxy
// rules runs with no job proxy. It returns an error that wraps ErrAssignment
// for an assignment that it cannot apply, and the caller must then fail the
// claim before any step starts.
func New(cfg *Config) (*Server, error) {
	if !Needed(&cfg.Assignment) {
		return nil, ErrNoRules
	}

	guard, err := NewGuard(cfg.Assignment.AllowedRanges)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAssignment, err)
	}

	if cfg.loopbackForTests {
		guard.rules.LoopbackForTests = true
	}

	pc, blocked, err := coreConfig(cfg, guard)
	if err != nil {
		return nil, err
	}

	up, set, err := upstreamOf(cfg.Assignment.UpstreamURL, cfg.Upstream)
	if err != nil {
		return nil, err
	}

	var upstream *proxy.UpstreamProxy
	if set {
		upstream = &up
	}

	return newProxyServer(guard, &pc, blocked, upstream)
}

// coreConfig builds the configuration of the core of the job proxy.
func coreConfig(cfg *Config, guard Guard) (proxy.Config, *BlockedLog, error) {
	var none proxy.Config

	blocked, err := NewBlockedLog(cfg.Log)
	if err != nil {
		return none, nil, err
	}

	rendered, op, err := renderRules(&cfg.Assignment)
	if err != nil {
		return none, nil, err
	}

	pc := proxy.Config{
		Rendered: rendered, Operation: op, Job: "", Phase: "", Unit: cfg.Assignment.Unit,
		Egress: guard.rules, Credentials: nil, Trust: nil, SystemRoots: nil,
		Records: blocked, RecordBuffer: 0, RecordRetry: 0,
		Resolver: cfg.Resolver, CALifetime: claimCALifetime, Now: nil, Limits: proxy.Limits{
			HeaderTimeout: 0, HandshakeTimeout: 0, DialTimeout: 0, ResponseHeaderTimeout: 0,
			IdleTimeout: 0, MaxHeaderBytes: 0, MaxRequestBody: 0, MaxConnections: 0,
		},
	}

	return pc, blocked, nil
}

// newProxyServer builds the Server. It is the only way to build one, and it
// refuses a guard that is not set, so that no caller can make a dial path
// that skips the outbound guard: the dialer of the core is built inside the
// core from the rules of the guard, and no field of Server holds another one.
//
// With upstream set, the core opens each outbound connection through the
// upstream proxy of the pool; nil means a direct connection.
func newProxyServer(
	guard Guard, pc *proxy.Config, blocked *BlockedLog, upstream *proxy.UpstreamProxy,
) (*Server, error) {
	// Defense in depth: New builds the guard from the pool ranges and the core
	// checks each address too; this check stays so that a new caller of the
	// constructor cannot start a job proxy with no guard. It relies on neither.
	if !guard.set {
		return nil, ErrNoGuard
	}

	if blocked == nil {
		return nil, ErrNoLog
	}

	pc.Egress = guard.rules
	pc.Records = blocked

	var (
		core *proxy.Proxy
		err  error
	)

	if upstream != nil {
		core, err = proxy.NewWithUpstream(*pc, *upstream)
	} else {
		core, err = proxy.New(*pc)
	}

	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAssignment, err)
	}

	return &Server{core: core}, nil
}

// Serve serves the proxy protocol on l until Close or an error of l. Listen
// on the address that the Plan names, never on all addresses.
func (s *Server) Serve(l net.Listener) error {
	if err := s.core.Serve(l); err != nil {
		return fmt.Errorf("serve the job proxy: %w", err)
	}

	return nil
}

// Close stops the job proxy, closes each connection and flushes the blocked
// lines. After Close, a new request finds no listener: nothing falls back to a
// direct connection.
func (s *Server) Close() error {
	if err := s.core.Close(); err != nil {
		return fmt.Errorf("close the job proxy: %w", err)
	}

	return nil
}

// CACertificatePEM returns the PEM of the CA certificate of the claim. The
// tool of a step must trust it to use a proxy rule in mode inspect.
func (s *Server) CACertificatePEM() []byte {
	return s.core.CACertificatePEM()
}
