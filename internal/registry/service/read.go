package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// File is one file of a published provider release, found by its SHA-256.
type File struct {
	Name   string
	SHA256 string
	Size   int64
}

// Releases returns the releases of the provider name in ns, from the lowest
// version to the highest. It returns registry.ErrNotFound for a namespace that
// does not exist and for a provider with no release, so a caller cannot tell
// the two apart.
func (s *Service) Releases(ctx context.Context, ns namespace.Name, name string) ([]registry.Release, error) {
	return s.providerReleases(ctx, ns, name, s.store.List)
}

func (s *Service) providerReleases(ctx context.Context, ns namespace.Name, name string,
	list func(context.Context, registry.Address) ([]registry.Release, error),
) ([]registry.Release, error) {
	addr := registry.Address{Namespace: ns, Kind: registry.KindProvider, Name: name, System: ""}
	if err := addr.Validate(); err != nil {
		return nil, fmt.Errorf("check the address: %w", err)
	}

	if _, err := s.namespaces.GetNamespace(ctx, ns); err != nil {
		return nil, notFound(err)
	}

	out, err := list(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("list releases: %w", err)
	}

	if len(out) == 0 {
		return nil, registry.ErrNotFound
	}

	return out, nil
}

// ErrNamespaceMoved reports a read of a registry address with a namespace ID
// whose name now belongs to another namespace. It wraps registry.ErrNotFound.
var ErrNamespaceMoved = fmt.Errorf(
	"%w: the name of the namespace now belongs to another namespace", registry.ErrNotFound,
)

// checkNamespaceID checks that the namespace ns still has the ID id. An empty
// id is an address with a name, which any namespace of this name serves. A
// caller checks after its reads of the releases. A match shows that ns has the ID
// now. It does not show who had the name before: a name that went to another
// namespace and came back between two reads passes. No code gives a name away
// today.
func (s *Service) checkNamespaceID(ctx context.Context, ns namespace.Name, id namespace.ID) error {
	if id == "" {
		return nil
	}

	rec, err := s.namespaces.GetNamespace(ctx, ns)
	if err != nil {
		return notFound(err)
	}

	// Defense in depth: the resolver of the route finds the name of the ID. This
	// check stays so that a namespace that took the name after that read is never
	// served. It does not rely on the resolver.
	if rec.Name != ns || rec.ID != id {
		return ErrNamespaceMoved
	}

	return nil
}

// ServableReleases returns the releases of the provider name in ns whose
// files have no corruption flags and whose signing key the namespace still
// trusts. It sorts them from the lowest version to the highest.
// A release of a removed key is left out, because the registry serves
// no download of it and a client that picks it fails. It returns
// registry.ErrNotFound as Releases does, also when the namespace trusts the
// key of no release.
// With an ID that is not empty, it returns ErrNamespaceMoved when the namespace
// ns no longer has this ID.
func (s *Service) ServableReleases(
	ctx context.Context, ns namespace.Name, name string, id namespace.ID,
) ([]registry.Release, error) {
	if err := s.checkNamespaceID(ctx, ns, id); err != nil {
		return nil, err
	}

	// Both indexes read the committed file flags on each request.
	all, err := s.providerReleases(ctx, ns, name, s.store.ListUnflagged)
	if err != nil {
		return nil, err
	}

	keys, err := s.keys.Keys(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("read the trusted keys: %w", err)
	}

	trusted := make(map[string]bool, len(keys))
	for _, k := range keys {
		trusted[k.Key.Fingerprint] = true
	}

	out := make([]registry.Release, 0, len(all))

	for i := range all {
		if all[i].State.Indexed() && trusted[all[i].KeyFingerprint] {
			out = append(out, all[i])
		}
	}

	if idErr := s.checkNamespaceID(ctx, ns, id); idErr != nil {
		return nil, idErr
	}

	if len(out) == 0 {
		return nil, registry.ErrNotFound
	}

	return out, nil
}

// Release returns the release of version of the provider name in ns. It returns
// registry.ErrNotFound for a namespace, a provider or a version that does not
// exist.
func (s *Service) Release(ctx context.Context, ns namespace.Name, name, version string) (registry.Release, error) {
	return s.releaseAt(
		ctx,
		registry.Address{Namespace: ns, Kind: registry.KindProvider, Name: name, System: ""},
		version,
	)
}

// releaseAt returns the release of version at addr, with the errors of Release.
func (s *Service) releaseAt(ctx context.Context, addr registry.Address, version string) (registry.Release, error) {
	if err := addr.Validate(); err != nil {
		return registry.Release{}, fmt.Errorf("check the address: %w", err)
	}

	if _, err := s.namespaces.GetNamespace(ctx, addr.Namespace); err != nil {
		return registry.Release{}, notFound(err)
	}

	rel, err := s.store.Get(ctx, addr, version)
	if err != nil {
		return registry.Release{}, fmt.Errorf("get release: %w", err)
	}

	return rel, nil
}

// SigningKey returns the trusted key that signed rel. It returns
// registry.ErrKeyNotFound when the namespace no longer trusts that key, and the
// registry then serves no download of the release (fail closed).
func (s *Service) SigningKey(ctx context.Context, rel registry.Release) (registry.TrustedKey, error) {
	keys, err := s.keys.Keys(ctx, rel.Address.Namespace)
	if err != nil {
		return registry.TrustedKey{}, fmt.Errorf("read the trusted keys: %w", err)
	}

	for _, k := range keys {
		if k.Key.Fingerprint == rel.KeyFingerprint {
			return k.Key, nil
		}
	}

	return registry.TrustedKey{}, registry.ErrKeyNotFound
}

// FileOf finds the file of rel with the SHA-256 sum: the checksums file, the
// signature file or an archive. It returns false when rel has no such file.
func FileOf(rel registry.Release, sum string) (File, bool) {
	var none File

	switch {
	case rel.SumsSHA256 == sum && rel.SumsFile != "":
		return File{Name: rel.SumsFile, SHA256: rel.SumsSHA256, Size: 0}, true
	case rel.SignatureSHA256 == sum && rel.SignatureFile != "":
		return File{Name: rel.SignatureFile, SHA256: rel.SignatureSHA256, Size: 0}, true
	}

	for _, a := range rel.Archives {
		if a.SHA256 == sum {
			return File{Name: a.FileName, SHA256: a.SHA256, Size: a.Size}, true
		}
	}

	return none, false
}

// Open opens a file of a published release. The file must be a file of the
// release: a content key is never opened by its hash alone, so a hash of a
// staged file, of another release or of another namespace opens nothing. The
// caller closes the reader. It returns registry.ErrNotFound for a file that the
// release does not hold, and for a blob that is missing.
func (s *Service) Open(
	ctx context.Context, ns namespace.Name, name, version, sum string,
) (File, io.ReadCloser, error) {
	return s.openAt(
		ctx,
		registry.Address{Namespace: ns, Kind: registry.KindProvider, Name: name, System: ""},
		version,
		sum,
	)
}

// openAt opens a file of the release of version at addr, with the rules of Open.
func (s *Service) openAt(
	ctx context.Context, addr registry.Address, version, sum string,
) (File, io.ReadCloser, error) {
	rel, err := s.releaseAt(ctx, addr, version)
	if err != nil {
		return File{}, nil, err
	}

	if rel.State == registry.Revoked {
		s.refuseSignedFile(ctx, addr, version, audit.OutcomeDenied, reasonVersionRevoked)

		return File{}, nil, fmt.Errorf("%w: %s", registry.ErrRevoked, version)
	}
	file, ok := FileOf(rel, sum)
	if !ok {
		return File{}, nil, registry.ErrNotFound
	}

	rec, err := s.namespaces.GetNamespace(ctx, addr.Namespace)
	if err != nil {
		return File{}, nil, notFound(err)
	}

	view, err := s.scope(rec)
	if err != nil {
		return File{}, nil, err
	}

	key, err := registry.BlobKey(rec.ID, sum)
	if err != nil {
		return File{}, nil, fmt.Errorf("make the content key: %w", err)
	}

	if addr.Kind == registry.KindProvider {
		// Fail closed: a release with a flagged file serves no file, also an
		// intact one, so that a client with a pinned version or a lock file
		// cannot install a part of it.
		if flagErr := s.refuseFlagged(ctx, rel); flagErr != nil {
			return File{}, nil, flagErr
		}

		verified, body, openErr := s.checkedProviderFile(ctx, rel, file, view, key)
		if errors.Is(openErr, ErrIntegrity) {
			s.flagProviderFile(ctx, rec, rel, file)
		}
		return verified, body, openErr
	}

	r, err := view.Get(ctx, key)
	if errors.Is(err, blob.ErrNotFound) {
		return File{}, nil, registry.ErrNotFound
	}

	if err != nil {
		return File{}, nil, fmt.Errorf("open the file: %w", err)
	}

	return file, r, nil
}

// flagTimeout bounds the write of a file flag. The write does not stop when
// the client goes away, so that each server records the failure it saw.
const flagTimeout = 5 * time.Second

// integritySubject is the subject of the audit entry of a file flag. The
// server writes the flag, not the client of the download that found the
// damage.
const integritySubject = "registry-integrity-check"

// flagProviderFile records the failed integrity check of file in rel, so that
// every server leaves the release out of its indexes and refuses its files.
// The store appends the audit entry only when the flag is new. The download
// still fails when the store cannot record the flag.
func (s *Service) flagProviderFile(ctx context.Context, rec namespace.Namespace, rel registry.Release, file File) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flagTimeout)
	defer cancel()

	e := s.serverEntry(nil, serverDenial{
		action:  identity.ActionRegistryRead,
		outcome: audit.OutcomeSuccess,
		reason:  reasonFileFlagged,
		changes: []audit.Change{
			{Key: "registry.corruptFile", Old: nil, New: file.SHA256, Layer: "", TakesEffect: ""},
		},
	})
	e.Subject = integritySubject
	e.Kind = audit.KindChange
	e.Namespace = rec.Name
	e.Object = rel.Address.Label() + "@" + rel.Version
	e.Version = rel.Version

	ref := registry.FileRef{Address: rel.Address, Version: rel.Version, SHA256: file.SHA256}
	if err := s.store.FlagProviderFile(wctx, ref, rec.Fence(), e); err != nil {
		s.logger.ErrorContext(ctx, "cannot flag the corrupt provider file",
			slog.String("namespace", logText(rel.Address.Namespace.String())),
			slog.String("provider", logText(rel.Address.Name)),
			slog.String("version", logText(rel.Version)),
			slog.String("sha256", logText(file.SHA256)),
			slog.Any("cause", err))
	}
}

// logText removes CR and LF from a value of a log line.
func logText(v string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(v)
}

// ProviderFileFlags returns the SHA-256 of each file of the provider release
// at version that failed its integrity check, in order. It returns
// registry.ErrNotFound as Release does.
func (s *Service) ProviderFileFlags(ctx context.Context, ns namespace.Name, name, version string) ([]string, error) {
	addr := registry.Address{Namespace: ns, Kind: registry.KindProvider, Name: name, System: ""}
	if err := addr.Validate(); err != nil {
		return nil, fmt.Errorf("check the address: %w", err)
	}

	if _, err := s.namespaces.GetNamespace(ctx, ns); err != nil {
		return nil, notFound(err)
	}

	flags, err := s.store.ProviderFileFlags(ctx, addr, version)
	if err != nil {
		return nil, fmt.Errorf("read the provider file flags: %w", err)
	}

	return flags, nil
}

// ServableRelease returns the release of version of the provider name in ns,
// as Release does, and registry.ErrFileCorrupt for a release with a flagged
// file. A caller that issues a download of the release uses it. With an ID that
// is not empty, it returns ErrNamespaceMoved when the namespace ns no longer has
// this ID.
func (s *Service) ServableRelease(
	ctx context.Context, ns namespace.Name, name, version string, id namespace.ID,
) (registry.Release, error) {
	if err := s.checkNamespaceID(ctx, ns, id); err != nil {
		return registry.Release{}, err
	}

	rel, err := s.Release(ctx, ns, name, version)
	if err != nil {
		return registry.Release{}, err
	}

	flags, err := s.store.ProviderFileFlags(ctx, rel.Address, rel.Version)
	if err != nil {
		// Fail closed: a flag that cannot be read serves no download.
		return registry.Release{}, fmt.Errorf("read the provider file flags: %w", err)
	}

	if idErr := s.checkNamespaceID(ctx, ns, id); idErr != nil {
		return registry.Release{}, idErr
	}

	if len(flags) > 0 {
		return registry.Release{}, fmt.Errorf("%w: version %s", registry.ErrFileCorrupt, rel.Version)
	}

	return rel, nil
}

// refuseFlagged returns registry.ErrFileCorrupt and writes the denied entry of
// the signed file route when rel has a flagged file. A flag that cannot be
// read refuses the file too (fail closed).
func (s *Service) refuseFlagged(ctx context.Context, rel registry.Release) error {
	flags, err := s.store.ProviderFileFlags(ctx, rel.Address, rel.Version)
	if err != nil {
		s.refuseSignedFile(ctx, rel.Address, rel.Version, audit.OutcomeFailure, reasonFlagsUnreadable)

		return fmt.Errorf("read the provider file flags: %w", err)
	}

	if len(flags) > 0 {
		s.refuseSignedFile(ctx, rel.Address, rel.Version, audit.OutcomeDenied, reasonReleaseFlagged)

		return fmt.Errorf("%w: version %s", registry.ErrFileCorrupt, rel.Version)
	}

	return nil
}

// notFound maps a missing namespace to registry.ErrNotFound, and keeps every
// other error.
func notFound(err error) error {
	if errors.Is(err, namespace.ErrNotFound) {
		return registry.ErrNotFound
	}

	return fmt.Errorf("find namespace: %w", err)
}

// OpenFile opens a file of a published release by its SHA-256, as Open does,
// and returns its size. The size is zero for a checksums file and a signature
// file, which the release does not measure.
func (s *Service) OpenFile(
	ctx context.Context, ns namespace.Name, name, version, sum string,
) (int64, io.ReadCloser, error) {
	file, r, err := s.Open(ctx, ns, name, version, sum)
	if err != nil {
		return 0, nil, err
	}

	return file.Size, r, nil
}

// Providers returns one page of the names of the providers in ns that have at
// least one release, ordered by name, and the cursor of the next page. The
// cursor after is the cursor of the page before, and it is empty for the
// first page. The next cursor is empty when this page is the last one. It
// returns an empty list for a namespace with no provider, and
// registry.ErrNotFound for a namespace that does not exist.
func (s *Service) Providers(
	ctx context.Context, ns namespace.Name, after string, limit int,
) ([]string, string, error) {
	// Defense in depth: the HTTP handler gets ns from a checked route and the
	// namespace lookup below also refuses an unknown name; this check stays so
	// that a new caller cannot reach the store with a name that is not valid.
	if _, err := namespace.ParseName(string(ns)); err != nil {
		return nil, "", fmt.Errorf("%w: %w", registry.ErrNotFound, err)
	}

	if _, err := s.namespaces.GetNamespace(ctx, ns); err != nil {
		return nil, "", notFound(err)
	}

	addrs, next, err := s.store.Addresses(ctx, ns, registry.KindProvider, after, limit)
	if err != nil {
		return nil, "", fmt.Errorf("list providers: %w", err)
	}

	out := make([]string, 0, len(addrs))
	for i := range addrs {
		out = append(out, addrs[i].Name)
	}

	return out, next, nil
}

// reasonFileFlagged is the audit reason of a new file flag: the stored bytes
// of the file do not match its digest.
const reasonFileFlagged = "digest mismatch: the server flagged the provider file"

// reasonReleaseFlagged is the audit reason of a refused file of a provider
// release that has a flagged file.
const reasonReleaseFlagged = "provider release has a file that failed its checksum"

// reasonFlagsUnreadable is the audit reason of a refused file of a provider
// release whose file flags the store cannot read.
const reasonFlagsUnreadable = "provider file flags cannot be read"

// reasonProviderCorrupt is the audit reason of a stored provider file whose
// bytes do not match the stored size or SHA-256.
const reasonProviderCorrupt = "stored provider file fails its checksum"

// checkedProviderFile takes a slot of the spool gate, opens the blob at key,
// copies it into a spool file through a SHA-256 hash, and returns the spool at
// its start only when the bytes match the stored file. A handler can send no
// header before this check, and the spool is the file that was checked:
// reopening the blob after the check could serve other bytes. The returned
// spool holds the slot until its Close; every refusal frees the slot and
// writes its audit entry before it returns.
func (s *Service) checkedProviderFile(
	ctx context.Context, rel registry.Release, file File, view *blob.Scoped, key blob.Key,
) (File, io.ReadCloser, error) {
	// The slot is taken before the blob store is called, so a download over the
	// bound reads no byte and makes no temp file. The holder of a signed URL can
	// repeat the request, so the entry goes through the shared denial limiter.
	// No principal holds this download: only the server-wide bound applies.
	release, busy := s.spools.acquireUnowned()
	if busy != nil {
		s.denyServerLimitedWith(ctx, nil, serverDenial{
			action: identity.ActionRegistryRead, outcome: busy.outcome, reason: busy.reason, changes: nil,
		})

		return File{}, nil, busy.err
	}

	spool, refused := s.providerSpool(ctx, rel, file, view, key)
	if refused != nil {
		release()

		if errors.Is(refused.err, registry.ErrNotFound) {
			return File{}, nil, refused.err
		}

		reason := refused.reason
		if reason == reasonCorrupt {
			reason = reasonProviderCorrupt
		}

		s.refuseSignedFile(ctx, rel.Address, rel.Version, refused.outcome, reason)

		return File{}, nil, refused.err
	}

	return file, &spoolFile{File: spool, release: release}, nil
}

// providerSpool opens the blob at key and returns a spool file with its
// verified bytes. A missing blob gives registry.ErrNotFound and no entry, as
// the other files of the registry protocol do.
func (s *Service) providerSpool(
	ctx context.Context, rel registry.Release, file File, view *blob.Scoped, key blob.Key,
) (*os.File, *pluginRefusal) {
	limit := s.providerFileLimit(rel, file)
	if limit <= 0 {
		return nil, corrupt()
	}

	r, err := view.Get(ctx, key)
	if errors.Is(err, blob.ErrNotFound) {
		return nil, &pluginRefusal{
			outcome: audit.OutcomeFailure, reason: reasonBlobMissing, err: registry.ErrNotFound, limited: false,
		}
	}

	if err != nil {
		return nil, readFailed(readFailure(ctx))
	}

	defer s.closeQuietly(ctx, r, "blob")

	spool, _, refused := s.verifiedSpool(ctx, r, file.SHA256, file.Size, limit)

	return spool, refused
}

// providerFileLimit returns the largest size of file: the publish limit of a
// checksums file or a signature file, and the stored size of an archive. It
// returns zero for a stored size that a publish cannot store, and the caller
// then opens no blob.
func (s *Service) providerFileLimit(rel registry.Release, file File) int64 {
	switch {
	case file.SHA256 == rel.SumsSHA256 && rel.SumsFile != "":
		return s.limitOf(RoleSums)
	case file.SHA256 == rel.SignatureSHA256 && rel.SignatureFile != "":
		return s.limitOf(RoleSignature)
	// Defense in depth: the publish refuses an archive over the request limit,
	// and the release store refuses a size that is not positive. This check
	// stays so that a stored row with another size opens no blob and makes no
	// spool file of that size. It does not rely on the publish or on the store.
	case file.Size > 0 && file.Size <= s.RequestBytes():
		return file.Size
	default:
		return 0
	}
}
