package registry

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// MaxAddressPage is the largest limit of Store.Addresses and of
// Store.PluginNamespaces.
const MaxAddressPage = 1000

// Store is the store of the private registry: the releases, and the holds on the
// blobs that they name.
type Store interface {
	Releases
	BlobHolds
	SweepCursors
}

// Releases keeps the releases of the private registry. A SQL adapter serves it
// from the database of the namespace. Every write carries the fence of the
// namespace, and the store checks it in the transaction of the write. The
// bytes of the archives are blobs in the blob port, under BlobKey. The blob
// port must give the registry a scoped view of the namespace. It does not
// have the view yet, so until it exists the namespace-ID prefix of BlobKey is
// the only guard.
//
// The publish flow is fixed. The upload streams each file to a StagingKey,
// and the server computes the SHA-256 while it writes. It checks the
// signature over the raw bytes of the checksums file before it parses them.
// It then parses the checksums, compares the hashes and checks the names.
// Only then does it move the blobs to their BlobKey and call Publish. A blob
// under a BlobKey is readable only through a published release. The server
// removes staging blobs that no publish moved.
type Releases interface {
	// FlagProviderFile records a failed integrity check of the file ref of a
	// provider release, and appends the audit entry e in the same transaction.
	// A repeat of a flag that the release holds changes nothing and writes no
	// entry. It returns ErrInvalid for a bad provider address, version or
	// SHA-256, ErrNotFound for a missing release or file, audit.ErrInvalidEntry
	// for an entry of another namespace or an entry that is not valid, and
	// namespace.ErrFenced for a wrong fence.
	FlagProviderFile(ctx context.Context, ref FileRef, fence namespace.Fence, e audit.Entry) error
	// ProviderFileFlags returns the SHA-256 of each file of a provider release
	// that failed its integrity check, in order. A release with no flag gives
	// an empty list. It returns ErrInvalid for a bad provider address or
	// version, and ErrNotFound for a missing release. A stored value that
	// DecodeFileFlags refuses gives an error, so that a caller fails closed.
	ProviderFileFlags(ctx context.Context, addr Address, version string) ([]string, error)
	// ListUnflagged is like List but omits releases with a corrupt file.
	ListUnflagged(ctx context.Context, addr Address) ([]Release, error)
	// Move changes the state and appends the audit entry in one transaction.
	// A repeat in the target state changes nothing and writes no entry.
	Move(ctx context.Context, move Move, fence namespace.Fence, e audit.Entry) error
	// Publish stores r and appends the audit entry e in one transaction. A
	// published version never changes. It returns:
	//   - ErrInvalid when r.Validate fails.
	//   - namespace.ErrFenced when the fence is stale or belongs to another
	//     namespace than r.Address.
	//   - ErrVersionExists when the version exists and r.SameContent is false.
	//   - ErrKeyNotFound when r has a signing key and the namespace does not
	//     trust it at the time of the transaction. The key check is in the same
	//     transaction as the write, so a key removed after the checks of the
	//     caller refuses the publish. A release with no key is a module.
	//
	// A publish of a version that exists with the same content returns nil and
	// changes nothing, so a repeat after a timeout is safe. A repeat writes no
	// audit entry. On every error the store changes nothing and writes no audit
	// entry. A new release and its audit entry commit together or not at all.
	// Two publishes of one version with different content at the same time:
	// exactly one succeeds, and the other returns ErrVersionExists.
	//
	// A new release needs the live hold of HoldBlobs on each hash of
	// r.FileHashes, or Publish returns ErrHoldEnded: a release never names a
	// blob that the registry sweep could have deleted. A publish that returns
	// nil ends the hold in the same transaction. A repeat needs no live hold,
	// because the stored release already names the blobs.
	Publish(ctx context.Context, r Release, hold BlobHold, fence namespace.Fence, e audit.Entry) error
	// Get returns the release of version at addr. The result is a copy: a
	// change of it never changes the store. It returns ErrNotFound, and
	// ErrInvalid for an address or a version that fails validation. Get does not
	// check access. The caller does.
	Get(ctx context.Context, addr Address, version string) (Release, error)
	// List returns every release of addr as copies, ordered by semantic
	// version precedence from the lowest (CompareVersions). It
	// returns an empty list for an address with no release, and ErrInvalid for
	// an address that fails validation.
	List(ctx context.Context, addr Address) ([]Release, error)
	AddressStore
}

// AddressStore finds the addresses that have a release.
type AddressStore interface {
	// Addresses returns at most limit addresses of kind in namespace ns that
	// have at least one release, ordered by name and system, and the cursor of
	// the next page. The cursor after is the key of the last address of the
	// page before, as AddressKey returns it, and it is empty for the first
	// page; every returned address sorts after the cursor. The next cursor is
	// the key of the last address of this page, and it is empty when this page
	// is the last one. It returns ErrInvalid for a namespace, a kind, a cursor
	// or a limit that fails validation.
	Addresses(ctx context.Context, ns namespace.Name, kind Kind, after string, limit int) ([]Address, string, error)
	// PluginNamespaces returns the names of at most limit namespaces that hold
	// at least one release of the plugin name, in each state, ordered by name.
	// Every returned name sorts after the namespace after, which is empty for
	// the first page. A page with fewer than limit names is the last one. It
	// returns ErrInvalid for a name, a namespace or a limit that fails
	// validation. It does not check access: a name in the result says that the
	// namespace exists, so the caller leaves out each namespace that its user
	// may not read.
	PluginNamespaces(ctx context.Context, name string, after namespace.Name, limit int) ([]namespace.Name, error)
}

// BlobHolds orders the publishes and the registry sweep on one content blob.
// Each method runs in one transaction that checks the fence and locks the
// namespace, so for one blob either the publish or the delete comes first.
type BlobHolds interface {
	// HoldBlobs takes hold for PublishHoldTTL on the clock of the database. The
	// caller takes it before it looks at a content key. Two publishes can hold
	// the same content. It returns ErrBlobDeleting when a delete holds one of
	// the hashes, ErrInvalid for the zero value, and namespace.ErrFenced for a
	// wrong fence. On an error it holds nothing.
	HoldBlobs(ctx context.Context, hold BlobHold, fence namespace.Fence) error
	// ReleaseBlobs ends hold. A hold that ended is not an error.
	ReleaseBlobs(ctx context.Context, hold BlobHold, fence namespace.Fence) error
	// TakeBlobDelete allows one delete of the registry sweep and appends the
	// audit entry e in the same transaction, before the caller deletes the
	// blob. For a content blob it takes a hold for DeleteHoldTTL, which keeps
	// each publish of the content back until EndBlobDelete. It checks in this
	// order and returns the error of the first check that fails:
	//   - ErrInvalid for the zero value, and audit.ErrInvalidEntry for an entry
	//     that is not valid or that names another namespace than the fence.
	//   - namespace.ErrFenced for a wrong fence, and for a key of another
	//     namespace than the one that the fence names.
	//   - durable.ErrClaimLost when the claim of d is not the live claim of its
	//     operation.
	//   - ErrBlobInUse when a release row names the hash in any column, also a
	//     row that does not decode, or when a publish holds it.
	// On an error it changes nothing, and the caller deletes nothing.
	TakeBlobDelete(ctx context.Context, d BlobDelete, fence namespace.Fence, e audit.Entry) error
	// EndBlobDelete ends the hold of d. The caller calls it only after the blob
	// store reported the delete: a delete with an unknown end keeps its hold
	// until DeleteHoldTTL. A delete that holds nothing is not an error.
	EndBlobDelete(ctx context.Context, d BlobDelete, fence namespace.Fence) error
	// UnnamedBlobs returns the hashes, in their order, that no release row of
	// the namespace id names in any column, also a row that does not decode. It
	// is a filter for the sweep: only TakeBlobDelete allows a delete. It returns
	// ErrInvalid for a hash that is not a SHA-256.
	UnnamedBlobs(ctx context.Context, id namespace.ID, hashes []string) ([]string, error)
}

// SweepCursors keeps the place of the walk of the registry sweep between two
// runs.
type SweepCursors interface {
	// SweepCursor returns the key of the last blob that the walk read, or an
	// empty key when the next walk starts at the first namespace. It returns
	// ErrInvalid, wrapped, for a stored text that ParseSweepCursor refuses.
	SweepCursor(ctx context.Context) (blob.Key, error)
	// SetSweepCursor stores after as the place of the walk. An empty key
	// removes the place. It returns ErrInvalid, wrapped, for a key that
	// ParseSweepCursor refuses, and durable.ErrClaimLost when claim is not the
	// live claim of its operation. In maintenance mode it returns
	// maintenance.ErrInMaintenance. Each refusal leaves the place unchanged.
	SetSweepCursor(ctx context.Context, claim durable.Claim, after blob.Key) error
}

// TrustedKey is a public signing key that a namespace trusts.
type TrustedKey struct {
	// Fingerprint is the fingerprint of the key, in uppercase hex.
	Fingerprint string
	// Armored is the public key in ASCII armor.
	Armored []byte
}

// KeyInspector reads a public key that a namespace wants to trust. The
// verifier adapter implements it, so the same library and the same policy
// parse every key.
type KeyInspector interface {
	// Inspect parses armored. It returns the key in the canonical armored form
	// that the registry stores, with the fingerprint of the primary key in
	// uppercase hex. The server never takes a fingerprint from the caller. It
	// returns ErrBadKey when armored does not hold exactly one public key, holds
	// private key material, is expired or revoked now, has no key that can sign,
	// uses SHA-1, DSA or ElGamal, or uses an RSA key of less than 2048 bits. The
	// error text holds no byte of the key.
	Inspect(ctx context.Context, armored []byte) (TrustedKey, error)
}

// SignatureVerifier checks the detached signature of a checksums file. An
// adapter wraps an OpenPGP library. The package has no adapter yet, because
// the library is a new dependency that the owner decides. A later KeyStore
// port holds the registered keys, with the fence, an audit entry and the
// action registry:manage-keys.
type SignatureVerifier interface {
	// Verify reports whether signature is a valid detached signature of sums,
	// made by one of keys. It checks the expiry and the revocation of the key
	// at the time of the call, which is the time of the upload. It returns the
	// fingerprint of the primary key. A signature made by a subkey returns the
	// fingerprint of its primary key, and that fingerprint is the one of a key
	// in keys. It returns:
	//   - ErrBadSignature when the signature is malformed, does not match
	//     sums, was made by an expired or revoked key, uses SHA-1, uses DSA, or
	//     uses an RSA key of less than 2048 bits.
	//   - ErrUntrustedKey when the signature is valid and no key of keys made it.
	//
	// It denies on any other error (fail closed). The error text holds no
	// byte of the key.
	Verify(ctx context.Context, sums, signature []byte, keys []TrustedKey) (fingerprint string, err error)
}

// CheckPluginNamespacesPage checks the arguments of Store.PluginNamespaces and
// returns ErrInvalid for a value outside its rule. Each adapter calls it.
func CheckPluginNamespacesPage(name string, after namespace.Name, limit int) error {
	probe := Address{Namespace: "probe", Kind: KindPlugin, Name: name, System: ""}
	if after != "" {
		probe.Namespace = after
	}

	if err := probe.Validate(); err != nil {
		return fmt.Errorf("list plugin namespaces: %w", err)
	}

	if limit < 1 || limit > MaxAddressPage {
		return fmt.Errorf("%w: limit %d", ErrInvalid, limit)
	}

	return nil
}
