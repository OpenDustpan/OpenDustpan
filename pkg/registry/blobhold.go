package registry

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The times of a blob hold, on the clock of the database.
const (
	// PublishHoldTTL is the time that a publish has from its HoldBlobs to the
	// commit of its release. The store refuses a later commit with ErrHoldEnded.
	PublishHoldTTL = blob.AttemptDeadline
	// DeleteHoldTTL is the time that a delete that did not report its end keeps
	// back each publish of the same content. The context of one delete ends
	// after half of blobguard.LeaseTTL, so no delete runs when its hold ends.
	DeleteHoldTTL = blob.UnnamedGracePeriod
)

// Sentinel errors of the blob holds.
var (
	// ErrBlobDeleting reports a publish of content that the registry sweep
	// deletes now. The publish waits, or tries again later.
	ErrBlobDeleting = errors.New(
		"the registry sweep deletes a stored file with the same content now: send the publish again",
	)
	// ErrBlobInUse reports a delete of a content blob that a release names or
	// that a publish holds. The sweep keeps the blob.
	ErrBlobInUse = errors.New("a release or a publish uses the content blob")
	// ErrHoldEnded reports the commit of a release whose publish holds no live
	// hold on each of its files. Nothing is stored.
	ErrHoldEnded = errors.New("the publish took too long to store its files: send the publish again")
)

// maxUploadIDLength is the length of the longest upload ID.
const maxUploadIDLength = 64

// sampleUploadID has the form of an upload ID. SweepDirs cuts it from a key.
const sampleUploadID = "aaaaaaaaaaaaaaaaaaaa"

// The prefixes of the IDs of the holders.
const (
	publishHolderPrefix = "rph-"
	deleteHolderPrefix  = "rdh-"
)

// BlobHold is the hold of one publish on the content blobs that its release
// names. A content key is the hash of its bytes, so a publish can find a blob
// that an earlier publish left and that no release names. The hold keeps the
// registry sweep away from such a blob from before the publish looks at it
// until the release that names it is stored. Only NewBlobHold makes one: the
// zero value holds nothing, and a store refuses it.
type BlobHold struct {
	holder string
	hashes []string
}

// NewBlobHold returns a hold with a new holder on the content hashes. It
// returns ErrInvalid for no hash and for a hash that is not a SHA-256.
func NewBlobHold(hashes []string) (BlobHold, error) {
	if len(hashes) == 0 {
		return BlobHold{}, fmt.Errorf("%w: a hold needs a content hash", ErrInvalid)
	}

	out := make([]string, 0, len(hashes))

	for _, h := range hashes {
		if !sha256RE.MatchString(h) {
			return BlobHold{}, fmt.Errorf("%w: sha256", ErrInvalid)
		}

		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}

	// One order for each holder, so that two holds never lock in two orders.
	slices.Sort(out)

	return BlobHold{holder: ident.NewID(publishHolderPrefix), hashes: out}, nil
}

// Holder returns the ID of the publish that holds the blobs. It is empty for
// the zero value.
func (h BlobHold) Holder() string { return h.holder }

// Hashes returns a copy of the content hashes of the hold, in order.
func (h BlobHold) Hashes() []string { return slices.Clone(h.hashes) }

// SweepKey is the key of a registry blob that the registry sweep may delete: a
// staged upload or a content blob of one namespace. Only ParseSweepKey makes
// one, so no other key reaches a delete of the sweep.
type SweepKey struct {
	ns     namespace.ID
	key    blob.Key
	sha256 string
}

// ParseSweepKey reads key as a registry blob of the namespace id. It returns
// ErrInvalid for a key of another namespace, a key outside the staging and the
// content directory of the registry, and a key with another form.
func ParseSweepKey(id namespace.ID, key blob.Key) (SweepKey, error) {
	base := key.String()[strings.LastIndexByte(key.String(), '/')+1:]

	// The two constructors build each key that the registry writes. A key that
	// is not equal to one of them is not a blob of the registry.
	if want, err := BlobKey(id, base); err == nil && want == key {
		return SweepKey{ns: id, key: key, sha256: base}, nil
	}

	if want, err := StagingKey(id, base); err == nil && want == key {
		return SweepKey{ns: id, key: key, sha256: ""}, nil
	}

	return SweepKey{}, fmt.Errorf("%w: the key is not a registry blob of the namespace", ErrInvalid)
}

// SweepDirs returns the two key directories of the namespace id that hold
// registry blobs, each with one slash at its end: the content blobs and the
// staged uploads. The order is the order of the keys, so a walk of the
// namespaces in the order of their IDs with a slash at the end reads all keys in
// one order.
func SweepDirs(id namespace.ID) ([]string, error) {
	content, err := BlobKey(id, strings.Repeat("0", SHA256Length))
	if err != nil {
		return nil, err
	}

	staged, err := StagingKey(id, sampleUploadID)
	if err != nil {
		return nil, err
	}

	return []string{
		strings.TrimSuffix(content.String(), strings.Repeat("0", SHA256Length)),
		strings.TrimSuffix(staged.String(), sampleUploadID),
	}, nil
}

// LastSweepKey returns the last key that a registry blob of the namespace id can
// have, in the order of the keys. As a place of the walk it is the end of the
// namespace.
func LastSweepKey(id namespace.ID) (blob.Key, error) {
	return StagingKey(id, strings.Repeat("z", maxUploadIDLength))
}

// ParseSweepCursor reads key as a place of the walk of the registry sweep: the
// key of a registry blob of any namespace. It returns ErrInvalid for another
// key.
func ParseSweepCursor(key blob.Key) (SweepKey, error) {
	const idSegment = 1

	segments := strings.Split(key.String(), "/")
	if len(segments) <= idSegment {
		return SweepKey{}, fmt.Errorf("%w: the key is not a registry blob", ErrInvalid)
	}

	return ParseSweepKey(namespace.ID(segments[idSegment]), key)
}

// Namespace returns the ID of the namespace that owns the blob.
func (k SweepKey) Namespace() namespace.ID { return k.ns }

// Key returns the key of the blob.
func (k SweepKey) Key() blob.Key { return k.key }

// SHA256 returns the hash of a content blob, and an empty text for a staged
// upload.
func (k SweepKey) SHA256() string { return k.sha256 }

// BlobDelete is one delete of the registry sweep: the blob, and the claim of
// the durable operation that deletes it. Only NewBlobDelete makes one.
type BlobDelete struct {
	claim  durable.Claim
	key    SweepKey
	holder string
}

// NewBlobDelete returns the delete of key under claim, with a new holder.
func NewBlobDelete(key SweepKey, claim durable.Claim) BlobDelete {
	return BlobDelete{claim: claim, key: key, holder: ident.NewID(deleteHolderPrefix)}
}

// Key returns the blob of the delete.
func (d BlobDelete) Key() SweepKey { return d.key }

// Claim returns the claim of the operation that deletes the blob.
func (d BlobDelete) Claim() durable.Claim { return d.claim }

// Holder returns the ID of the delete.
func (d BlobDelete) Holder() string { return d.holder }

// Validate returns ErrInvalid for the zero value and for a delete of a key that
// ParseSweepKey did not read.
func (d BlobDelete) Validate() error {
	if d.holder == "" || d.key.key == "" {
		return fmt.Errorf("%w: the delete names no registry blob", ErrInvalid)
	}

	return nil
}
