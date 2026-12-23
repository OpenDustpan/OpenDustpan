// Package gitfetch is the adapter of the port source.Fetcher: it gets the
// code of one commit from the Git host of a forge connection as a raw git
// pack, with the client of the package gitwire.
//
// Every request of a fetch goes through an HTTP client that checks the
// resolved address of each connection against the outbound address rules of
// the Git hosts and that follows no redirect. The adapter sends the token of
// a forge connection only to the git address that the Forge port gives for
// the repository. It writes an audit entry for each fetch that a rule
// refuses.
package gitfetch

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/egress/egresshttp"
	"opendustpan.org/opendustpan/internal/gitwire"
	"opendustpan.org/opendustpan/internal/logtext"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// DefaultTimeout is the longest time of one fetch of an adapter that sets
// none.
const DefaultTimeout = 30 * time.Minute

// ErrConnection reports a fetch that got no answer from the Git host: the
// name did not resolve, no connection opened, the TLS handshake failed, or
// the outbound address rules refused the resolved address. The text is the
// same for each cause, so that a person who sets a repository address cannot
// learn from a job which names resolve to a private address. The log of the
// server names the cause, and the audit entry of a refusal names the host. The durable fetch retries
// the error.
var ErrConnection = errors.New("the connection to the Git host failed")

// Connections opens the forge connection of a namespace. The service of the
// package forge implements it.
type Connections interface {
	// Open returns the Forge of the connection id of ns. e is the entry of
	// the caller for the audit of a refusal. It returns an error that wraps
	// forge.ErrConnectionNotFound, forge.ErrAuth or forge.ErrUnavailable.
	Open(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (forge.Forge, error)
}

// Namespaces reads a namespace, for the fence of an audit entry.
type Namespaces interface {
	// GetNamespace returns the namespace name, or namespace.ErrNotFound.
	GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// Auditor appends an audit entry. The audit store implements it.
type Auditor interface {
	// Append appends e to the audit log of its namespace, with the fence.
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

// Config holds the dependencies and the limits of an Adapter.
type Config struct {
	Connections Connections
	Namespaces  Namespaces
	Audit       Auditor
	// Rules are the outbound address rules of the Git hosts.
	Rules egress.Rules
	// TLS is the TLS version policy of the server for outgoing connections.
	TLS tlspolicy.Policy
	// RootCAs holds the certificate authorities that the adapter trusts.
	// Nil means the system roots.
	RootCAs *x509.CertPool
	// Resolver answers the name lookups. Nil means the system resolver. A
	// test sets it.
	Resolver *net.Resolver
	// Timeout is the longest time of one fetch. Zero means DefaultTimeout.
	Timeout time.Duration
	// IdleTimeout is the longest time with no byte from the Git host. Zero
	// means gitwire.DefaultIdleTimeout.
	IdleTimeout time.Duration
	// MaxPack is the largest pack in bytes. Zero means source.MaxPack. New
	// refuses a value above source.MaxPack.
	MaxPack int64
	// Now returns the time of an audit entry. Nil means time.Now.
	Now func() time.Time
	// AuditLost counts an audit entry that the adapter could not write. Nil
	// counts nothing.
	AuditLost func()
	// Logger gets the cause of a failed connection. Nil logs nothing.
	Logger *slog.Logger
}

// Adapter makes the Fetcher of each caller. It holds one HTTP client for
// all of them.
type Adapter struct {
	connections Connections
	namespaces  Namespaces
	audit       Auditor
	rules       egress.Rules
	client      *gitwire.Client
	http        *http.Client
	timeout     time.Duration
	maxPack     int64
	now         func() time.Time
	auditLost   func()
	logger      *slog.Logger
}

// New returns the adapter of cfg. It returns portsource.ErrInvalid for a nil
// dependency, a negative time, or a byte limit that is negative or above
// source.MaxPack.
func New(cfg Config) (*Adapter, error) {
	if cfg.Connections == nil || cfg.Namespaces == nil || cfg.Audit == nil || cfg.Timeout < 0 ||
		cfg.IdleTimeout < 0 || cfg.MaxPack < 0 {
		return nil, fmt.Errorf("%w: the git fetcher needs the forge connections, the namespaces and the audit "+
			"log, and limits that are not negative", portsource.ErrInvalid)
	}

	if cfg.MaxPack > source.MaxPack {
		return nil, fmt.Errorf("%w: the largest pack is %d bytes, and it must be at most %d bytes",
			portsource.ErrInvalid, cfg.MaxPack, source.MaxPack)
	}

	// Defense in depth: the git client refuses every redirect by itself. The
	// policy egress.NoRedirect stays so that this HTTP client follows none
	// also when it serves another caller.
	httpClient := egresshttp.ClientWith(cfg.Rules, egress.NoRedirect, egress.HTTPSOnly, egresshttp.Options{
		TLS: cfg.TLS, RootCAs: cfg.RootCAs, Resolver: cfg.Resolver,
	})
	// The time limit of a client of egresshttp is for a small request. A
	// pack can take longer: the deadline of each fetch and the idle time of
	// the git client bound it.
	httpClient.Timeout = 0

	client, err := gitwire.NewClient(httpClient, cfg.IdleTimeout)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", portsource.ErrInvalid, err)
	}

	a := &Adapter{
		connections: cfg.Connections,
		namespaces:  cfg.Namespaces,
		audit:       cfg.Audit,
		rules:       cfg.Rules,
		client:      client,
		http:        httpClient,
		timeout:     cfg.Timeout,
		maxPack:     cfg.MaxPack,
		now:         cfg.Now,
		auditLost:   cfg.AuditLost,
		logger:      cfg.Logger,
	}
	a.defaults()

	return a, nil
}

// CloseIdleConnections closes the connections that no fetch uses.
func (a *Adapter) CloseIdleConnections() {
	a.http.CloseIdleConnections()
}

// For returns the Fetcher of one caller. e holds who asks for the fetch and
// why, for example the principal and the job. The adapter uses it for the
// audit entry of a refusal.
func (a *Adapter) For(e audit.Entry) *Fetcher {
	return &Fetcher{a: a, entry: e}
}

// defaults sets the value of each field that the configuration left zero.
func (a *Adapter) defaults() {
	if a.timeout == 0 {
		a.timeout = DefaultTimeout
	}

	if a.maxPack == 0 {
		a.maxPack = source.MaxPack
	}

	if a.now == nil {
		a.now = time.Now
	}

	if a.auditLost == nil {
		a.auditLost = func() {}
	}

	if a.logger == nil {
		a.logger = slog.New(slog.DiscardHandler)
	}
}

// Fetcher is the source.Fetcher of one caller.
type Fetcher struct {
	a     *Adapter
	entry audit.Entry
}

var _ source.Fetcher = (*Fetcher)(nil)

// Fetch writes the raw pack of the commit of r to w, and returns its size
// and its hex SHA-256.
//
// It returns portsource.ErrInvalid for a request that fails Validate. It
// returns source.ErrFetchFailed when the connection, the repository or the
// commit is not there or not given, when the Git host does not support the
// fetch, when it answered a redirect, or when the rules refuse the address
// of the repository as it is written. It returns source.ErrTooLarge for a
// pack above the limit. Any other error can pass, and the durable fetch
// retries it: ErrConnection, a status of the Git host such as 429 or 500, a
// Git host that stops to send, and the time limit of the fetch.
func (f *Fetcher) Fetch(ctx context.Context, r source.Request, w io.Writer) (int64, string, error) {
	if err := r.Validate(); err != nil {
		return 0, "", fmt.Errorf("fetch the source: %w", err)
	}

	// A fetch that the adapter could not audit when a rule refuses it does
	// not start: the entry of the caller must make a valid denial entry.
	if err := f.denial(&r, ReasonAddressRefused, "").Validate(); err != nil {
		return 0, "", fmt.Errorf("%w: the audit entry of the caller is not valid: %w", portsource.ErrInvalid, err)
	}

	// Defense in depth: New refuses a byte limit above source.MaxPack, and
	// gitwire stops at the limit that it gets. This check stays so that an
	// adapter that New did not check cannot give gitwire a larger limit.
	if f.a.maxPack <= 0 || f.a.maxPack > source.MaxPack {
		return 0, "", fmt.Errorf("%w: the largest pack of the adapter must be more than 0 bytes and at most %d bytes",
			portsource.ErrInvalid, source.MaxPack)
	}

	ctx, cancel := context.WithTimeout(ctx, f.a.timeout)
	defer cancel()

	conn, err := f.a.connections.Open(ctx, f.entry, r.Namespace, r.Connection)
	if err != nil {
		return 0, "", forgeError("open the forge connection", err)
	}

	t, res, err := f.try(ctx, conn, &r, w)

	// The forge can end a kept token before its time, and the fetch is not at
	// fault then. A new token that is refused too is final: this is no loop.
	if t.dropRefused(conn, err) && t.token.Kept {
		f.a.logger.InfoContext(ctx, "the Git host refused a kept token: the fetch tries once more with a new one",
			slog.String("namespace", string(r.Namespace)), slog.String("connection", logtext.Clean(r.Connection)))

		first := t.secrets
		t, res, err = f.try(ctx, conn, &r, w)
		// The Git host got both tokens, so no error text may hold one of them.
		t.secrets = append(t.secrets, first...)
		t.dropRefused(conn, err)
	}

	if err != nil {
		return 0, "", f.fail(ctx, &r, t, err)
	}

	return res.Size, res.SHA256, nil
}

// errNoPackReader is the reason of the methods that read a pack.
var errNoPackReader = fmt.Errorf("%w: this server cannot read the submodules and the Git LFS pointers of a commit",
	source.ErrFetchFailed)

// Submodules returns source.ErrFetchFailed: this adapter has no reader of
// the pack format. A fetch with a source filter that needs the submodules
// fails, and never records a snapshot without them.
func (*Fetcher) Submodules(context.Context, source.Request, io.ReaderAt, int64) ([]source.Submodule, error) {
	return nil, errNoPackReader
}

// LargeFiles returns source.ErrFetchFailed, as Submodules does.
func (*Fetcher) LargeFiles(context.Context, source.Request, io.ReaderAt, int64) ([]source.LargeFile, error) {
	return nil, errNoPackReader
}

// LargeFile returns source.ErrFetchFailed, as Submodules does.
func (*Fetcher) LargeFile(context.Context, source.Request, string, int64, io.Writer) error {
	return errNoPackReader
}

// try gets a token and fetches the pack of r once. The Git host refuses a token
// before it sends the first byte of a pack, so w is empty after a refusal.
func (f *Fetcher) try(
	ctx context.Context, conn forge.Forge, r *source.Request, w io.Writer,
) (target, gitwire.Result, error) {
	t, err := f.target(ctx, conn, r.Repository)
	if err != nil {
		return t, gitwire.Result{}, err
	}

	res, err := f.a.client.Fetch(ctx, gitwire.Request{
		Repository: t.url,
		Commit:     r.Commit,
		Format:     gitwire.ObjectFormat(r.Format),
		Credential: t.credential,
		MaxPack:    f.a.maxPack,
	}, w)

	return t, res, err
}
