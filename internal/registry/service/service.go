// Package service holds the use cases of the private registry: it stages the
// files of an upload, publishes a provider release after the checks, manages
// the trusted signing keys of a namespace and opens the files of a published
// release. It adds the fence, the time, the blob keys and the audit entry to
// the calls of the ports of package registry.
//
// A release becomes readable only after every check passed. The upload goes to
// a staging key first. The publish measures each staged file, checks the
// signature over the raw bytes of the checksums file before it parses them,
// compares the hashes, copies the bytes to their content keys through a reader
// that checks the hash again, and only then calls Store.Publish. A reader of
// the registry opens a content key only through a published release.
package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// Limits of the upload. The values are proposals of the design, and a setting
// of the installation can raise them later.
const (
	// DefaultMaxArchiveBytes is the largest file of an upload.
	DefaultMaxArchiveBytes int64 = 512 << 20
	// DefaultMaxReleaseBytes is the largest sum of the files of one release.
	DefaultMaxReleaseBytes int64 = 2 << 30
	// MaxSignatureBytes is the largest detached signature file.
	MaxSignatureBytes int64 = 64 << 10
	// StagingGrace is the age at which a staged file that no publish moved is
	// removed.
	StagingGrace = 24 * time.Hour
	// maxStagedPerSweep bounds the work of one sweep of the staging directory.
	maxStagedPerSweep = 1000
)

// errSweepBound stops the walk of a sweep that reached maxStagedPerSweep files.
var errSweepBound = errors.New("the sweep reached its bound")

// Sentinel errors of the use cases.
var (
	// ErrMissingDependency reports a Config without a required port.
	ErrMissingDependency = errors.New("missing dependency")
	// ErrTooLarge reports a file or a release above the limit.
	ErrTooLarge = errors.New("the upload is larger than the limit")
	// ErrNotStaged reports a publish that names a staged file that does not
	// exist. A staged file is removed after a publish and after the grace
	// period.
	ErrNotStaged = errors.New("the staged file does not exist: upload the file again")
	// ErrNoKeys reports a publish into a namespace that trusts no signing key.
	ErrNoKeys = errors.New("the namespace trusts no signing key: register the public key first")
	// ErrBadRequest reports a publish request that fails its checks. The text
	// names the field.
	ErrBadRequest = errors.New("invalid publish request")
	// ErrIntegrity reports a blob whose bytes are not the bytes that were
	// checked. Nothing is published.
	ErrIntegrity = errors.New("the stored bytes are not the bytes that were checked")
)

// Namespaces reads the namespace that a use case acts in. namespace.Store
// implements it.
type Namespaces interface {
	GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// Config holds the dependencies of a Service. Every field except Now,
// DenialLimiter and the limits is required.
type Config struct {
	Store      registry.Store
	Keys       registry.KeyStore
	Verifier   registry.SignatureVerifier
	Inspector  registry.KeyInspector
	Blobs      blob.Store
	Namespaces Namespaces
	// Authorizer is required: it checks the registry read action of each plugin
	// download and the registry publish action of each plugin publish at the
	// point of use.
	Authorizer Authorizer
	// Grants tells whether a refused caller holds a grant that applies to the
	// namespace, which decides the audit log of the refusal. Nil means that no
	// caller is known to hold one: each such entry goes to the installation
	// scope.
	Grants GrantHolders
	// Audit is required: it records the refused publishes.
	Audit Auditor
	// ServerAudit is required: it records the refusals that name no namespace
	// record, in the installation scope.
	ServerAudit audit.ServerStore
	// DenialLimiter bounds the installation-scope entries of the refusals that
	// a caller can repeat. The server passes the limiter that its HTTP adapters
	// share. Nil means a limiter with the default bounds of package denylimit.
	DenialLimiter *denylimit.Limiter
	// Logger is required: it logs a refused publish whose audit entry could not be written.
	Logger *slog.Logger
	// OnAuditFailure is required: it runs once for each refused publish whose audit entry
	// could not be written, so that the loss is counted.
	OnAuditFailure func()
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// MaxArchiveBytes and MaxReleaseBytes override the defaults when above zero.
	MaxArchiveBytes int64
	MaxReleaseBytes int64
	// MaxModuleArchiveBytes overrides DefaultMaxModuleArchiveBytes when above zero.
	MaxModuleArchiveBytes int64
	// MaxPluginSpools bounds the plugin and provider downloads that hold a spool file at the
	// same time, server-wide. Zero means DefaultMaxPluginSpools. New refuses a
	// negative value.
	MaxPluginSpools int
	// MaxPluginSpoolsPerPrincipal bounds the plugin downloads that one principal holds
	// at the same time. Zero means DefaultMaxPluginSpoolsPerPrincipal. A download with
	// no caller counts against MaxPluginSpools only. New refuses a negative value.
	MaxPluginSpoolsPerPrincipal int
	// PluginURLs signs the download URLs of the registry lookup of the Pulumi
	// CLI with a purpose key of the session key ring. Nil means no signer:
	// the lookup and the signed download answer ErrNoSigner.
	PluginURLs *pluginurl.Signer
	// GrantNames names the stored grants that give a principal the read action, for
	// the audit entries of the signed plugin URLs. Nil means that the server
	// keeps no grants: the entries then say so.
	GrantNames GrantNamer
	// Principals reads the principal record of the issuer of a signed URL. New
	// refuses a config with PluginURLs and no Principals: a URL is bound to the
	// ID of the record.
	Principals PrincipalReader
	// TempAdmins reads the end of a temporary administrator, so that its URL
	// ends with it. Nil means that the server keeps no temporary administrators.
	TempAdmins TempAdminReader
}

// TempAdminReader reads the record of a temporary administrator, or gives
// tempadmin.ErrNotFound. tempadmin.Store satisfies it.
type TempAdminReader interface {
	GetTempAdmin(ctx context.Context, principalID string) (tempadmin.TempAdmin, error)
}

// PrincipalReader reads a principal record. principal.Store satisfies it.
type PrincipalReader interface {
	// GetPrincipal returns the principal with the ID id, or an error wrapping
	// principal.ErrNotFound for one that does not exist or was deleted.
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
	// GetPrincipalBySubject returns the principal that exists with the subject
	// subject, or an error wrapping principal.ErrNotFound.
	GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error)
}

// GrantNamer names the stored grants behind an allowed action.
// access.Authorizer satisfies it. It decides nothing: Authorizer decides.
type GrantNamer interface {
	// GrantIDsFor returns the IDs of the grants that give action to p on obj,
	// and none for an administrator, who needs no grant. It returns the store
	// errors of the adapter.
	GrantIDsFor(
		ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
	) ([]string, error)
}

// DefaultMaxPluginSpoolsPerPrincipal is the default bound of the plugin downloads
// that one principal holds at the same time.
const DefaultMaxPluginSpoolsPerPrincipal = 2

// DefaultMaxPluginSpools is the default bound of the plugin and provider downloads that hold
// a spool file at the same time. A spool holds up to DefaultMaxArchiveBytes.
const DefaultMaxPluginSpools = 8

// errNegativeSpools reports a config with a negative MaxPluginSpools.
var errNegativeSpools = errors.New(
	"the plugin spool bound must not be negative: set --max-plugin-spools (DUSTPAN_MAX_PLUGIN_SPOOLS) " +
		"and --max-plugin-spools-per-principal (DUSTPAN_MAX_PLUGIN_SPOOLS_PER_PRINCIPAL) to 0 or more",
)

// Auditor appends the entries of refused publishes. audit.Store satisfies it.
type Auditor interface {
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

// Authorizer decides whether a principal may act on an object.
// identity.Authorizer satisfies it. The service asks it for the registry read
// action before each read of a plugin archive, and for the registry publish
// action before each plugin publish, so a caller that skips the check of its
// own route still cannot read or publish without the action.
type Authorizer interface {
	// Authorize returns nil if allowed and an error wrapping identity.ErrDenied
	// otherwise.
	Authorize(ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object) error
}

// GrantHolders tells whether a principal holds a grant that applies to a
// namespace. The Authorizer of package access implements it.
type GrantHolders interface {
	HoldsGrantIn(ctx context.Context, p identity.Principal, ns namespace.Name) (bool, error)
}

// Service implements the use cases of the registry.
type Service struct {
	store      registry.Store
	keys       registry.KeyStore
	verifier   registry.SignatureVerifier
	inspector  registry.KeyInspector
	blobs      blob.Store
	namespaces Namespaces
	authorizer Authorizer
	grants     GrantHolders
	auditor    Auditor
	// server writes the entries of the installation scope.
	server audit.ServerStore
	// limiter bounds the entries of the refusals that a caller can repeat in
	// the installation scope.
	limiter    *denylimit.Limiter
	logger     *slog.Logger
	onAudit    func()
	now        func() time.Time
	limits     Limits
	maxRelease int64
	maxModule  int64
	// spoolBlob copies and checks the blob of a plugin download. New sets it to
	// checkedSpool; a test of the package replaces it to reach the spool guard
	// of StreamPluginArchive.
	spoolBlob func(ctx context.Context, c *Caller, req PluginRequest, dl *pluginDownload) (*spoolFile, string, error)
	// spools bounds the plugin and provider downloads that hold a spool file at the same
	// time, server-wide.
	spools *spoolGate
	// spoolDir is the directory of the download spool files. It is empty in
	// production, which means the temporary directory of the system. A test of
	// the package sets it to check that no spool file keeps a name.
	spoolDir string
	// publishWait bounds the wait of a publish for a delete of the same content.
	// New sets it to the constant; a test of the package makes it shorter.
	publishWait time.Duration
	// pluginURLs signs the plugin download URLs, or is nil.
	pluginURLs *pluginurl.Signer
	// grantNames names the grants in the entries of the signed URLs, or is nil.
	grantNames GrantNamer
	// principals reads the record of the issuer of a signed URL. It is set
	// whenever pluginURLs is.
	principals PrincipalReader
	// tempAdmins reads the end of a temporary administrator, or is nil.
	tempAdmins TempAdminReader
}

// checkConfig returns ErrMissingDependency for the first port of cfg that is nil.
func checkConfig(cfg Config) error {
	ports := []struct {
		name string
		set  bool
	}{
		{"store", cfg.Store != nil},
		{"key store", cfg.Keys != nil},
		{"signature verifier", cfg.Verifier != nil},
		{"key inspector", cfg.Inspector != nil},
		{"blob store", cfg.Blobs != nil},
		{"namespaces", cfg.Namespaces != nil},
		{"authorizer", cfg.Authorizer != nil},
		{"audit", cfg.Audit != nil},
		{"server audit", cfg.ServerAudit != nil},
		{"logger", cfg.Logger != nil},
		{"audit failure hook", cfg.OnAuditFailure != nil},
		{"principals of the plugin URLs", cfg.PluginURLs == nil || cfg.Principals != nil},
	}

	for _, p := range ports {
		if !p.set {
			return fmt.Errorf("%w: %s", ErrMissingDependency, p.name)
		}
	}

	// Defense in depth: the start check of the server refuses a negative
	// --max-plugin-spools too. This check stays so that a new caller of New
	// cannot make a gate with no slot. It does not rely on the start check.
	if cfg.MaxPluginSpools < 0 || cfg.MaxPluginSpoolsPerPrincipal < 0 {
		return errNegativeSpools
	}

	return nil
}

// New returns a Service. It returns ErrMissingDependency when a port is nil.
func New(cfg Config) (*Service, error) {
	if err := checkConfig(cfg); err != nil {
		return nil, err
	}

	limits, err := uploadLimits(cfg.MaxArchiveBytes)
	if err != nil {
		return nil, fmt.Errorf("registry limits: %w", err)
	}

	s := &Service{
		store:      cfg.Store,
		keys:       cfg.Keys,
		verifier:   cfg.Verifier,
		inspector:  cfg.Inspector,
		blobs:      cfg.Blobs,
		namespaces: cfg.Namespaces,
		authorizer: cfg.Authorizer,
		grants:     cfg.Grants,
		auditor:    cfg.Audit,
		server:     cfg.ServerAudit,
		limiter:    cfg.DenialLimiter,
		logger:     cfg.Logger,
		onAudit:    cfg.OnAuditFailure,
		now:        cfg.Now,
		limits:     limits,
		maxRelease: cfg.MaxReleaseBytes,
		maxModule:  cfg.MaxModuleArchiveBytes,
		spoolBlob:  nil,
		spools:     newSpoolGate(cfg.MaxPluginSpools, cfg.MaxPluginSpoolsPerPrincipal),
		pluginURLs: cfg.PluginURLs,
		principals: cfg.Principals,
		tempAdmins: cfg.TempAdmins,
		grantNames: cfg.GrantNames,
		spoolDir:   "",

		publishWait: publishWait,
	}

	s.spoolBlob = s.checkedSpool

	if s.now == nil {
		s.now = time.Now
	}

	if s.limiter == nil {
		s.limiter = denylimit.New(denylimit.Config{
			Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: s.now,
		})
	}

	if s.maxRelease <= 0 {
		s.maxRelease = DefaultMaxReleaseBytes
	}

	if s.maxModule <= 0 {
		s.maxModule = DefaultMaxModuleArchiveBytes
	}

	return s, nil
}

// Caller is the principal who calls a use case. By is the template of the audit
// entry: the adapter fills where the request came from, and the service fills
// the action, the object and the time.
type Caller struct {
	Principal identity.Principal
	By        audit.Entry
	// urlFacts names the signed plugin URL that the caller downloads with. Each
	// entry of the download holds it. It never holds the token.
	urlFacts []audit.Change
}

// check refuses a caller that has no subject, because every release and every
// key records who made it.
func (c *Caller) check() error {
	// Defense in depth: the adapter authorizes the action before it calls the
	// service. This check stays so that a new caller of the service cannot write
	// a record that names nobody.
	if c == nil || c.Principal.Subject == "" {
		return identity.ErrUnauthenticated
	}

	return nil
}

// RequestBytes returns the bound for the early check of an upload.
func (s *Service) RequestBytes() int64 { return s.limits.RequestBytes() }

// UploadTooLarge reports the bound enforced on a staged file.
func (s *Service) UploadTooLarge() error {
	return fmt.Errorf("%w: upload at most %d bytes", ErrTooLarge, s.RequestBytes())
}

// Limits returns the provider limits for an existing namespace.
func (s *Service) Limits(ctx context.Context, ns namespace.Name) (Limits, error) {
	if _, err := s.namespaces.GetNamespace(ctx, ns); err != nil {
		return Limits{}, notFound(err)
	}
	return s.limits, nil
}

// entry returns the audit entry of an action on object. The entry names the
// namespace, the action and the object, and the template gives the rest.
func (s *Service) entry(c *Caller, ns namespace.Name, action identity.Action, object string) audit.Entry {
	e := c.By
	e.At = s.now().UTC()
	e.Namespace = ns
	e.Subject = c.Principal.Subject
	e.TokenID = c.Principal.TokenID
	e.Action = string(action)
	e.Object = object

	return e
}

// scope returns the view of the blob store for the namespace.
func (s *Service) scope(ns namespace.Namespace) (*blob.Scoped, error) {
	view, err := blob.NewScoped(s.blobs, ns.ID)
	if err != nil {
		return nil, fmt.Errorf("scope the blob store: %w", err)
	}

	return view, nil
}

// newToken returns a random upload token: 32 lowercase letters and digits.
func newToken() (string, error) {
	var b [20]byte

	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("make an upload token: %w", err)
	}

	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:])), nil
}

// measure is a reader that counts and hashes what passes through it, and
// stops at limit+1 bytes so that a caller sees the overflow.
type measure struct {
	r     io.Reader
	h     hash.Hash
	n     int64
	limit int64
}

func newMeasure(r io.Reader, limit int64) *measure {
	return &measure{r: io.LimitReader(r, limit+1), h: sha256.New(), n: 0, limit: limit}
}

func (m *measure) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	m.n += int64(n)
	m.h.Write(p[:n])

	if m.n > m.limit {
		return n, ErrTooLarge
	}

	if err != nil {
		return n, err //nolint:wrapcheck // The reader contract: callers compare io.EOF.
	}

	return n, nil
}

func (m *measure) sum() string {
	return hex.EncodeToString(m.h.Sum(nil))
}

func uploadLimits(request int64) (Limits, error) {
	if request <= 0 {
		request = DefaultMaxArchiveBytes
	}
	return NewLimits(LimitValues{
		Request: request, Unpacked: maxUnpackedBytes, Files: maxUnpackedFiles,
		File: maxUnpackedFileBytes, Expansion: maxUnpackRatio, Manifest: maxManifestBytes,
	})
}
