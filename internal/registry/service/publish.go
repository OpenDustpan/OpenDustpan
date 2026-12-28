package service

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/registry/releasecheck"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// Bounds of the work of the use cases.
const (
	// cleanupTimeout bounds the removal of a staged file after the request ended.
	cleanupTimeout = 30 * time.Second
	// maxFilesOfRequest is the most files of one publish: every archive, the
	// checksums file and the signature file.
	maxFilesOfRequest = registry.MaxArchives + 2
)

// Staged is a file that the server stored under a staging key. The SHA-256 and
// the size are the values that the server computed while it wrote the file.
type Staged struct {
	Token  string
	SHA256 string
	Size   int64
}

// Stage stores body under a new staging key of ns and returns its token. The
// file is not readable through the registry: only a publish moves it to its
// content key, after every check. A staged file that no publish moved is
// removed after StagingGrace, when a later stage in the namespace sweeps the
// staging directory.
func (s *Service) Stage(ctx context.Context, c *Caller, ns namespace.Name, body io.Reader) (Staged, error) {
	if err := c.check(); err != nil {
		return Staged{}, err
	}

	rec, err := s.namespaces.GetNamespace(ctx, ns)
	if err != nil {
		return Staged{}, fmt.Errorf("find namespace: %w", err)
	}

	view, err := s.scope(rec)
	if err != nil {
		return Staged{}, err
	}

	token, err := newToken()
	if err != nil {
		return Staged{}, err
	}

	key, err := registry.StagingKey(rec.ID, token)
	if err != nil {
		return Staged{}, fmt.Errorf("make the staging key: %w", err)
	}

	s.sweepStaging(ctx, view, rec.ID)

	m := newMeasure(body, s.RequestBytes())

	if putErr := view.Put(ctx, key, m); putErr != nil {
		s.dropStaged(ctx, view, key)

		if errors.Is(putErr, ErrTooLarge) {
			return Staged{}, s.UploadTooLarge()
		}

		return Staged{}, fmt.Errorf("store the staged file: %w", putErr)
	}

	// Defense in depth: the reader stops the write at the limit. This check stays
	// so that a store that ignores the error of the reader cannot keep a file above
	// the limit, and an empty file never becomes a release.
	if m.n > s.RequestBytes() || m.n == 0 {
		s.dropStaged(ctx, view, key)

		if m.n == 0 {
			return Staged{}, fmt.Errorf("%w: the file is empty", ErrBadRequest)
		}

		return Staged{}, s.UploadTooLarge()
	}

	return Staged{Token: token, SHA256: m.sum(), Size: m.n}, nil
}

// dropStaged removes a staged file after a failed or refused write. It uses a
// context that outlives the request, so a canceled request still cleans up.
func (s *Service) dropStaged(ctx context.Context, view *blob.Scoped, key blob.Key) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	// Delete of a missing key is not an error. A failed delete leaves the file to
	// the sweep after the grace period.
	_ = view.Delete(cleanup, key) //nolint:errcheck // Best effort: the sweep removes what stays.
}

// sweepStaging removes the staged files of the namespace that are older than
// StagingGrace. It is best effort and bounded.
func (s *Service) sweepStaging(ctx context.Context, view *blob.Scoped, id namespace.ID) {
	dir, err := registry.StagingKey(id, "aaaaaaaaaaaaaaaaaaaa")
	if err != nil {
		return
	}

	prefix := dir.String()[:len(dir.String())-len("aaaaaaaaaaaaaaaaaaaa")]

	cutoff := s.now().Add(-StagingGrace)
	seen := 0

	// The walk stops after maxStagedPerSweep files, so a sweep stays bounded.
	err = blob.Walk(ctx, view, prefix, func(o blob.Object) error {
		if seen >= maxStagedPerSweep {
			return errSweepBound
		}

		seen++

		if o.ModifiedAt.Before(cutoff) {
			s.dropStaged(ctx, view, o.Key)
		}

		return nil
	})
	if err != nil && !errors.Is(err, errSweepBound) {
		// A failed listing leaves the rest to the next sweep.
		return
	}
}

// FileRole says what a staged file is in a release.
type FileRole string

// The roles of the files of a provider release.
const (
	RoleSums      FileRole = "sums"
	RoleSignature FileRole = "signature"
	RoleArchive   FileRole = "archive"
	// RoleManifest is the manifest file of the release tools,
	// terraform-registry-manifest.json, that lists the plugin protocol
	// versions. A request has at most one.
	RoleManifest FileRole = "manifest"
)

// StagedFile names one staged file of a publish: its role, the file name that
// the release keeps, and the token that Stage gave.
type StagedFile struct {
	Role  FileRole
	Name  string
	Token string
}

// PublishRequest is a request to publish one provider release.
type PublishRequest struct {
	// NamespaceID pins an ID address to the namespace resolved by the route.
	NamespaceID namespace.ID
	Namespace   namespace.Name
	// Name is the provider type, for example "payments".
	Name    string
	Version string
	// Protocols are the plugin protocol versions that the publisher states.
	// With a manifest file, they must equal the protocols of the manifest.
	Protocols []string
	Files     []StagedFile
}

// measured is a staged file after the server measured it again.
type measured struct {
	StagedFile

	key  blob.Key
	sum  string
	size int64
	md5  string
	// bytes holds the bytes of a checksums file, a signature file or a
	// manifest file. It stays
	// nil for a provider archive: the measure step unpacks the archive and
	// drops its bytes before it reads the next file.
	bytes []byte
	// facts is the result of the unpack of a provider archive, and unpackErr
	// is the error of that unpack. The check of the release reports unpackErr
	// after the signature check.
	facts     unpackFacts
	unpackErr error
}

// Publish publishes one provider release from the staged files of req. It
// returns the release as stored. A publish of a version that exists with the
// same content returns that release and changes nothing. A version that exists
// with other content is refused before any file is copied to a content key. A
// second publish of the same version that runs at the same time can pass this
// check; the store then refuses its record with registry.ErrVersionExists, and
// the copied content key stays unreferenced. It returns registry.ErrInvalid or
// ErrBadRequest for a request that fails its checks,
// ErrNotStaged, ErrTooLarge, ErrNoKeys, registry.ErrBadSignature,
// registry.ErrUntrustedKey (also for a key removed during the publish),
// releasecheck.ErrRefused, registry.ErrVersionExists or namespace.ErrFenced.
// A caller without the publish action, or a namespace that does not exist,
// gets an error that wraps identity.ErrDenied; an authorizer failure gets
// registry.ErrAuthorizeFailed, and a failed read of the namespace
// ErrPublishFailed. registry.ErrBlobDeleting and registry.ErrHoldEnded keep the
// staged files and ask for the same request again. After the authorization,
// each other result removes the staged files.
func (s *Service) Publish(ctx context.Context, c *Caller, req PublishRequest) (registry.Release, error) {
	if err := c.check(); err != nil {
		return registry.Release{}, err
	}

	// A namespace that does not exist gets the same refusal as a namespace
	// where the caller lacks the action, so a caller learns nothing from it.
	rec, err := s.publishNamespace(ctx, c, req.Namespace, req.NamespaceID)
	if err != nil {
		return registry.Release{}, err
	}

	// The check runs before the request check and before the staged files are
	// read or removed: a caller without the publish action touches no staged
	// file and learns nothing about them.
	if authErr := s.authorizePublish(ctx, c, rec, registry.KindProvider, req.Name); authErr != nil {
		return registry.Release{}, authErr
	}

	addr, err := checkRequest(req)
	if err != nil {
		return registry.Release{}, err
	}

	p, err := s.prepareIn(rec, addr, req)
	if err != nil {
		return registry.Release{}, err
	}

	// The staged files go away after each result except one that asks for the
	// same request again. Another caller who retries uploads them again, or
	// replays the answer through the Idempotency-Key.
	keep := false

	defer func() {
		if keep {
			return
		}

		for i := range p.files {
			s.dropStaged(ctx, p.view, p.files[i].key)
		}
	}()

	rel, err := s.verify(ctx, c, p)
	if err != nil {
		return registry.Release{}, s.refusal(ctx, c, p.rec, req.Version, err)
	}

	if refuseErr := s.refuseOtherContent(ctx, p, rel); refuseErr != nil {
		return registry.Release{}, s.refusal(ctx, c, p.rec, req.Version, refuseErr)
	}

	rel, err = s.commit(ctx, c, p, p.files, rel)
	if err != nil {
		keep = sendAgain(err)

		return registry.Release{}, s.refusal(ctx, c, p.rec, req.Version, err)
	}

	return rel, nil
}

// publishing holds what a publish needs after the request is checked: the
// namespace, the scoped view of the blob store and the staged files.
type publishing struct {
	view  *blob.Scoped
	req   PublishRequest
	addr  registry.Address
	files []measured
	rec   namespace.Namespace
}

// prepare finds the namespace, scopes the blob store and makes the staging key
// of each file of req.
func (s *Service) prepare(ctx context.Context, addr registry.Address, req PublishRequest) (publishing, error) {
	var none publishing

	rec, err := s.namespaces.GetNamespace(ctx, req.Namespace)
	if err != nil {
		return none, fmt.Errorf("find namespace: %w", err)
	}

	return s.prepareIn(rec, addr, req)
}

// prepareIn scopes the blob store to the namespace rec and makes the staging
// key of each file of req.
func (s *Service) prepareIn(rec namespace.Namespace, addr registry.Address, req PublishRequest) (publishing, error) {
	var none publishing

	view, err := s.scope(rec)
	if err != nil {
		return none, err
	}

	files, err := stagedKeys(rec.ID, req.Files)
	if err != nil {
		return none, err
	}

	return publishing{view: view, req: req, addr: addr, files: files, rec: rec}, nil
}

// verify measures the staged files, runs the checks and returns the release to
// store. It writes nothing to a content key.
func (s *Service) verify(ctx context.Context, c *Caller, p publishing) (registry.Release, error) {
	if err := s.measureAll(ctx, p.view, p.files); err != nil {
		return registry.Release{}, err
	}

	rel, err := s.check(ctx, p.rec, p.addr, p.req, p.files)
	if err != nil {
		return registry.Release{}, err
	}

	rel.PublishedBy = c.Principal.Subject
	rel.PublishedAt = s.now().UTC()

	if err = rel.Validate(); err != nil {
		return registry.Release{}, fmt.Errorf("check the release: %w: %w", errReleaseRefused, err)
	}

	return rel, nil
}

// refuseOtherContent returns registry.ErrVersionExists when the version of
// rel is published with other content. It runs before move, so a
// refused publish writes no content key. A repeat with the same content
// passes, and the store answers it.
func (s *Service) refuseOtherContent(ctx context.Context, p publishing, rel registry.Release) error {
	existing, err := s.store.Get(ctx, p.addr, rel.Version)
	if errors.Is(err, registry.ErrNotFound) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read the published release: %w", err)
	}

	if !existing.SameContent(rel) {
		return registry.ErrVersionExists
	}

	return nil
}

// record stores rel with its fence and audit entry, and returns the release as
// the store holds it. A repeat of a published version changes nothing, so the
// answer is the first release, with the first publisher and time.
func (s *Service) record(
	ctx context.Context, c *Caller, p publishing, hold registry.BlobHold, rel registry.Release,
) (registry.Release, error) {
	// Defense in depth: refuseOtherContent refuses a known version with other
	// content before move. The store checks it again in the transaction of
	// the write, so a publish that races with another one is still refused.
	err := s.store.Publish(ctx, rel, hold, p.rec.Fence(), s.releaseEntry(c, rel))
	if errors.Is(err, registry.ErrKeyNotFound) {
		// A key removed between the check and the commit. The store checked it in
		// the transaction of the write. The answer is the one of a signature of a
		// key that the namespace does not trust.
		return registry.Release{}, fmt.Errorf(
			"%w: the signing key was removed during the publish", registry.ErrUntrustedKey,
		)
	}

	if err != nil {
		return registry.Release{}, fmt.Errorf("publish release: %w", err)
	}

	stored, err := s.store.Get(ctx, p.addr, rel.Version)
	if err != nil {
		return registry.Release{}, fmt.Errorf("read the published release: %w", err)
	}

	return stored, nil
}

// checkRequest checks the request before any read of the store or of the blob
// store. Every field comes from outside the process.
func checkRequest(req PublishRequest) (registry.Address, error) {
	if req.NamespaceID == "" && !registry.SafeNamespaceName(req.Namespace) {
		return registry.Address{}, fmt.Errorf("%w: publish using the namespace ID", registry.ErrInvalid)
	}

	addr := registry.Address{Namespace: req.Namespace, Kind: registry.KindProvider, Name: req.Name, System: ""}
	if err := addr.Validate(); err != nil {
		return addr, fmt.Errorf("check the address: %w", err)
	}

	if err := registry.ValidateVersion(req.Version); err != nil {
		return addr, fmt.Errorf("check the version: %w", err)
	}

	if err := checkFileList(req.Files); err != nil {
		return addr, err
	}

	return addr, nil
}

// checkFileList checks the files of a request: their number, their roles, and
// that no token and no name repeats.
func checkFileList(files []StagedFile) error {
	if len(files) > maxFilesOfRequest {
		return fmt.Errorf("%w: more than %d files", ErrBadRequest, maxFilesOfRequest)
	}

	roles := map[FileRole]int{}
	tokens := map[string]bool{}
	names := map[string]bool{}

	for _, f := range files {
		roles[f.Role]++

		if tokens[f.Token] || names[f.Name] {
			return fmt.Errorf("%w: the token or the name of file %s is used two times", ErrBadRequest, f.Name)
		}

		tokens[f.Token], names[f.Name] = true, true

		if !slices.Contains([]FileRole{RoleSums, RoleSignature, RoleArchive, RoleManifest}, f.Role) {
			return fmt.Errorf(
				"%w: file %s has the role %q: use sums, signature, archive or manifest",
				ErrBadRequest,
				f.Name,
				f.Role,
			)
		}
	}

	if roles[RoleSums] != 1 || roles[RoleSignature] != 1 || roles[RoleArchive] == 0 {
		return fmt.Errorf("%w: send one sums file, one signature file and at least one archive", ErrBadRequest)
	}

	if roles[RoleManifest] > 1 {
		return fmt.Errorf("%w: send at most one manifest file", ErrBadRequest)
	}

	return nil
}

// stagedKeys makes the staging key of each file. A token that is not a token of
// the registry fails here, so no other key is ever read.
func stagedKeys(id namespace.ID, files []StagedFile) ([]measured, error) {
	out := make([]measured, 0, len(files))

	for _, f := range files {
		key, err := registry.StagingKey(id, f.Token)
		if err != nil {
			return nil, fmt.Errorf("%w: the token of file %s is not valid", ErrBadRequest, f.Name)
		}

		out = append(out, measured{
			StagedFile: f, key: key, sum: "", size: 0, md5: "", bytes: nil,
			facts: unpackFacts{h1: ""}, unpackErr: nil,
		})
	}

	return out, nil
}

// measureAll reads each staged file again and computes its SHA-256 and size.
// The server trusts no hash that a client sends. The checksums file and the
// signature file are kept in memory, bounded by the limit of their role. The
// archives are read one at a time: the bytes of an archive are unpacked and
// dropped before the next file is read, so the memory holds at most one
// archive.
func (s *Service) measureAll(ctx context.Context, view *blob.Scoped, files []measured) error {
	return s.measureAllWith(ctx, view, files, s.readProvider)
}

// readFunc reads the bytes of one staged file from r, at most limit bytes, and
// checks them for the kind of the release.
type readFunc func(f *measured, r io.Reader, limit int64) error

// measureAllWith does the work of measureAll with the read function of the
// kind of the release.
func (s *Service) measureAllWith(ctx context.Context, view *blob.Scoped, files []measured, read readFunc) error {
	var total int64

	for i := range files {
		if err := s.measureOne(ctx, view, &files[i], read); err != nil {
			return err
		}

		total += files[i].size

		if total > s.maxRelease {
			return fmt.Errorf("%w: the release is larger than %d bytes", ErrTooLarge, s.maxRelease)
		}
	}

	return nil
}

// limitOf returns the largest size of a file with the given role.
func (s *Service) limitOf(role FileRole) int64 {
	switch role {
	case RoleSums:
		return releasecheck.MaxSumsBytes
	case RoleSignature:
		return MaxSignatureBytes
	case RoleArchive:
		return s.RequestBytes()
	case RoleManifest:
		return s.limits.ManifestBytes()
	default:
		return 0
	}
}

// measureOne reads one staged file and computes its SHA-256, its MD5 and its
// size while it streams the bytes, bounded by the limit of its role.
func (s *Service) measureOne(ctx context.Context, view *blob.Scoped, f *measured, read readFunc) error {
	r, err := view.Get(ctx, f.key)
	if errors.Is(err, blob.ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrNotStaged, f.Name)
	}

	if err != nil {
		return fmt.Errorf("open the staged file %s: %w", f.Name, err)
	}

	digest := blob.NewDigestReader(r)
	readErr := read(f, digest, s.limitOf(f.Role))
	closeErr := r.Close()

	if readErr != nil {
		return readErr
	}

	if closeErr != nil {
		return fmt.Errorf("read the staged file %s: %w", f.Name, closeErr)
	}

	sum := digest.Digest().MD5
	f.md5 = hex.EncodeToString(sum[:])

	return nil
}

// readProvider reads the bytes of f from r, at most limit bytes, and hashes them while
// it reads. It keeps the bytes of a checksums file, a signature file and a
// manifest file. It unpacks a provider archive at once, keeps the facts and
// the error of the unpack, and drops the bytes of the archive, so the publish
// holds at most one archive in memory. It returns ErrTooLarge past the limit,
// registry.ErrInvalid for a manifest file past the limit, and
// registry.ErrBadArchive for an archive that is not a zip file.
func (s *Service) readProvider(f *measured, r io.Reader, limit int64) error {
	held, m, err := f.readHeld(r, limit)
	if err != nil {
		return err
	}

	if f.Role != RoleArchive {
		f.bytes = held
		f.sum, f.size = m.sum(), m.n

		return nil
	}

	// The content of an archive decides if it is a zip file, not the media
	// type of the upload. The check runs before the hash is kept, so a body
	// that is not a zip file reaches no hash check and no signature check.
	if zipErr := requireZip(f.Name, held); zipErr != nil {
		return zipErr
	}

	// The unpack error waits for the check of the release, which reports it
	// after the signature check, as for the other checks of the archive set.
	f.facts, f.unpackErr = unpackProviderArchive(held, s.limits)
	f.sum, f.size = m.sum(), m.n
	return nil
}

// readHeld reads the bytes of f from r, at most limit bytes, and hashes them
// while it reads. It returns the bytes and the measure that hashed them. It
// returns ErrTooLarge past the limit, and registry.ErrInvalid for a manifest
// file past the limit.
func (f *measured) readHeld(r io.Reader, limit int64) ([]byte, *measure, error) {
	m := newMeasure(r, limit)

	var held bytes.Buffer

	_, err := io.Copy(&held, m)
	if errors.Is(err, ErrTooLarge) && f.Role == RoleManifest {
		return nil, nil, fmt.Errorf(
			"%w: the manifest file %s is larger than %d bytes", registry.ErrInvalid, f.Name, limit,
		)
	}

	if errors.Is(err, ErrTooLarge) {
		return nil, nil, fmt.Errorf("%w: %s", ErrTooLarge, f.Name)
	}

	if err != nil {
		return nil, nil, fmt.Errorf("read the staged file %s: %w", f.Name, err)
	}

	return held.Bytes(), m, nil
}

// byRole is the measured files of a request, sorted by role. A nil file is a
// file that the request lacks.
type byRole struct {
	set      releasecheck.Set
	sums     *measured
	sig      *measured
	manifest *measured
}

// sortByRole builds the file set of the release check from the measured files.
func sortByRole(files []measured) byRole {
	var out byRole

	for i := range files {
		f := &files[i]
		file := releasecheck.File{Name: f.Name, SHA256: f.sum, Size: f.size}

		switch f.Role {
		case RoleSums:
			out.set.Sums, out.sums = file, f
		case RoleSignature:
			out.set.Signature, out.sig = file, f
		case RoleArchive:
			out.set.Archives = append(out.set.Archives, file)
		case RoleManifest:
			out.manifest = f
		default:
		}
	}

	return out
}

// check runs the checks in the fixed order: the signature over the raw bytes of
// the checksums file first, then the parse, the names and the hashes. It
// returns the release without the publisher and the time.
func (s *Service) check(
	ctx context.Context, rec namespace.Namespace, addr registry.Address, req PublishRequest, files []measured,
) (registry.Release, error) {
	sorted := sortByRole(files)
	set, sums, sig := sorted.set, sorted.sums, sorted.sig

	// Defense in depth: checkFileList refuses a request without one checksums
	// file and one signature. This check stays so that a change of the request
	// check cannot send a missing file to the verifier. It does not rely on
	// the request check.
	if sums == nil || sig == nil {
		return registry.Release{}, fmt.Errorf("%w: the release needs a checksums file and a signature", ErrBadRequest)
	}

	// The signature is checked before the checksums file is parsed, so no parser
	// reads bytes that nobody signed.
	fingerprint, err := s.verifySums(ctx, rec, sums, sig)
	if err != nil {
		return registry.Release{}, err
	}

	parsed, err := releasecheck.ParseSums(sums.Name, sums.bytes)
	if err != nil {
		return registry.Release{}, fmt.Errorf("parse the checksums file: %w: %w", releasecheck.ErrRefused, err)
	}

	parsed, err = checkManifestSum(sorted.manifest, parsed)
	if err != nil {
		return registry.Release{}, err
	}

	rel, err := releasecheck.Check(addr, req.Version, set, parsed)
	if err != nil {
		return registry.Release{}, fmt.Errorf("check the archive set: %w", err)
	}

	if factsErr := applyUnpackFacts(files, &rel); factsErr != nil {
		return registry.Release{}, factsErr
	}

	protocols, err := releaseProtocols(req.Protocols, sorted.manifest, s.limits.ManifestBytes())
	if err != nil {
		return registry.Release{}, err
	}

	rel.KeyFingerprint = fingerprint
	rel.Protocols = protocols
	rel.Files = storedFiles(files)

	return rel, nil
}

// verifySums checks the signature over the raw bytes of the checksums file
// against the trusted keys of the namespace, and returns the fingerprint of
// the key that signed it. It returns ErrNoKeys when the namespace trusts no
// key, and registry.ErrBadSignature or registry.ErrUntrustedKey when the
// signature does not pass.
func (s *Service) verifySums(ctx context.Context, rec namespace.Namespace, sums, sig *measured) (string, error) {
	records, err := s.keys.Keys(ctx, rec.Name)
	if err != nil {
		return "", fmt.Errorf("read the trusted keys: %w", err)
	}

	if len(records) == 0 {
		return "", ErrNoKeys
	}

	trusted := make([]registry.TrustedKey, 0, len(records))
	for _, k := range records {
		trusted = append(trusted, k.Key)
	}

	fingerprint, err := s.verifier.Verify(ctx, sums.bytes, sig.bytes, trusted)
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, sig.Name)
	}

	return fingerprint, nil
}

// checkManifestSum checks the manifest file against the checksums file and
// returns the lines of the checksums file without the line of the manifest,
// so that the check of the archive set sees only the archives. A manifest
// file that the checksums file lists with another digest is refused with
// registry.ErrInvalid. A manifest file that the checksums file does not list
// passes: the release tools do not always list it. Without a manifest file,
// sums is returned as it is.
func checkManifestSum(manifest *measured, sums map[string]string) (map[string]string, error) {
	if manifest == nil {
		return sums, nil
	}

	listed, ok := sums[manifest.Name]
	if !ok {
		return sums, nil
	}

	if listed != manifest.sum {
		return nil, fmt.Errorf(
			"%w: the checksums file lists the manifest file %s with another digest", registry.ErrInvalid, manifest.Name,
		)
	}

	out := maps.Clone(sums)
	delete(out, manifest.Name)

	return out, nil
}

// releaseProtocols returns the protocols to store. With a manifest file, they
// are the protocols of the manifest, and the stated protocols must hold the
// same versions as a set with duplicates ignored, or the publish is refused
// with registry.ErrInvalid. Without a manifest file, they are the stated
// protocols; the check of the release refuses an empty list.
func releaseProtocols(stated []string, manifest *measured, limit int64) ([]string, error) {
	if manifest == nil {
		return slices.Clone(stated), nil
	}

	protocols, err := manifestProtocols(manifest.Name, manifest.bytes, limit)
	if err != nil {
		return nil, err
	}

	// A stated list that differs from the manifest is refused and not
	// replaced, so the publisher sees the wrong value in the answer.
	if !sameProtocolSet(stated, protocols) {
		return nil, fmt.Errorf(
			"%w: stated protocols %q differ from the manifest %q",
			registry.ErrInvalid,
			stated,
			protocols,
		)
	}

	return protocols, nil
}

// applyUnpackFacts reports the result of the bounded unpack of each archive
// from the measure step, and writes the H1 digest of the unpacked bytes on the
// archive of the release.
func applyUnpackFacts(files []measured, rel *registry.Release) error {
	byName := map[string]int{}

	for i := range rel.Archives {
		byName[rel.Archives[i].FileName] = i
	}

	for i := range files {
		f := &files[i]
		if f.Role != RoleArchive {
			continue
		}

		if f.unpackErr != nil {
			return f.unpackErr
		}

		// Defense in depth: a successful unpack always gives an H1. This check
		// stays so that an archive that the measure step did not unpack is
		// refused, and it does not rely on the measure step or on the unpack.
		facts := f.facts
		if facts.h1 == "" {
			return fmt.Errorf("%w: archive %s was not unpacked", registry.ErrBadArchive, f.Name)
		}

		// Defense in depth: the stage step and the release check also bind
		// archive names to the release. This check stays so that a measured
		// archive with a foreign name never writes a digest, and it does not
		// rely on those layers.
		at, ok := byName[f.Name]
		if !ok {
			return fmt.Errorf("%w: archive %s is not in the release", ErrBadRequest, f.Name)
		}

		rel.Archives[at].H1 = facts.h1
	}

	return nil
}

// sameProtocolSet reports whether stated and manifest hold the same protocol
// versions as sets, with duplicates ignored.
func sameProtocolSet(stated, manifest []string) bool {
	if len(stated) == 0 || len(manifest) == 0 {
		return len(stated) == 0 && len(manifest) == 0
	}

	manifestSet := slices.Clone(manifest)
	slices.Sort(manifestSet)
	manifestSet = slices.Compact(manifestSet)

	statedSet := slices.Clone(stated)
	slices.Sort(statedSet)
	statedSet = slices.Compact(statedSet)

	return slices.Equal(statedSet, manifestSet)
}

// move copies each staged file to its content key. The reader that feeds the
// copy checks the SHA-256 and the size again, and fails at the end when they
// differ, so a content key never holds bytes that were not checked. A manifest
// file is not copied: the release keeps its protocols, not its bytes.
func (s *Service) move(ctx context.Context, view *blob.Scoped, id namespace.ID, files []measured) error {
	for i := range files {
		f := &files[i]
		if f.Role == RoleManifest {
			continue
		}

		dst, err := registry.BlobKey(id, f.sum)
		if err != nil {
			return fmt.Errorf("make the content key: %w", err)
		}

		src, err := view.Get(ctx, f.key)
		if err != nil {
			return fmt.Errorf("open the staged file %s: %w", f.Name, err)
		}

		m := newMeasure(src, f.size)
		err = view.Put(ctx, dst, &verifying{m: m, want: f.sum, wantSize: f.size})
		closeErr := src.Close()

		// A content key that exists holds bytes with this hash: the key is the
		// hash. The copy writes the same bytes, or leaves the key alone.
		if err != nil && !errors.Is(err, blob.ErrExists) {
			return fmt.Errorf("store the file %s: %w", f.Name, err)
		}

		if closeErr != nil {
			return fmt.Errorf("close the staged file %s: %w", f.Name, closeErr)
		}
	}

	return nil
}

// verifying passes the bytes of m and fails at the end of them when the hash or
// the size is not the one the checks used.
type verifying struct {
	m        *measure
	want     string
	wantSize int64
}

func (v *verifying) Read(p []byte) (int, error) {
	n, err := v.m.Read(p)
	if errors.Is(err, io.EOF) && (v.m.sum() != v.want || v.m.n != v.wantSize) {
		return n, ErrIntegrity
	}

	return n, err
}

// releaseEntry returns the audit entry of a publish. The object is the
// namespace, and the changes name the address, the version, the key and the
// hashes.
func (s *Service) releaseEntry(c *Caller, rel registry.Release) audit.Entry {
	e := s.entry(c, rel.Address.Namespace, identity.ActionRegistryPublish, rel.Address.Namespace.String())

	if rel.Address.Kind == registry.KindModule {
		e.Changes = []audit.Change{
			{
				Key: "registry.release", Old: nil, New: rel.Address.Label() + "@" + rel.Version,
				Layer: "", TakesEffect: "",
			},
			{Key: "registry.archiveSha256", Old: nil, New: rel.Archives[0].SHA256, Layer: "", TakesEffect: ""},
		}

		return e
	}

	// A provider release keeps the shipped text; only a plugin release uses the
	// label of its kind.
	release := "provider/" + rel.Address.Name + "@" + rel.Version
	if rel.Address.Kind == registry.KindPlugin {
		release = rel.Address.Label() + "@" + rel.Version
	}

	e.Changes = []audit.Change{
		{
			Key:         "registry.release",
			Old:         nil,
			New:         release,
			Layer:       "",
			TakesEffect: "",
		},
		{Key: "registry.keyFingerprint", Old: nil, New: rel.KeyFingerprint, Layer: "", TakesEffect: ""},
		{Key: "registry.sumsSha256", Old: nil, New: rel.SumsSHA256, Layer: "", TakesEffect: ""},
		{Key: "registry.signatureSha256", Old: nil, New: rel.SignatureSHA256, Layer: "", TakesEffect: ""},
	}

	return e
}

// storedFiles returns the digests of the files of a release: the SHA-256, the
// size and the MD5 that the measure computed while it read each staged file.
// A file is stored as it came, so these are the digests of the stored bytes.
// A file with the same bytes as an earlier one appears once. A manifest file is
// not stored, so it has no digest here.
func storedFiles(files []measured) []registry.StoredFile {
	out := make([]registry.StoredFile, 0, len(files))

	for i := range files {
		f := &files[i]
		if f.Role == RoleManifest {
			continue
		}

		if slices.ContainsFunc(out, func(o registry.StoredFile) bool { return o.SHA256 == f.sum }) {
			continue
		}

		out = append(out, registry.StoredFile{SHA256: f.sum, Size: f.size, MD5: f.md5})
	}

	return out
}
