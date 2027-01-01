package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"sync"

	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// Reasons of the audit entries of a plugin download. They are fixed texts: an
// entry never holds a text of the request, of the blob store or of the client.
const (
	reasonInvalidRequest = "invalid-request"
	reasonNotFound       = "not-found"
	reasonCorrupt        = "stored archive fails its checksum"
	reasonBlobMissing    = "blob-missing"
	reasonBlobRead       = "blob-read-failed"
	reasonStoreRead      = "store-read-failed"
	reasonSendFailed     = "send-failed"
	reasonReadDenied     = "read-denied"
	reasonAuthorizeError = "authorize-failed"
	// reasonSpoolsBusy names the setting that bounds the open spools.
	reasonSpoolsBusy = "plugin download capacity is in use (max-plugin-spools)"
	// reasonSpoolsPrincipalBusy names the setting that bounds the open spools of
	// one principal.
	reasonSpoolsPrincipalBusy = "plugin download limit of the principal is in use (max-plugin-spools-per-principal)"
	// reasonSpoolNoPrincipal is the refusal of a download of a principal with
	// no name.
	reasonSpoolNoPrincipal = "plugin download has no principal"
)

// spoolChunkBytes is the size of one read of the copy of a blob to its spool.
const spoolChunkBytes = 32 << 10

var (
	// ErrArchiveMissing reports a published plugin archive whose blob does not
	// exist. The download sends no byte.
	ErrArchiveMissing = errors.New(
		"the stored archive is missing: publish a new version of the plugin with PUT /registry/plugins/{name}/versions/{version}",
	)
	// errArchiveRead reports a blob read that failed. The text is fixed, so the
	// text of the blob store never reaches the caller.
	errArchiveRead = errors.New("the stored archive cannot be read")
	// errDownloadAudit reports a download that the service refused because its
	// audit entry could not be written.
	errDownloadAudit = errors.New("the download cannot be recorded in the audit log")
	// errReleaseRead reports a release read that failed. The text is fixed, so the
	// text of the release store never reaches the caller.
	errReleaseRead = errors.New("the release cannot be read: read the server log and run opendustpan doctor --server")
	// errPluginRequest is the text of a refused plugin request. It never holds
	// a field of the request.
	errPluginRequest = errors.New("the plugin request is not valid")
	// platformPartRE is the allowlist of the OS and the arch of a plugin
	// request: 1 to 32 lowercase letters and digits.
	platformPartRE = regexp.MustCompile(`^[a-z0-9]{1,32}$`)
)

// PluginRequest names one plugin archive: the namespace, the plugin, the
// version and the platform. Every field comes from outside the process.
type PluginRequest struct {
	Namespace namespace.Name
	Name      string
	Version   string
	OS        string
	Arch      string
}

// platform returns the platform of the request: "<os>_<arch>".
func (r PluginRequest) platform() string { return r.OS + "_" + r.Arch }

// pluginDownload is a stored archive of a release of kind plugin, in the
// namespace of the request. Only newPluginDownload builds one, and only from a
// release of kind plugin at the address of the request. A release has no ID of
// its own: the namespace record (with its ID), the address and the version name
// it. The digest of the blob is checked when the archive is opened, in
// StreamPluginArchive, and PluginArchive holds the verified digest.
type pluginDownload struct {
	rec     namespace.Namespace
	version string
	archive registry.Archive
}

// newPluginDownload returns the download of the archive of rel for req in the
// namespace rec. It returns registry.ErrNotFound for a namespace record that
// is not the namespace of req, a release of another kind, namespace, name or
// version, and a release with no archive for the platform of req.
func newPluginDownload(rec namespace.Namespace, rel registry.Release, req PluginRequest) (*pluginDownload, error) {
	addr := registry.Address{Namespace: req.Namespace, Kind: registry.KindPlugin, Name: req.Name, System: ""}

	// Defense in depth: the store reads the release at the address of the
	// request. This check stays so that a store that ignores the kind, the
	// namespace or the version cannot serve a provider release or a release of
	// another namespace as a plugin.
	if rec.Name != req.Namespace || rel.Address != addr || rel.Version != req.Version {
		return nil, registry.ErrNotFound
	}

	for _, a := range rel.Archives {
		if a.Platform == req.platform() {
			return &pluginDownload{rec: rec, version: rel.Version, archive: a}, nil
		}
	}

	return nil, registry.ErrNotFound
}

// PluginRef is a plugin archive that ResolvePluginArchive found. The zero
// value names nothing, and StreamPluginArchive refuses it.
type PluginRef struct {
	req PluginRequest
	dl  *pluginDownload
}

// Request returns the request that the reference answers.
func (r PluginRef) Request() PluginRequest { return r.req }

// ResolvePluginArchive finds the stored archive of req. It returns
// identity.ErrUnauthenticated for a caller with no subject, and
// registry.ErrNotFound for a caller without the registry read action in the
// namespace, a request that is not valid, a namespace, a plugin, a version or a
// platform that does not exist, and a release of another kind. A refusal of a
// caller with no subject writes no audit entry: the sign-in failure window of
// the route records that refusal. Each other refusal writes an audit entry: in
// the namespace, or in the installation scope when the request names no
// namespace record.
func (s *Service) ResolvePluginArchive(ctx context.Context, c *Caller, req PluginRequest) (PluginRef, error) {
	return s.findPluginArchive(ctx, c, req, nil)
}

// findPluginArchive is ResolvePluginArchive for the request of the signed
// URL url, or for a request with a credential when url is nil.
func (s *Service) findPluginArchive(
	ctx context.Context, c *Caller, req PluginRequest, url *pluginurl.Verified,
) (PluginRef, error) {
	var none PluginRef

	// A caller with no subject writes no entry here: the route refuses such a
	// request with 401 before this call, and the sign-in failure window of the
	// route records it. An entry from the service would let an unauthenticated
	// caller grow the audit log with each request.
	if err := c.check(); err != nil {
		return none, err
	}

	// A name that is not a namespace names no audit scope, so the refusal is
	// recorded in the installation scope. The entry holds no text of the name.
	// A caller can repeat this refusal, so it goes through the denial limiter.
	// Defense in depth: validPluginRequest below and Address.Validate parse the
	// namespace name too; this check stays so that a change of either cannot let
	// a name that is not a namespace reach the store reads. It does not rely on
	// validPluginRequest or Address.Validate.
	if _, err := namespace.ParseName(req.Namespace.String()); err != nil {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonInvalidRequest)

		return none, fmt.Errorf("%w: %w", registry.ErrNotFound, errPluginRequest)
	}

	// The name, the version and the platform are checked before any read for the
	// answer. The entry has the fixed reason and no text of the request. A caller
	// can repeat this refusal, so it goes through the denial limiter, to the log
	// that denyInNamespace selects.
	raw := registry.Address{Namespace: req.Namespace, Kind: registry.KindPlugin, Name: req.Name, System: ""}
	if !validPluginRequest(raw, req) {
		s.denyInNamespace(ctx, c, req.Namespace, serverDenial{
			action:  identity.ActionRegistryRead,
			outcome: audit.OutcomeDenied,
			reason:  reasonInvalidRequest,
			changes: nil,
		})

		return none, fmt.Errorf("%w: %w", registry.ErrNotFound, errPluginRequest)
	}

	rec, err := s.pluginNamespace(ctx, c, req.Namespace, url)
	if err != nil {
		return none, err
	}

	addr := registry.Address{Namespace: rec.Name, Kind: registry.KindPlugin, Name: req.Name, System: ""}

	// Defense in depth: the allowlist check above refuses the same request before
	// any store read, and the route applies the allowlist to the file name too.
	// This check stays, on the address with the name of the namespace record, so
	// that a change of the earlier check or a new caller cannot reach the release
	// store with a request that is not valid. It runs before the authorizer, so a
	// stored name that is not valid never reaches the authorizer or an entry of a
	// denied read. It does not rely on the route, on the earlier check or on
	// readDenialChanges.
	if !validPluginRequest(addr, req) {
		// The name of the record comes from the namespace store. A damaged row or a
		// row of another version is untrusted input, so the entry goes to the
		// installation scope with no text of the record and none of the request.
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonInvalidRequest)

		return none, fmt.Errorf("%w: %w", registry.ErrNotFound, errPluginRequest)
	}

	if authErr := s.authorizePluginRead(ctx, c, rec, &req); authErr != nil {
		return none, authErr
	}

	// The grants go into the facts of the URL directly after the authorization,
	// so that each later entry of the download names them.
	if c.urlFacts != nil {
		grants, err := s.readGrants(ctx, c, rec)
		if err != nil {
			s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &req, arch: nil}, audit.OutcomeFailure, reasonGrantsRead)

			return none, err
		}

		c.urlFacts = append(c.urlFacts, grants)
	}

	return s.resolvePlugin(ctx, c, rec, req, addr)
}

// pluginNamespace reads the record of the namespace ns for a plugin read. For
// the signed URL url it refuses a record with another ID than the ID in the
// URL. A nil url is a request with a credential. Each refusal writes its audit
// entry in the installation scope.
func (s *Service) pluginNamespace(
	ctx context.Context, c *Caller, ns namespace.Name, url *pluginurl.Verified,
) (namespace.Namespace, error) {
	rec, err := s.namespaces.GetNamespace(ctx, ns)
	if err != nil {
		// A namespace that does not exist has no audit scope of its own, so the
		// refusal is recorded in the installation scope, through the denial
		// limiter, because a caller can repeat it.
		if errors.Is(err, namespace.ErrNotFound) {
			s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonNotFound)

			return namespace.Namespace{}, registry.ErrNotFound
		}

		s.denyServer(ctx, c, identity.ActionRegistryRead, audit.OutcomeFailure, reasonStoreRead)

		// The cause goes to the log only: the error of the store can hold a host, a
		// user or a statement.
		s.logger.ErrorContext(ctx, "read of a namespace failed for a plugin read", slog.Any("cause", err))

		return namespace.Namespace{}, errReleaseRead
	}

	// The URL names the namespace by its stable ID. A namespace that was deleted
	// and made again under the same name has another ID, and the URL opens
	// nothing in it. The check comes before the authorization and the read of the
	// release, so a URL of the old namespace writes no entry in the log of the
	// new one: the entry is in the installation scope.
	if url != nil && rec.ID != url.NamespaceID() {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonNamespaceMoved)

		return namespace.Namespace{}, registry.ErrNotFound
	}

	return rec, nil
}

func (s *Service) resolvePlugin(
	ctx context.Context,
	c *Caller,
	rec namespace.Namespace,
	req PluginRequest,
	addr registry.Address,
) (PluginRef, error) {
	var none PluginRef
	rel, err := s.store.Get(ctx, addr, req.Version)
	if errors.Is(err, registry.ErrNotFound) {
		s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &req, arch: nil}, audit.OutcomeDenied, reasonNotFound)

		return none, registry.ErrNotFound
	}

	if err != nil {
		s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &req, arch: nil}, audit.OutcomeFailure, reasonStoreRead)

		// The cause goes to the log only: the error of the store can hold a host, a
		// user or a statement.
		s.logger.ErrorContext(ctx, "read of a plugin release failed", slog.Any("cause", err))

		return none, errReleaseRead
	}

	if rel.State == registry.Revoked {
		s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &req, arch: nil}, audit.OutcomeDenied, "version revoked")
		return none, fmt.Errorf("%w: %s", registry.ErrRevoked, req.Version)
	}
	dl, err := newPluginDownload(rec, rel, req)
	if err != nil {
		s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &req, arch: nil}, audit.OutcomeDenied, reasonNotFound)

		return none, err
	}

	return PluginRef{req: req, dl: dl}, nil
}

// authorizePluginRead checks the registry read action of c in the namespace
// rec. A denial gives registry.ErrNotFound, as an unknown plugin does, so the
// answer does not tell whether the plugin exists. Every other error of the
// authorizer refuses too, with registry.ErrAuthorizeFailed: the text of the
// cause goes to the log only. Each refusal writes its audit entry, with the
// fields of req that are in their allowlists. The entry goes
// through the shared denial limiter to the log that denyInNamespace selects.
func (s *Service) authorizePluginRead(
	ctx context.Context, c *Caller, rec namespace.Namespace, req *PluginRequest,
) error {
	// Defense in depth: the route authorizes the read action before it calls
	// the service. This check stays so that a new caller of the service, or a
	// route that lost its check, cannot read an archive without the action. It
	// does not rely on the route.
	err := s.authorizer.Authorize(ctx, c.Principal, identity.ActionRegistryRead, identity.NamespaceObject(rec.Name))
	if err == nil {
		return nil
	}

	if errors.Is(err, identity.ErrDenied) {
		// The answer is the answer of an unknown plugin.
		s.denyInNamespace(ctx, c, rec.Name, serverDenial{
			action: identity.ActionRegistryRead, outcome: audit.OutcomeDenied, reason: reasonReadDenied,
			changes: readDenialChanges(rec, req),
		})

		return registry.ErrNotFound
	}

	// The cause goes to the log only: the error of the authorizer can hold the
	// name of a store or a host.
	s.logger.ErrorContext(ctx, "authorizer failed for a plugin read", slog.Any("cause", err))

	s.denyInNamespace(ctx, c, rec.Name, serverDenial{
		action: identity.ActionRegistryRead, outcome: audit.OutcomeFailure, reason: reasonAuthorizeError,
		changes: readDenialChanges(rec, req),
	})

	return registry.ErrAuthorizeFailed
}

// readDenialChanges returns the changes of the installation-scope entry of a
// denied read: the namespace name of the request as text, and the plugin and the
// platform of req when they are in their allowlists (see recordable). The
// namespace text is the validated name of the request and never the name of the
// stored record. Defense in depth: ResolvePluginArchive refuses a record with an
// invalid name before the authorizer, and this function keeps that name out of
// the entry too. It does not rely on that check.
func readDenialChanges(rec namespace.Namespace, req *PluginRequest) []audit.Change {
	if req == nil {
		return nil
	}

	changes := requestChanges(recordable(rec, *req))

	if _, err := namespace.ParseName(req.Namespace.String()); err != nil {
		return changes
	}

	return append([]audit.Change{namespaceChange(req.Namespace)}, changes...)
}

// namespaceChange returns the change that names the namespace name as text.
func namespaceChange(name namespace.Name) audit.Change {
	return audit.Change{Key: "registry.namespace", Old: nil, New: name.String(), Layer: "", TakesEffect: ""}
}

// requestChanges returns the changes that name the plugin and the platform of
// r. A field that is empty gives no change. The caller passes the result of
// recordable, so each field is in its allowlist.
func requestChanges(r PluginRequest) []audit.Change {
	var changes []audit.Change

	if r.Name != "" {
		changes = append(changes,
			audit.Change{Key: "registry.plugin", Old: nil, New: r.Name, Layer: "", TakesEffect: ""})
	}

	if r.OS != "" && r.Arch != "" {
		changes = append(changes,
			audit.Change{Key: "registry.platform", Old: nil, New: r.platform(), Layer: "", TakesEffect: ""})
	}

	return changes
}

// validPluginRequest reports whether the fields of req are in their
// allowlists. The check runs before any read of the namespace store or the
// release store.
func validPluginRequest(addr registry.Address, req PluginRequest) bool {
	// Defense in depth: the route applies the same allowlist to the file name
	// before it calls the service, and newPluginDownload checks the release
	// too. This check stays so that a new caller of the service cannot skip it.
	// It does not rely on the route.
	return addr.Validate() == nil && registry.ValidateVersion(req.Version) == nil &&
		platformPartRE.MatchString(req.OS) && platformPartRE.MatchString(req.Arch)
}

// StreamPluginArchive checks the blob of ref and opens it. It reads the whole
// blob into a spool file through a SHA-256 hash, and returns the archive only
// when the size and the digest are the stored ones, so no byte leaves before
// the check. It writes the success entry before it returns the archive. It
// returns ErrIntegrity for a blob that fails the check, ErrArchiveMissing for a
// missing blob, and registry.ErrNotFound for a reference that
// ResolvePluginArchive did not make and for a caller without the registry read
// action in the namespace. The caller closes the archive.
func (s *Service) StreamPluginArchive(ctx context.Context, c *Caller, ref PluginRef) (*PluginArchive, error) {
	// No entry for a caller with no subject: see ResolvePluginArchive.
	if err := c.check(); err != nil {
		return nil, err
	}

	// Defense in depth: only ResolvePluginArchive makes a reference with a
	// download. This check stays so that a zero reference opens no blob. It does
	// not rely on the route, which passes only the reference that Resolve gave.
	// The reference names no namespace record, so the entry is in the
	// installation scope, through the denial limiter.
	dl := ref.dl
	if dl == nil {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonNotFound)

		return nil, registry.ErrNotFound
	}

	// Defense in depth: ResolvePluginArchive reads the release in the namespace
	// of the request only. This check stays so that a reference that names
	// another namespace opens no blob. It does not rely on Resolve or on the
	// route. The refusal comes before the read check, so it writes no entry in the
	// namespace of the download, whose log a caller without the read action must
	// not reach: the entry is in the installation scope, through the denial
	// limiter, with no text of the reference.
	if dl.rec.Name != ref.req.Namespace {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonNotFound)

		return nil, registry.ErrNotFound
	}

	// The caller of the stream can be another caller than the caller of the
	// resolve, so the read action is checked again before the blob is read.
	if err := s.authorizePluginRead(ctx, c, dl.rec, &ref.req); err != nil {
		return nil, err
	}

	if err := s.checkPluginState(ctx, c, ref.req, dl); err != nil {
		return nil, err
	}
	spool, digest, err := s.spoolBlob(ctx, c, ref.req, dl)
	if err != nil {
		return nil, err
	}

	// Defense in depth: checkedSpool returns a spool with a nil error only. This
	// check stays so that a change of checkedSpool cannot send a nil file to the
	// reader. It does not rely on checkedSpool. The refusal writes its entry,
	// as every other refusal of the download does.
	if spoolErr := requireSpool(spool); spoolErr != nil {
		s.recordPlugin(ctx, c, dl.event(&ref.req), audit.OutcomeDenied, reasonBlobRead)

		return nil, spoolErr
	}

	if !s.recordPlugin(ctx, c, dl.event(&ref.req), audit.OutcomeSuccess, "") {
		s.closeQuietly(ctx, spool, "spool")

		return nil, errDownloadAudit
	}

	return &PluginArchive{
		checkedReader: spool, svc: s, caller: c, req: ref.req, dl: *dl, digest: digest, file: spool,
		closeOnce: sync.Once{}, closeErr: nil, finishOnce: sync.Once{},
	}, nil
}

// requireSpool returns errArchiveRead for a nil spool. StreamPluginArchive
// calls it after the spool step; the call carries the defense-in-depth comment.
func requireSpool(spool *spoolFile) error {
	if spool == nil {
		return errArchiveRead
	}

	return nil
}

// checkedSpool copies the blob of dl into a spool file and checks its size and
// its SHA-256 against the stored values. It returns the spool at its start and
// the verified digest. Each refusal writes its audit entry. A refusal because
// all spools are in use writes its entry through the shared denial limiter,
// because a caller can repeat it, in the log that denyInNamespace selects.
func (s *Service) checkedSpool(
	ctx context.Context,
	c *Caller,
	req PluginRequest,
	dl *pluginDownload,
) (*spoolFile, string, error) {
	spool, digest, refused := s.spoolChecked(ctx, c.Principal.Subject, dl)
	if refused == nil {
		return spool, digest, nil
	}

	if refused.limited {
		s.denyInNamespace(ctx, c, dl.rec.Name, serverDenial{
			action: identity.ActionRegistryRead, outcome: refused.outcome, reason: refused.reason,
			changes: readDenialChanges(dl.rec, &req),
		})

		return nil, "", refused.err
	}

	s.recordPlugin(ctx, c, dl.event(&req), refused.outcome, refused.reason)

	return nil, "", refused.err
}

// pluginRefusal is a refused download: the outcome and the reason of its audit
// entry, and the error for the caller. limited marks a refusal whose entry goes
// through the denial limiter.
type pluginRefusal struct {
	outcome audit.Outcome
	reason  string
	err     error
	limited bool
}

func corrupt() *pluginRefusal {
	return &pluginRefusal{outcome: audit.OutcomeDenied, reason: reasonCorrupt, err: ErrIntegrity, limited: false}
}

func readFailed(err error) *pluginRefusal {
	return &pluginRefusal{outcome: audit.OutcomeFailure, reason: reasonBlobRead, err: err, limited: false}
}

func spoolsBusy(reason string) *pluginRefusal {
	return &pluginRefusal{
		outcome: audit.OutcomeDenied, reason: reason, err: registry.ErrSpoolsBusy, limited: true,
	}
}

// spoolNoPrincipal is the refusal of a download of a principal with no name.
func spoolNoPrincipal() *pluginRefusal {
	return &pluginRefusal{
		outcome: audit.OutcomeDenied, reason: reasonSpoolNoPrincipal, err: identity.ErrUnauthenticated, limited: true,
	}
}

// spoolGate bounds the plugin downloads that hold a spool file at the same
// time, server-wide and for each principal. A spool is a temp file of up to the
// archive limit that lives until the send ends, so the bounds limit the disk
// that downloads hold, and the bound of a principal keeps one caller from
// taking every slot.
type spoolGate struct {
	mu           sync.Mutex
	open         int
	max          int
	maxPerHolder int
	held         map[string]int
}

// newSpoolGate returns a gate with n slots and at most perHolder slots for each
// principal. Zero or less means DefaultMaxPluginSpools and
// DefaultMaxPluginSpoolsPerPrincipal.
func newSpoolGate(n, perHolder int) *spoolGate {
	if n <= 0 {
		n = DefaultMaxPluginSpools
	}

	if perHolder <= 0 {
		perHolder = DefaultMaxPluginSpoolsPerPrincipal
	}

	return &spoolGate{mu: sync.Mutex{}, open: 0, max: n, maxPerHolder: perHolder, held: map[string]int{}}
}

// acquireFor takes one slot for the download of the principal holder. It
// never blocks: it returns the refusal when no slot is free, or when holder has
// its share of slots. The returned func frees the slot; a second call does
// nothing.
func (g *spoolGate) acquireFor(holder string) (func(), *pluginRefusal) {
	// Defense in depth: the service refuses a caller with no subject before the
	// download. This check stays so that a download of a principal can never
	// skip the share of the principal with an empty name. It does not rely on
	// the check of the caller or on the route.
	if holder == "" {
		return nil, spoolNoPrincipal()
	}

	return g.take(holder)
}

// acquireUnowned takes one slot for a download that no principal holds, for
// example a download with a signed URL. It counts against the server-wide
// bound only. The rules are the ones of acquireFor.
func (g *spoolGate) acquireUnowned() (func(), *pluginRefusal) {
	return g.take("")
}

// take takes one slot for holder, or for no principal when holder is empty.
// Only acquireFor and acquireUnowned call it.
func (g *spoolGate) take(holder string) (func(), *pluginRefusal) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.open >= g.max {
		return nil, spoolsBusy(reasonSpoolsBusy)
	}

	if holder != "" && g.held[holder] >= g.maxPerHolder {
		return nil, spoolsBusy(reasonSpoolsPrincipalBusy)
	}

	g.open++

	if holder != "" {
		g.held[holder]++
	}

	var once sync.Once

	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()

			g.open--

			if holder != "" {
				g.held[holder]--

				if g.held[holder] <= 0 {
					delete(g.held, holder)
				}
			}
		})
	}, nil
}

// spoolFile is a checked spool file that holds one slot of the spool gate. Its
// Close closes the file and frees the slot.
type spoolFile struct {
	*os.File

	release func()
}

// Close closes the file and frees the slot of the spool. The slot is freed
// also when the close of the file fails.
func (f *spoolFile) Close() error {
	defer f.release()

	if err := f.File.Close(); err != nil {
		return fmt.Errorf("close the spool: %w", err)
	}

	return nil
}

// openPluginBlob opens the blob of dl in the view of its namespace.
func (s *Service) openPluginBlob(ctx context.Context, dl *pluginDownload) (io.ReadCloser, *pluginRefusal) {
	// The stored size bounds the read. A size outside the limit of an archive
	// is not a size that a publish stored, so the blob is not read.
	//
	// Defense in depth: the publish refuses a file over the limit, and the
	// release store refuses an archive with a size that is not positive. This
	// check stays so that a stored row with another size opens no blob. It does
	// not rely on the publish or on the store.
	if dl.archive.Size <= 0 || dl.archive.Size > s.RequestBytes() {
		return nil, corrupt()
	}

	view, err := s.scope(dl.rec)
	if err != nil {
		return nil, readFailed(errArchiveRead)
	}

	key, err := registry.BlobKey(dl.rec.ID, dl.archive.SHA256)
	if err != nil {
		return nil, corrupt()
	}

	r, err := view.Get(ctx, key)
	if errors.Is(err, blob.ErrNotFound) {
		return nil, &pluginRefusal{
			outcome: audit.OutcomeFailure, reason: reasonBlobMissing, err: ErrArchiveMissing, limited: false,
		}
	}

	if err != nil {
		return nil, readFailed(readFailure(ctx))
	}

	return r, nil
}

// spoolChecked takes a slot of the spool gate, opens the blob of dl, copies it
// into a new spool file through a SHA-256 hash, and returns the spool at its
// start and the verified digest only when the size and the digest are the
// ones of the stored archive. It refuses with registry.ErrSpoolsBusy, before
// the blob is opened, when all slots are in use. The returned spool holds the
// slot until its Close; every refusal frees the slot before it returns, also
// the refusal of a canceled request. It also refuses, with the same error, when
// holder has all of its slots.
func (s *Service) spoolChecked(
	ctx context.Context, holder string, dl *pluginDownload,
) (*spoolFile, string, *pluginRefusal) {
	// The slot is taken before the blob store is called, so a download over the
	// bound reads no byte and makes no temp file.
	release, busy := s.spools.acquireFor(holder)
	if busy != nil {
		return nil, "", busy
	}

	spool, digest, refused := s.fillSpool(ctx, dl)
	if refused != nil {
		release()

		return nil, "", refused
	}

	return &spoolFile{File: spool, release: release}, digest, nil
}

// fillSpool opens the blob of dl and copies it into a new spool file through a
// SHA-256 hash. It returns the spool at its start and the verified digest only
// when the size and the digest are the ones of the stored archive.
func (s *Service) fillSpool(ctx context.Context, dl *pluginDownload) (*os.File, string, *pluginRefusal) {
	r, refused := s.openPluginBlob(ctx, dl)
	if refused != nil {
		return nil, "", refused
	}

	defer s.closeQuietly(ctx, r, "blob")

	return s.verifiedSpool(ctx, r, dl.archive.SHA256, dl.archive.Size, dl.archive.Size)
}

// verifiedSpool returns the exact bytes that passed verification. A zero
// size means only the role limit and digest are known for this file.
func (s *Service) verifiedSpool(
	ctx context.Context, r io.Reader, sum string, size, limit int64,
) (*os.File, string, *pluginRefusal) {
	spool, err := os.CreateTemp(s.spoolDir, "dustpan-plugin-*")
	if err != nil {
		return nil, "", readFailed(errArchiveRead)
	}

	// The name goes away at once: the open file stays readable, and nothing is
	// left on the disk when the process stops.
	if err = os.Remove(spool.Name()); err != nil {
		s.closeQuietly(ctx, spool, "spool")

		return nil, "", readFailed(errArchiveRead)
	}

	h := sha256.New()

	n, err := copyChecked(ctx, io.MultiWriter(spool, h), r, limit+1)
	if err != nil {
		s.closeQuietly(ctx, spool, "spool")

		return nil, "", readFailed(readFailure(ctx))
	}

	digest := hex.EncodeToString(h.Sum(nil))
	if n > limit || (size != 0 && n != size) || digest != sum {
		s.closeQuietly(ctx, spool, "spool")

		return nil, "", corrupt()
	}

	if _, err = spool.Seek(0, io.SeekStart); err != nil {
		s.closeQuietly(ctx, spool, "spool")

		return nil, "", readFailed(errArchiveRead)
	}

	return spool, digest, nil
}

// readFailure returns the error of a failed blob read: the error of the
// context when it ended, and a fixed text otherwise.
func readFailure(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", errArchiveRead, err)
	}

	return errArchiveRead
}

// closeQuietly closes a blob reader or a spool file whose content is not sent.
// A failed close changes no answer, so it is logged with a fixed text only.
func (s *Service) closeQuietly(ctx context.Context, c io.Closer, what string) {
	if err := c.Close(); err != nil {
		s.logger.WarnContext(ctx, "close after a plugin download failed",
			slog.String("file", what), slog.String("cause", "close failed"))
	}
}

// copyChecked copies at most limit bytes of src to dst, and stops when ctx
// ends. It returns the count of bytes that it copied.
func copyChecked(ctx context.Context, dst io.Writer, src io.Reader, limit int64) (int64, error) {
	buf := make([]byte, spoolChunkBytes)
	src = io.LimitReader(src, limit)

	var total int64

	for {
		if err := ctx.Err(); err != nil {
			return total, fmt.Errorf("read the stored archive: %w", err)
		}

		n, readErr := src.Read(buf)
		if n > 0 {
			if _, err := dst.Write(buf[:n]); err != nil {
				return total, fmt.Errorf("write the spool: %w", err)
			}

			total += int64(n)
		}

		if errors.Is(readErr, io.EOF) {
			return total, nil
		}

		if readErr != nil {
			return total, fmt.Errorf("read the stored archive: %w", readErr)
		}
	}
}

// pluginEvent names what an audit entry of a plugin download records: the
// namespace; the request, when it is not nil, for the version, the plugin and
// the platform; and the stored archive, when it is not nil, for its SHA-256.
type pluginEvent struct {
	rec  namespace.Namespace
	req  *PluginRequest
	arch *registry.Archive
}

// recordable returns the fields of req that an audit entry may hold: each field
// that is in its allowlist, and an empty text for each other field. The text of
// a hostile request never reaches an entry.
func recordable(rec namespace.Namespace, req PluginRequest) PluginRequest {
	out := PluginRequest{Namespace: rec.Name, Name: "", Version: "", OS: "", Arch: ""}

	addr := registry.Address{Namespace: rec.Name, Kind: registry.KindPlugin, Name: req.Name, System: ""}
	if addr.Validate() == nil {
		out.Name = req.Name
	}

	if registry.ValidateVersion(req.Version) == nil {
		out.Version = req.Version
	}

	if platformPartRE.MatchString(req.OS) {
		out.OS = req.OS
	}

	if platformPartRE.MatchString(req.Arch) {
		out.Arch = req.Arch
	}

	return out
}

// event returns the audit event of a download of dl for req.
func (dl *pluginDownload) event(req *PluginRequest) pluginEvent {
	return pluginEvent{rec: dl.rec, req: req, arch: &dl.archive}
}

// recordPlugin writes the audit entry of a plugin download in the namespace
// of ev. The entry uses a context that outlives the request, so a canceled
// download is recorded too. A failed append is logged with a fixed text and
// counted. It reports whether the entry was written.
func (s *Service) recordPlugin(
	ctx context.Context, c *Caller, ev pluginEvent, outcome audit.Outcome, reason string,
) bool {
	// Defense in depth: do not rely on the caller check of the route.
	// An anonymous request cannot have a successful download entry.
	if c == nil {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonUnauthenticated)

		return false
	}

	rec, req, arch := ev.rec, ev.req, ev.arch

	e := s.entry(c, rec.Name, identity.ActionRegistryRead, rec.Name.String())
	e.Kind = audit.KindToolOperation
	e.Outcome = outcome
	e.Reason = reason
	e.Version = ""
	e.Changes = nil

	if req != nil {
		// Defense in depth: the entry holds a field of the request only when it is
		// in its allowlist, whatever the caller checked before. It does not rely on
		// the route or on validPluginRequest.
		r := recordable(rec, *req)
		e.Version = r.Version
		e.Changes = append(e.Changes, requestChanges(r)...)
	}

	if arch != nil {
		e.Changes = append(e.Changes,
			audit.Change{Key: "registry.archiveSha256", Old: nil, New: arch.SHA256, Layer: "", TakesEffect: ""})
	}

	e.Changes = append(e.Changes, c.urlFacts...)

	if _, err := s.auditor.Append(context.WithoutCancel(ctx), rec.Fence(), e); err != nil {
		// The cause is a fixed text: the error of the audit store can hold a host,
		// a user or a statement, and the log must not carry it.
		s.logger.ErrorContext(ctx, "audit append failed for a plugin download",
			slog.String("namespace", rec.Name.String()), slog.String("outcome", string(outcome)),
			slog.String("cause", "audit store append failed"))
		s.onAudit()

		return false
	}

	return true
}

// checkedReader reads the spool of a checked archive. PluginArchive embeds it
// for its Read method.
type checkedReader = io.Reader

// PluginArchive is a checked plugin archive that is ready to send. Read reads
// the bytes that passed the check.
type PluginArchive struct {
	checkedReader

	svc        *Service
	caller     *Caller
	req        PluginRequest
	dl         pluginDownload
	digest     string
	file       *spoolFile
	closeOnce  sync.Once
	closeErr   error
	finishOnce sync.Once
}

// Name returns the file name of the archive.
func (a *PluginArchive) Name() string { return a.dl.archive.FileName }

// SHA256 returns the SHA-256 of the bytes that passed the check. It is the
// stored SHA-256 of the archive.
func (a *PluginArchive) SHA256() string { return a.digest }

// Size returns the stored size of the archive in bytes.
func (a *PluginArchive) Size() int64 { return a.dl.archive.Size }

// Close releases the archive: it closes the spool and frees its slot of the
// spool bound. A second call returns the result of the first.
func (a *PluginArchive) Close() error {
	a.closeOnce.Do(func() {
		a.closeErr = a.file.Close()
	})

	return a.closeErr
}

// Finish records that the send of the archive failed with sendErr. A nil
// sendErr records nothing. Only the first failure is recorded, and the entry
// never holds the text of sendErr.
func (a *PluginArchive) Finish(ctx context.Context, sendErr error) {
	if sendErr == nil {
		return
	}

	a.finishOnce.Do(func() {
		// The audit failure is logged and counted inside: the send failed
		// already, so nothing is left to refuse.
		a.svc.recordPlugin(ctx, a.caller, a.dl.event(&a.req), audit.OutcomeFailure, reasonSendFailed)
	})
}

// checkPluginState closes the gap between resolving a reference and opening it.
func (s *Service) checkPluginState(ctx context.Context, c *Caller, req PluginRequest, dl *pluginDownload) error {
	addr := registry.Address{Namespace: req.Namespace, Kind: registry.KindPlugin, Name: req.Name, System: ""}
	rel, err := s.store.Get(ctx, addr, req.Version)
	if err != nil {
		s.recordPlugin(ctx, c, dl.event(&req), audit.OutcomeFailure, reasonStoreRead)
		return errReleaseRead
	}
	if rel.State == registry.Revoked {
		s.recordPlugin(ctx, c, dl.event(&req), audit.OutcomeDenied, "version revoked")
		return fmt.Errorf("%w: %s", registry.ErrRevoked, req.Version)
	}
	return nil
}
