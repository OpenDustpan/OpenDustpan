package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"

	"opendustpan.org/opendustpan/internal/registry/releasecheck"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// PluginPublishRequest is a request to publish one plugin release.
type PluginPublishRequest struct {
	Namespace namespace.Name
	// Name is the plugin name, for example "aws-extra".
	Name    string
	Version string
	Files   []StagedFile
}

// PublishPlugin publishes one plugin release from the staged files of req. It
// returns the release as stored, of kind registry.KindPlugin, with no
// protocols and no H1 digest. Each archive must be a gzip stream of a tar
// archive, checked by content. The signature over the checksums file is
// checked against the trusted keys of the namespace before the checksums file
// is parsed, and the SHA-256 of each archive is checked against the checksums
// file. A repeat of a published version with the same content returns that
// release and changes nothing.
//
// It returns registry.ErrInvalid or ErrBadRequest for a request that fails its
// checks (a manifest file included), ErrNotStaged, ErrTooLarge, ErrNoKeys,
// identity.ErrDenied for a caller without the registry publish action on the
// namespace (the check runs before any staged file is read or removed),
// registry.ErrBadSignature, registry.ErrUntrustedKey,
// registry.ErrBadArchive, releasecheck.ErrRefused, registry.ErrVersionExists
// or namespace.ErrFenced. A refused publish stores no release. A refusal after
// the archives are copied to their content keys (a fence or store error when
// the release is recorded) may leave those content keys in the blob store.
//
// A caller with no subject is refused with identity.ErrUnauthenticated and
// writes no entry: the route refuses such a request with 401 first. A namespace
// that does not parse, a namespace that does not exist and a caller that lacks
// the publish action write one denied entry in the installation scope
// (audit.ServerScope), and none in the audit log of a namespace: no namespace
// audit log is known for the first two, and the caller is not authorized for the
// third. A namespace that does not exist and a caller that lacks the publish
// action get the same error, so the answer does not tell whether the namespace
// exists. Each refusal after the authorization writes one denied entry in the
// audit log of the namespace, with a reason class of pluginRefusalReason (also
// "not-staged", "fenced", "store-error" and "internal"). A refusal of the class
// "store-error" or "internal" returns ErrPublishFailed and logs the cause. The
// staged files are removed once prepare succeeds, whatever the result after
// that. A refusal before that point (the caller check, the publish check, the
// request check or prepare) leaves the staged files.
func (s *Service) PublishPlugin(ctx context.Context, c *Caller, req PluginPublishRequest) (registry.Release, error) {
	// A caller with no subject writes no entry here: the route refuses such a
	// request with 401 before this call, and the sign-in failure window of the
	// route records it. An entry from the service would let an unauthenticated
	// caller grow the audit log with each request.
	if err := c.check(); err != nil {
		return registry.Release{}, err
	}

	rec, err := s.publishNamespace(ctx, c, req.Namespace)
	if err != nil {
		return registry.Release{}, err
	}

	// The check comes before any staged file is read or removed, and before any
	// entry in the audit log of the namespace, so a caller without the action
	// touches no file and writes no entry of the namespace.
	if authErr := s.authorizePluginPublish(ctx, c, rec, req.Name); authErr != nil {
		return registry.Release{}, authErr
	}

	version := recordableVersion(req.Version)

	addr, err := checkPluginRequest(req)
	if err != nil {
		return registry.Release{}, s.pluginRefusal(ctx, c, rec, version, err)
	}

	p, err := s.prepare(ctx, addr, PublishRequest{
		Namespace: req.Namespace, Name: req.Name, Version: req.Version, Protocols: nil, Files: req.Files,
	})
	if err != nil {
		return registry.Release{}, s.pluginRefusal(ctx, c, rec, version, err)
	}

	// From here on the staged files go away whatever happens. A caller who
	// retries uploads them again.
	defer func() {
		for i := range p.files {
			s.dropStaged(ctx, p.view, p.files[i].key)
		}
	}()

	rel, err := s.verifyPlugin(ctx, c, p)
	if err != nil {
		return registry.Release{}, s.pluginRefusal(ctx, c, p.rec, version, err)
	}

	if refuseErr := s.refuseOtherContent(ctx, p, rel); refuseErr != nil {
		return registry.Release{}, s.pluginRefusal(ctx, c, p.rec, version, markStoreFailure(refuseErr))
	}

	if moveErr := s.move(ctx, p.view, p.rec.ID, p.files); moveErr != nil {
		return registry.Release{}, s.pluginRefusal(ctx, c, p.rec, version, markStoreFailure(moveErr))
	}

	rel, err = s.record(ctx, c, p, rel)
	if err != nil {
		return registry.Release{}, s.pluginRefusal(ctx, c, p.rec, version, markStoreFailure(err))
	}

	return rel, nil
}

// recordableVersion returns version when it is a valid version, and an empty
// text otherwise, so an audit entry never holds the hostile text of a request.
func recordableVersion(version string) string {
	if registry.ValidateVersion(version) != nil {
		return ""
	}

	return version
}

// errPublishRefused is the one refusal of a plugin publish for a namespace
// that does not exist and for a namespace where the caller lacks the publish
// action. The two give the same error, so the answer does not tell whether a
// namespace exists; only the audit entry tells them apart.
var errPublishRefused = fmt.Errorf("%w: no plugin publish in this namespace", identity.ErrDenied)

// publishNamespace finds the namespace record of a plugin publish. A name that
// does not parse, a namespace that does not exist and a failed read write a
// denied entry in the installation scope with a fixed reason: no namespace
// audit log is known, and the caller is not yet authorized for any namespace.
// The entry of a namespace that does not exist holds the parsed name as text;
// the other two hold no text of the request. A caller can repeat the first two,
// so they go through the shared denial limiter: one entry for each key in a
// window, and the next entry carries the count. A namespace that does not exist
// returns errPublishRefused, the error of a caller without the publish action.
func (s *Service) publishNamespace(ctx context.Context, c *Caller, name namespace.Name) (namespace.Namespace, error) {
	var none namespace.Namespace

	ns, err := namespace.ParseName(name.String())
	if err != nil {
		s.denyServerLimited(ctx, c, identity.ActionRegistryPublish, reasonInvalidRequest)

		return none, fmt.Errorf("%w: the namespace name is not valid", registry.ErrInvalid)
	}

	rec, err := s.namespaces.GetNamespace(ctx, ns)
	if errors.Is(err, namespace.ErrNotFound) {
		// The name parsed, so the entry can hold it as text.
		s.denyServerLimitedWith(ctx, c, serverDenial{
			action: identity.ActionRegistryPublish, outcome: audit.OutcomeDenied, reason: reasonNotFound,
			changes: []audit.Change{namespaceChange(ns)},
		})

		return none, errPublishRefused
	}

	if err != nil {
		s.denyServer(ctx, c, identity.ActionRegistryPublish, audit.OutcomeFailure, reasonStoreRead)
		s.logger.ErrorContext(ctx, "read of a namespace failed for a plugin publish", slog.Any("cause", err))

		return none, ErrPublishFailed
	}

	return rec, nil
}

// authorizePluginPublish checks the registry publish action of c on the
// namespace rec. A denial returns errPublishRefused (it wraps
// identity.ErrDenied), the error of a namespace that does not exist, and
// an authorizer failure returns registry.ErrAuthorizeFailed: the cause goes to
// the log only. Each refusal writes one entry in the installation scope, and
// none in the audit log of the namespace, because a caller that lacks the
// action must not write there. The entry names the subject, the action and the
// namespace as text, and the plugin when its name is valid. A caller can repeat
// the refusal, so the entry goes through the shared denial limiter.
func (s *Service) authorizePluginPublish(
	ctx context.Context, c *Caller, rec namespace.Namespace, plugin string,
) error {
	// Defense in depth: the route authorizes the publish action before it calls
	// the service. This check stays so that a new caller of the service, or a
	// route that lost its check, cannot publish without the action. It does not
	// rely on the route, on the request check or on the signature check.
	err := s.authorizer.Authorize(ctx, c.Principal, identity.ActionRegistryPublish, identity.NamespaceObject(rec.Name))
	if err == nil {
		return nil
	}

	changes := []audit.Change{namespaceChange(rec.Name)}

	addr := registry.Address{Namespace: rec.Name, Kind: registry.KindPlugin, Name: plugin, System: ""}
	if addr.Validate() == nil {
		changes = append(changes,
			audit.Change{Key: "registry.plugin", Old: nil, New: plugin, Layer: "", TakesEffect: ""})
	}

	d := serverDenial{
		action:  identity.ActionRegistryPublish,
		outcome: audit.OutcomeDenied,
		reason:  reasonPublishDeny,
		changes: changes,
	}

	if !errors.Is(err, identity.ErrDenied) {
		s.logger.ErrorContext(ctx, "authorizer failed for a plugin publish", slog.Any("cause", err))

		d.outcome, d.reason = audit.OutcomeFailure, reasonAuthorizeError
		s.denyServerLimitedWith(ctx, c, d)

		return registry.ErrAuthorizeFailed
	}

	s.denyServerLimitedWith(ctx, c, d)

	return errPublishRefused
}

// authorizeProviderPublish checks the registry publish action of c on the
// namespace rec for a provider publish. A denial returns an error that wraps
// identity.ErrDenied, and an authorizer failure returns
// registry.ErrAuthorizeFailed: the cause goes to the log only. Each refusal
// writes one entry in the installation scope, and none in the audit log of the
// namespace, because a caller that lacks the action must not write there. The
// entry names the subject, the action, the namespace and, when it is valid, the
// provider. A caller can repeat the refusal, so the entry goes through the
// shared denial limiter.
func (s *Service) authorizeProviderPublish(
	ctx context.Context, c *Caller, rec namespace.Namespace, provider string,
) error {
	// Defense in depth: the route authorizes the publish action before it calls
	// the service. This check stays so that a new caller of the service, or a
	// route that lost its check, cannot publish without the action. It does not
	// rely on the route, on the request check or on the signature check.
	err := s.authorizer.Authorize(ctx, c.Principal, identity.ActionRegistryPublish, identity.NamespaceObject(rec.Name))
	if err == nil {
		return nil
	}

	changes := []audit.Change{namespaceChange(rec.Name)}

	addr := registry.Address{Namespace: rec.Name, Kind: registry.KindProvider, Name: provider, System: ""}
	if addr.Validate() == nil {
		changes = append(changes,
			audit.Change{Key: "registry.provider", Old: nil, New: provider, Layer: "", TakesEffect: ""})
	}

	d := serverDenial{
		action:  identity.ActionRegistryPublish,
		outcome: audit.OutcomeDenied,
		reason:  reasonPublishDeny,
		changes: changes,
	}

	if !errors.Is(err, identity.ErrDenied) {
		s.logger.ErrorContext(ctx, "authorizer failed for a provider publish", slog.Any("cause", err))

		d.outcome, d.reason = audit.OutcomeFailure, reasonAuthorizeError
		s.denyServerLimitedWith(ctx, c, d)

		return registry.ErrAuthorizeFailed
	}

	s.denyServerLimitedWith(ctx, c, d)

	return fmt.Errorf("%w: no provider publish in this namespace", identity.ErrDenied)
}

// checkPluginRequest checks a plugin request before any read of the store or
// of the blob store. Every field comes from outside the process. A plugin has
// no manifest file, so a request with one is refused.
func checkPluginRequest(req PluginPublishRequest) (registry.Address, error) {
	addr := registry.Address{Namespace: req.Namespace, Kind: registry.KindPlugin, Name: req.Name, System: ""}
	if err := addr.Validate(); err != nil {
		return addr, fmt.Errorf("check the address: %w", err)
	}

	if err := registry.ValidateVersion(req.Version); err != nil {
		return addr, fmt.Errorf("check the version: %w", err)
	}

	if err := checkFileList(req.Files); err != nil {
		return addr, err
	}

	// Defense in depth: verifyPlugin refuses a manifest file too. This check
	// stays so that the request is refused before any store or blob read. It
	// does not rely on verifyPlugin.
	for _, f := range req.Files {
		if f.Role == RoleManifest {
			return addr, fmt.Errorf("%w: a plugin release has no manifest file: remove %s", ErrBadRequest, f.Name)
		}
	}

	return addr, nil
}

// pluginRefusal records a refused plugin publish after the caller passed the
// authorization. Every refusal writes one denied entry in the audit log of the
// namespace, with the reason class of pluginRefusalReason, and none returns
// with no entry (fail closed). A refusal of the class "store-error" or
// "internal" returns ErrPublishFailed and logs the cause: the error of a store
// can hold a host, a user or a statement, and the caller must not see it.
func (s *Service) pluginRefusal(
	ctx context.Context, c *Caller, rec namespace.Namespace, version string, err error,
) error {
	if err == nil {
		return nil
	}

	reason := pluginRefusalReason(err)

	s.deny(ctx, c, rec, version, reason)

	if reason == reasonStoreError || reason == reasonInternal {
		s.logger.ErrorContext(ctx, "plugin publish failed",
			slog.String("reason", reason), slog.Any("cause", err))

		return ErrPublishFailed
	}

	return err
}

// verifyPlugin measures the staged files of a plugin publish, runs the checks
// in the fixed order and returns the release to store. The order is: the
// content of each archive, the signature over the raw bytes of the checksums
// file, the parse of the checksums file, then the names and the hashes of the
// archive set. It writes nothing to a content key.
func (s *Service) verifyPlugin(ctx context.Context, c *Caller, p publishing) (registry.Release, error) {
	if err := s.measureAllWith(ctx, p.view, p.files, (*measured).readPlugin); err != nil {
		return registry.Release{}, err
	}

	sorted := sortByRole(p.files)

	// Defense in depth: checkFileList refuses a request without one checksums
	// file and one signature. This check stays so that a change of the request
	// check cannot send a missing file to the verifier. It does not rely on
	// the request check.
	if sorted.sums == nil || sorted.sig == nil {
		return registry.Release{}, fmt.Errorf("%w: the release needs a checksums file and a signature", ErrBadRequest)
	}

	// Defense in depth: checkPluginRequest refuses a manifest file. This check
	// stays so that a change of the request check cannot attach a manifest to a
	// plugin release. It does not rely on the request check.
	if sorted.manifest != nil {
		return registry.Release{}, fmt.Errorf("%w: a plugin release has no manifest file", ErrBadRequest)
	}

	// The signature is checked before the checksums file is parsed, so no parser
	// reads bytes that nobody signed.
	fingerprint, err := s.verifySums(ctx, p.rec, sorted.sums, sorted.sig)
	if err != nil {
		return registry.Release{}, err
	}

	parsed, err := releasecheck.ParseSums(sorted.sums.Name, sorted.sums.bytes)
	if err != nil {
		return registry.Release{}, fmt.Errorf("parse the checksums file: %w: %w", releasecheck.ErrRefused, err)
	}

	rel, err := releasecheck.CheckPlugin(p.addr, p.req.Version, sorted.set, parsed)
	if err != nil {
		return registry.Release{}, fmt.Errorf("check the archive set: %w", err)
	}

	rel.KeyFingerprint = fingerprint
	rel.Files = storedFiles(p.files)
	rel.PublishedBy = c.Principal.Subject
	rel.PublishedAt = s.now().UTC()

	if err = rel.Validate(); err != nil {
		return registry.Release{}, fmt.Errorf("check the release: %w: %w", errReleaseRefused, err)
	}

	return rel, nil
}

// readPlugin reads the bytes of f from r, at most limit bytes, as read does
// for a provider. It keeps the bytes of a checksums file and of a signature
// file. It checks a plugin archive at once with checkPluginArchive and drops
// its bytes, so the publish holds at most one archive in memory. The check
// runs before the hash is kept, so an archive that is not a gzip stream of a
// tar archive reaches no hash check and no signature check.
func (f *measured) readPlugin(r io.Reader, limit int64) error {
	held, m, err := f.readHeld(r, limit)
	if err != nil {
		return err
	}

	if f.Role == RoleArchive {
		if archiveErr := checkPluginArchive(f.Name, held); archiveErr != nil {
			return archiveErr
		}
	} else {
		f.bytes = held
	}

	f.sum, f.size = m.sum(), m.n

	return nil
}

// checkPluginArchive returns registry.ErrBadArchive when data is not a gzip
// stream of a tar archive that holds at least one regular file and only safe
// entries. The bytes come from outside the process. The check reads every
// entry with the unpack bounds of a provider archive: the count of entries,
// the bytes of one file, and the bytes of the tar stream, which must stay
// below the smaller of the total bound and the ratio bound over the
// compressed size. It refuses a link and every entry type other than a
// regular file and a directory, an entry name that leaves the directory, a
// repeated name, and a gzip stream with a bad trailer.
func checkPluginArchive(name string, data []byte) error {
	raw := bytes.NewReader(data)

	gz, err := gzip.NewReader(raw)
	if err != nil {
		return fmt.Errorf("%w: %s is not a gzip stream", registry.ErrBadArchive, name)
	}

	// The archive is one gzip member. The reader stops at the end of the first
	// member, so the bytes after it stay in raw and the check below sees them.
	gz.Multistream(false)

	bound := min(int64(maxUnpackedBytes), maxUnpackRatio*int64(len(data)))
	stream := &io.LimitedReader{R: gz, N: bound + 1}

	walkErr := walkPluginTar(name, tar.NewReader(stream))

	// The rest of the gzip stream is read to its end, so that the trailer and
	// its checksum are checked.
	if walkErr == nil {
		if _, drainErr := io.Copy(io.Discard, stream); drainErr != nil {
			walkErr = fmt.Errorf("%w: %s is not a complete gzip stream", registry.ErrBadArchive, name)
		}
	}

	closeErr := gz.Close()

	if boundErr := streamWithinBound(name, stream); boundErr != nil {
		return boundErr
	}

	if walkErr != nil {
		return walkErr
	}

	if closeErr != nil {
		return fmt.Errorf("%w: %s is not a complete gzip stream", registry.ErrBadArchive, name)
	}

	// Defense in depth: the size bound of the upload and the ratio bound limit
	// what the archive can unpack to. This check stays so that an archive padded
	// with empty gzip members, a second member or other bytes after the first
	// member is refused whatever its size. It does not rely on either bound.
	if raw.Len() > 0 {
		return fmt.Errorf("%w: %s has bytes after its first gzip member", registry.ErrBadArchive, name)
	}

	return nil
}

// streamWithinBound returns registry.ErrBadArchive when the walk used the whole
// bound of the tar stream. The reader holds one byte more than the bound, so a
// stream that is cut at the bound leaves no byte to read.
//
// The bound is checked on the real bytes of the stream, never on a header size,
// so a lying header cannot pass it. This check stays when the tar walk fails on
// the cut stream too: it does not rely on the walk.
func streamWithinBound(name string, stream *io.LimitedReader) error {
	if stream.N <= 0 {
		return fmt.Errorf(
			"%w: %s unpacks to more than %d bytes or more than %d times its size",
			registry.ErrBadArchive, name, maxUnpackedBytes, maxUnpackRatio,
		)
	}

	return nil
}

// walkPluginTar reads every entry of tr and checks it. It returns
// registry.ErrBadArchive for a stream that is not a tar archive, an unsafe
// entry, a limit past the bound, or an archive without a regular file.
func walkPluginTar(name string, tr *tar.Reader) error {
	seen := map[string]bool{}
	entries, files := 0, 0

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("%w: %s is not a gzip stream of a tar archive", registry.ErrBadArchive, name)
		}

		entries++
		if entries > maxUnpackedFiles {
			return fmt.Errorf("%w: %s holds more than %d entries", registry.ErrBadArchive, name, maxUnpackedFiles)
		}

		isFile, entryErr := readPluginEntry(tr, hdr, seen)
		if entryErr != nil {
			return entryErr
		}

		if isFile {
			files++
		}
	}

	if files == 0 {
		return fmt.Errorf("%w: %s holds no file", registry.ErrBadArchive, name)
	}

	return nil
}

// readPluginEntry checks one tar entry and reads the real bytes of a regular
// file with the per-file bound. It counts real bytes, never the header size,
// so a lying header cannot pass the bound. It reports whether the entry is a
// regular file.
func readPluginEntry(tr *tar.Reader, hdr *tar.Header, seen map[string]bool) (bool, error) {
	isFile, err := checkPluginEntry(hdr, seen)
	if err != nil || !isFile {
		return false, err
	}

	n, err := io.Copy(io.Discard, io.LimitReader(tr, maxUnpackedFileBytes+1))
	if err != nil {
		return false, fmt.Errorf("%w: entry %q cannot be read", registry.ErrBadArchive, hdr.Name)
	}

	if n > maxUnpackedFileBytes {
		return false, fmt.Errorf(
			"%w: entry %q is over %d bytes", registry.ErrBadArchive, hdr.Name, maxUnpackedFileBytes,
		)
	}

	return true, nil
}

// checkPluginEntry checks the name and the type of one tar entry, and reports
// whether it is a regular file. Only a regular file and a directory pass: a
// symlink, a hard link and every other type are refused, so no entry points
// outside the directory.
func checkPluginEntry(hdr *tar.Header, seen map[string]bool) (bool, error) {
	if err := checkEntryName(hdr.Name); err != nil {
		return false, err
	}

	folded := strings.ToLower(path.Clean(hdr.Name))

	switch hdr.Typeflag {
	case tar.TypeDir:
		return false, nil
	case tar.TypeReg:
	default:
		return false, fmt.Errorf("%w: entry %q is not a regular file or a directory", registry.ErrBadArchive, hdr.Name)
	}

	if seen[folded] {
		return false, fmt.Errorf("%w: duplicate entry %q", registry.ErrBadArchive, hdr.Name)
	}

	seen[folded] = true

	return true, nil
}
