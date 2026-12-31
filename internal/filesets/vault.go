package filesets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/internal/source/fileset"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// manifestLabel starts the binding of a sealed manifest. It keeps a manifest
// apart from each other value that the data key of the unit seals.
const manifestLabel = "file-set-manifest/"

// tarLabel starts the binding of a sealed tar file.
const tarLabel = "file-set-tar/"

// cleanupTimeout bounds the delete of a tar file that no record names.
const cleanupTimeout = 30 * time.Second

// BlobFamily is the family of the tar files, as the audit entry of an
// out-of-scope refusal names it.
func BlobFamily() scopeaudit.Family {
	return scopeaudit.Family{Blobs: "file set blob", Dir: "file-sets"}
}

// ManifestSealer seals a manifest with the data key of its unit.
// secret.Service implements it.
type ManifestSealer interface {
	SealStream(ctx context.Context, scope secret.Scope, binding []byte, r io.Reader) (io.Reader, error)
	OpenStream(ctx context.Context, scope secret.Scope, binding []byte, r io.Reader) (io.ReadCloser, error)
}

// VaultConfig holds the dependencies of a Vault. Each one is required.
type VaultConfig struct {
	Store Store
	Blobs blob.Store
	// Refusals records a blob key outside the scope of its namespace.
	Refusals scopeaudit.Recorder
	// Items seals each tar file with an item key of its own.
	Items      secret.ItemSealer
	Manifests  ManifestSealer
	Namespaces secret.NamespaceReader
	Now        func() time.Time
}

// Vault stores and opens the content of file sets. It implements
// history.Redactor for them.
type Vault struct {
	cfg VaultConfig
}

var _ history.Redactor = (*Vault)(nil)

// NewVault returns a Vault. It returns ErrInvalid when a dependency is missing.
func NewVault(cfg VaultConfig) (*Vault, error) {
	if cfg.Store == nil || cfg.Blobs == nil || cfg.Refusals == nil || cfg.Items == nil || cfg.Manifests == nil ||
		cfg.Namespaces == nil || cfg.Now == nil {
		return nil, fmt.Errorf("%w: the vault has a missing dependency", ErrInvalid)
	}

	return &Vault{cfg: cfg}, nil
}

// Put is the request of Vault.Put.
type Put struct {
	// Set is the file set, and Tar its plain tar file.
	Set *fileset.Set
	Tar io.Reader
	// Unit is the unit that the caller authorized.
	Unit history.Unit
	// By is the subject of the principal that uploaded the files.
	By string
}

// Put seals and stores a file set. The record comes first, then the tar file,
// then the commit that names the tar file, so a crash leaves no record that
// names a missing file. A second Put of the same file set returns the stored
// record. It returns ErrCorrupt when the tar file does not match the manifest,
// and the errors of Store.Reserve and Store.Commit.
func (v *Vault) Put(ctx context.Context, p Put, fence namespace.Fence) (Record, error) {
	if p.Set == nil || p.Tar == nil {
		return Record{}, fmt.Errorf("%w: a file set has a manifest and a tar file", ErrInvalid)
	}

	ref := Ref{Unit: p.Unit, Digest: p.Set.Digest()}
	if err := ref.Validate(); err != nil {
		return Record{}, err
	}

	ns, err := v.namespaceOf(ctx, ref, fence)
	if err != nil {
		return Record{}, err
	}

	// The seal of the manifest makes the data key of the unit at its first use.
	// The check comes first, so that a unit that is not live gets no key.
	if err = v.cfg.Store.CheckUnit(ctx, ref.Unit); err != nil {
		return Record{}, fmt.Errorf("unit of file set: %w", err)
	}

	manifest, err := v.sealManifest(ctx, ref, p.Set.Manifest())
	if err != nil {
		return Record{}, err
	}

	rec, err := v.reserve(ctx, ns, ref, &p, manifest)
	if err != nil {
		return rec, err
	}

	if rec.Committed() {
		return rec, nil
	}

	// Defense in depth: Open compares the size again. This check stays so that
	// a changed row of an earlier try gets no tar file.
	if rec.TarSize != p.Set.TarSize() {
		return Record{}, fmt.Errorf("%w: the record names another tar file than the manifest", ErrCorrupt)
	}

	return v.writeTar(ctx, ns.ID, &rec, &p, fence)
}

// Open returns the file set of ref and its plain tar file. The caller
// authorizes the unit first, and closes the reader. The limits are those of the
// caller. It returns ErrNotFound, history.ErrRedacted for a redacted file set,
// and ErrCorrupt for a manifest that does not match the digest. A reader of a
// changed tar file returns secret.ErrDecrypt. The caller compares the content
// with the manifest: Set.Unpack does it.
func (v *Vault) Open(ctx context.Context, ref Ref, l fileset.Limits) (*fileset.Set, io.ReadCloser, error) {
	rec, err := v.cfg.Store.Get(ctx, ref)
	if err != nil {
		return nil, nil, fmt.Errorf("open file set: %w", err)
	}

	// Defense in depth: the item key of a redacted file set is shredded, so
	// its tar file does not open. This check stays so that the answer does not
	// need the key, and so that a key that came back opens nothing.
	if !rec.RedactedAt.IsZero() {
		return nil, nil, fmt.Errorf("open file set: %w", history.ErrRedacted)
	}

	set, err := v.openManifest(ctx, &rec, l)
	if err != nil {
		return nil, nil, err
	}

	ns, err := v.cfg.Namespaces.GetNamespace(ctx, ref.Unit.Namespace)
	if err != nil {
		return nil, nil, fmt.Errorf("namespace of file set: %w", err)
	}

	tar, err := v.openTar(ctx, ns.ID, &rec)
	if err != nil {
		return nil, nil, err
	}

	return set, tar, nil
}

// Redact implements history.Redactor for file sets. It adds the blob key of the
// tar file to the record, so that the shred operation can delete it.
func (v *Vault) Redact(
	ctx context.Context, r history.Redaction, targets []string, e audit.Entry, f namespace.Fence,
) (history.Redaction, error) {
	ref, err := RefOf(r.Item)
	if err != nil {
		// A valid ID that is not a hash names a file set that no server stores.
		if r.Item.Kind == secret.ItemKindFileSet && r.Item.Validate() == nil {
			err = history.ErrItemNotFound
		}

		return history.Redaction{}, fmt.Errorf("redact file set: %w", err)
	}

	ns, err := v.namespaceOf(ctx, ref, f)
	if err != nil {
		return history.Redaction{}, fmt.Errorf("redact file set: %w", err)
	}

	rec, err := v.cfg.Store.Get(ctx, ref)

	switch {
	case errors.Is(err, ErrNotFound):
		// The store tells a missing record from one with no tar file. It also
		// refuses the redaction when the upload ended since this read.
	case err != nil:
		return history.Redaction{}, fmt.Errorf("redact file set: %w", err)
	default:
		at, keyErr := v.at(ns.ID, ref, rec.Stored.Attempt)
		if keyErr != nil {
			return history.Redaction{}, keyErr
		}

		r.Blobs = []blob.Key{at.key}
	}

	stored, err := v.cfg.Store.RedactItem(ctx, r, targets, e, f)
	if err != nil {
		return stored, fmt.Errorf("redact file set: %w", err)
	}

	return stored, nil
}

// reserve prepares the key outside the transaction that records the file set.
func (v *Vault) reserve(
	ctx context.Context, ns namespace.Namespace, ref Ref, p *Put, manifest []byte,
) (Record, error) {
	item, err := ref.Item().KeyRef()
	if err != nil {
		return Record{}, fmt.Errorf("reference of file set: %w", err)
	}

	key, err := v.cfg.Items.PrepareItemKey(ctx, item, ns)
	if err != nil {
		return Record{}, fmt.Errorf("prepare item key of file set: %w", err)
	}

	rec, err := v.cfg.Store.Reserve(ctx, Reserve{
		CreatedAt: v.cfg.Now().UTC().Truncate(time.Millisecond), Key: key, Ref: ref,
		CreatedBy: p.By, TarSize: p.Set.TarSize(), Manifest: manifest,
	}, ns.Fence())
	if err != nil {
		// An unknown commit may still reference the prepared key.
		if refused(err) || errors.Is(err, secret.ErrItemKeyAttemptExpired) {
			v.cfg.Items.DiscardItemKey(ctx, key)
		}

		return rec, fmt.Errorf("reserve file set: %w", err)
	}

	if key.Record().ID != rec.ItemKey {
		v.cfg.Items.DiscardItemKey(ctx, key)
	}

	return rec, nil
}

// namespaceOf returns the namespace of ref, after it checks the fence.
//
// Defense in depth: the store checks the fence in each transaction. This check
// stays so that no blob is written under a stale fence or for the namespace of
// another fence.
func (v *Vault) namespaceOf(ctx context.Context, ref Ref, f namespace.Fence) (namespace.Namespace, error) {
	if ref.Unit.Namespace != f.Namespace {
		return namespace.Namespace{}, namespace.ErrFenced
	}

	ns, err := v.cfg.Namespaces.GetNamespace(ctx, f.Namespace)
	if err != nil {
		return namespace.Namespace{}, fmt.Errorf("namespace of file set: %w", err)
	}

	if ns.Fence() != f {
		return namespace.Namespace{}, namespace.ErrFenced
	}

	return ns, nil
}

// tarAt is the place of one tar file: the view of its namespace and its key.
type tarAt struct {
	view *blob.Scoped
	key  blob.Key
	hash string
}

func (v *Vault) at(ns namespace.ID, ref Ref, attempt string) (tarAt, error) {
	rel, err := BlobKey(ref, attempt)
	if err != nil {
		return tarAt{}, err
	}

	view, err := blob.NewScoped(v.cfg.Blobs, ns)
	if err != nil {
		return tarAt{}, fmt.Errorf("scope of file set: %w", err)
	}

	key, err := view.Key(rel.String())
	if err != nil {
		return tarAt{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return tarAt{view: view, key: key, hash: ref.Item().Item}, nil
}

// refuse records an out-of-scope refusal of the view, and returns err without
// the blob key in its text.
func (v *Vault) refuse(ctx context.Context, ns namespace.ID, op string, at tarAt, err error) error {
	err = hideDigest(err, at.hash)
	if !errors.Is(err, blob.ErrOutOfScope) {
		return err
	}

	recordErr := v.cfg.Refusals.RecordOutOfScope(ctx, ns, op, scopeaudit.PlaceOf(at.view, at.key))

	return errors.Join(err, recordErr)
}

// keyless is an error whose text does not hold a blob key.
type keyless struct {
	err error
}

func (e *keyless) Error() string { return "file set storage error" }

func (e *keyless) Unwrap() error { return e.err }

// Redacted marks the error as a redaction, so the log of a 500 can name the
// type of the wrapped error without printing its text.
func (e *keyless) Redacted() {}

// hideDigest checks the hex part, shared by the digest, the item ID and the
// blob key. Keep the error class without printing any part of the key.
func hideDigest(err error, hash string) error {
	if err == nil || !strings.Contains(err.Error(), hash) {
		return err
	}
	return &keyless{err: err}
}

// writeTar seals and stores the tar file of the reserved record rec, and
// commits it.
func (v *Vault) writeTar(
	ctx context.Context, ns namespace.ID, rec *Record, p *Put, fence namespace.Fence,
) (Record, error) {
	attempt := NewAttempt()

	at, err := v.at(ns, rec.Ref, attempt)
	if err != nil {
		return Record{}, err
	}

	stored, err := v.sealTar(ctx, ns, at, p)
	if err != nil {
		// No record names the blob: only the commit below writes its name.
		return Record{}, errors.Join(err, v.remove(ctx, ns, at))
	}

	out, err := v.cfg.Store.Commit(ctx, rec.Ref, Stored{Attempt: attempt, Digest: stored}, fence)
	if err != nil {
		err = fmt.Errorf("commit file set: %w", err)

		if refused(err) {
			err = errors.Join(err, v.remove(ctx, ns, at))
		}

		// After any other error the database may have stored the name. The blob
		// stays, so that no record names a missing file.
		return out, err
	}

	if out.Stored.Attempt != attempt {
		if removeErr := v.remove(ctx, ns, at); removeErr != nil {
			return out, removeErr
		}
	}

	return out, nil
}

// refused reports whether the store refused a commit and so stored nothing.
func refused(err error) bool {
	return errors.Is(err, namespace.ErrFenced) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalid) ||
		errors.Is(err, ErrUnitNotFound) || errors.Is(err, history.ErrRedacted)
}

// sealTar writes the sealed tar file and returns its size and its MD5. It
// returns ErrCorrupt when the plain bytes do not match the manifest.
func (v *Vault) sealTar(
	ctx context.Context, ns namespace.ID, at tarAt, p *Put,
) (blob.Digest, error) {
	item, err := (Ref{Unit: p.Unit, Digest: p.Set.Digest()}).Item().KeyRef()
	if err != nil {
		return blob.Digest{}, fmt.Errorf("item key of file set: %w", err)
	}

	hash := sha256.New()

	var size counter

	// One byte above the size shows a tar file that is too long, and the read
	// stops there.
	plain := io.TeeReader(io.LimitReader(p.Tar, p.Set.TarSize()+1), io.MultiWriter(hash, &size))

	sealed, err := v.cfg.Items.SealContent(ctx, item, tarBinding(at.key), plain)
	if err != nil {
		return blob.Digest{}, fmt.Errorf("seal file set: %w", err)
	}

	measured := blob.NewDigestReader(sealed)

	if err := v.refuse(ctx, ns, "put", at, at.view.Put(ctx, at.key, measured)); err != nil {
		return blob.Digest{}, fmt.Errorf("store file set: %w", err)
	}

	if int64(size) != p.Set.TarSize() || hex.EncodeToString(hash.Sum(nil)) != p.Set.TarSHA256() {
		return blob.Digest{}, fmt.Errorf("%w: the tar file does not match the manifest", ErrCorrupt)
	}

	return measured.Digest(), nil
}

// remove deletes a tar file that no record names. It runs also when the request
// ended.
func (v *Vault) remove(ctx context.Context, ns namespace.ID, at tarAt) error {
	detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	err := v.refuse(detached, ns, "delete", at, at.view.Delete(detached, at.key))
	if err != nil && !errors.Is(err, blob.ErrNotFound) {
		return fmt.Errorf("delete a tar file that no file set names: %w", err)
	}

	return nil
}

func (v *Vault) openTar(ctx context.Context, ns namespace.ID, rec *Record) (io.ReadCloser, error) {
	at, err := v.at(ns, rec.Ref, rec.Stored.Attempt)
	if err != nil {
		return nil, err
	}

	item, err := rec.Ref.Item().KeyRef()
	if err != nil {
		return nil, fmt.Errorf("item key of file set: %w", err)
	}

	sealed, err := at.view.Get(ctx, at.key)
	if err != nil {
		return nil, fmt.Errorf("read file set: %w", v.refuse(ctx, ns, "get", at, err))
	}

	plain, err := v.cfg.Items.OpenContent(ctx, item, tarBinding(at.key), sealed)
	if err != nil {
		return nil, hideDigest(errors.Join(fmt.Errorf("open file set: %w", err), sealed.Close()), at.hash)
	}

	return &tarReader{plain: plain, sealed: sealed, hash: at.hash}, nil
}

func (v *Vault) sealManifest(ctx context.Context, ref Ref, manifest []byte) ([]byte, error) {
	scope, binding, err := manifestSeal(ref)
	if err != nil {
		return nil, err
	}

	sealed, err := v.cfg.Manifests.SealStream(ctx, scope, binding, bytes.NewReader(manifest))
	if err != nil {
		return nil, fmt.Errorf("seal manifest: %w", err)
	}

	out, err := io.ReadAll(sealed)
	if err != nil {
		return nil, fmt.Errorf("seal manifest: %w", err)
	}

	return out, nil
}

// openManifest opens the manifest of rec and checks it against the digest and
// against the tar file that the record names.
func (v *Vault) openManifest(ctx context.Context, rec *Record, l fileset.Limits) (*fileset.Set, error) {
	scope, binding, err := manifestSeal(rec.Ref)
	if err != nil {
		return nil, err
	}

	plain, err := v.cfg.Manifests.OpenStream(ctx, scope, binding, bytes.NewReader(rec.Manifest))
	if err != nil {
		return nil, fmt.Errorf("open manifest: %w", err)
	}

	raw, err := io.ReadAll(io.LimitReader(plain, MaxSealedManifest))
	if err = errors.Join(err, plain.Close()); err != nil {
		return nil, fmt.Errorf("open manifest: %w", err)
	}

	set, err := fileset.Read(raw, rec.Ref.Digest, l)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}

	// Defense in depth: the launcher compares the tar file with the manifest.
	// This check stays so that a changed row never starts a job.
	if set.TarSize() != rec.TarSize {
		return nil, fmt.Errorf("%w: the record names another tar file than the manifest", ErrCorrupt)
	}

	return set, nil
}

// manifestSeal returns the scope and the binding of the sealed manifest of ref.
func manifestSeal(ref Ref) (secret.Scope, []byte, error) {
	scope, err := secret.NewScope(ref.Unit.Namespace, ref.Unit.ID)
	if err != nil {
		return secret.Scope{}, nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return scope, []byte(manifestLabel + ref.Unit.Tool + "/" + ref.Digest), nil
}

// tarBinding binds a sealed tar file to its blob key, so the file of one write
// does not open under the name of another write. The key is hashed because a
// binding is shorter than the longest key.
func tarBinding(key blob.Key) []byte {
	sum := sha256.Sum256([]byte(key))

	return []byte(tarLabel + hex.EncodeToString(sum[:]))
}

// counter counts the bytes that a writer gets.
type counter int64

func (c *counter) Write(p []byte) (int, error) {
	*c += counter(len(p))

	return len(p), nil
}

// tarReader closes the opened stream and the blob below it.
type tarReader struct {
	plain  io.ReadCloser
	sealed io.Closer
	hash   string
}

// Read also hides a key in an error that arrives after Get succeeded.
func (r *tarReader) Read(p []byte) (int, error) {
	n, err := r.plain.Read(p)
	return n, hideDigest(err, r.hash)
}

// Close clears the key of the stream and closes the blob.
func (r *tarReader) Close() error {
	return hideDigest(errors.Join(r.plain.Close(), r.sealed.Close()), r.hash)
}
