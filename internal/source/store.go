package source

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// MaxReason is the largest reason of a failed fetch, in bytes.
const MaxReason = 1024

// MaxExpired is the largest page of Store.Expired.
const MaxExpired = 1000

// packBlobPrefix starts the name of a pack blob. An attempt ID follows it.
const packBlobPrefix = "pack-"

var (
	packBlobPattern = regexp.MustCompile(`^pack-[a-z0-9]{1,64}$`)
	jobPattern      = regexp.MustCompile(`^job-[a-z0-9]{1,64}$`)
	idPattern       = regexp.MustCompile(`^src-[a-z0-9]{1,64}$`)
)

// Snapshot is the record of the code of one commit in the blob store.
type Snapshot struct {
	// ID has the prefix SnapshotIDPrefix.
	ID string
	// NamespaceID is the stable ID of the namespace, for the blob keys.
	NamespaceID namespace.ID
	Request     Request
	// Pack is the pack of a ready snapshot, and else the zero value.
	Pack Pack
	// Submodules and LargeFiles are empty: no fetch gets them yet.
	Submodules []Submodule
	LargeFiles []LargeFile
	// Ready is true when the fetch ended with success. Failed is the reason
	// of a fetch that failed for good. A fetch that did not end has neither.
	Ready     bool
	Failed    string
	CreatedAt time.Time
	// EndedAt is the time of Complete or of Fail, or zero.
	EndedAt time.Time
}

// Pack names the pack blob of a ready snapshot.
type Pack struct {
	// Blob is the name of the blob under the snapshot, from NewPackBlob. Each
	// attempt of a fetch writes a blob of its own, so an attempt never changes
	// a pack that a launcher reads.
	Blob string
	// SHA256 is the lowercase hex SHA-256 of the pack before the server seals
	// it, and Size its size in bytes.
	SHA256 string
	Size   int64
}

// Expired names a snapshot that the retention can delete. It has no request, so
// a stored request that is not valid never stops the retention.
type Expired struct {
	ID          string
	NamespaceID namespace.ID
	Namespace   namespace.Name
}

// NewPackBlob returns the blob name for one attempt of a fetch.
func NewPackBlob() string {
	return ident.NewID(packBlobPrefix)
}

// Validate returns portsource.ErrInvalid for a blob name that NewPackBlob
// does not give, a hash that is not a lowercase hex SHA-256, or a size
// outside 1 to MaxPack.
func (p Pack) Validate() error {
	switch {
	case !packBlobPattern.MatchString(p.Blob):
		return fmt.Errorf("%w: the name of a pack blob", portsource.ErrInvalid)
	case len(p.SHA256) != sha256Hex || !hexPattern.MatchString(p.SHA256):
		return fmt.Errorf("%w: the hash of a pack must be a SHA-256 in lowercase hex", portsource.ErrInvalid)
	case p.Size < 1 || p.Size > MaxPack:
		return fmt.Errorf("%w: a pack has 1 to %d bytes", portsource.ErrInvalid, int64(MaxPack))
	default:
		return nil
	}
}

// PackKey returns the blob key of the pack blob name of the snapshot id,
// inside the scope of its namespace. It returns portsource.ErrInvalid for an
// ID or a name of another form.
//
// Defense in depth: blob.ParseKey refuses a key with a part "..", and the store
// checks the name when it writes the row. This check stays so that a stored
// row of another version cannot name the blob of another snapshot.
func PackKey(id, name string) (blob.Key, error) {
	if !ValidID(id) || !packBlobPattern.MatchString(name) {
		return "", fmt.Errorf("%w: the key of a pack blob", portsource.ErrInvalid)
	}

	return blob.ParseKey("source/" + id + "/" + name)
}

// CheckReason returns portsource.ErrInvalid for a reason of a failed fetch
// that is empty, above MaxReason bytes, not UTF-8, or that holds a character
// that a person cannot see.
func CheckReason(reason string) error {
	if reason == "" || len(reason) > MaxReason || !visible(reason) {
		return fmt.Errorf("%w: the reason of a failed fetch needs 1 to %d bytes of visible text",
			portsource.ErrInvalid, MaxReason)
	}

	return nil
}

// ValidID reports whether id has the form of the ID of a snapshot.
func ValidID(id string) bool {
	return idPattern.MatchString(id)
}

// FetchKey returns the start key of the durable operation that fetches the
// snapshot id. The store reads the end of the operation by this key.
func FetchKey(id string) string {
	return string(KindFetch) + "/" + id
}

// CheckJob returns portsource.ErrInvalid for a text that is not a job ID.
func CheckJob(job string) error {
	if !jobPattern.MatchString(job) {
		return fmt.Errorf("%w: a snapshot needs the ID of its job", portsource.ErrInvalid)
	}

	return nil
}

// Store is the persistence port for snapshots. A snapshot is data of its
// namespace, so every write checks the fence. The blobs of a snapshot are
// in the blob store under PackKey.
type Store interface {
	// Begin returns the live snapshot of r and links the job to it. A job
	// start calls the rules of Begin in its own transaction, so that a start
	// that rolls back leaves no snapshot. A live
	// snapshot is one that did not fail, whose fetch did not end without a
	// result, and that Retire did not end. When none exists, Begin makes one,
	// not ready, and created is true. Two calls with one SnapshotKey in one
	// namespace give one snapshot, also at the same time. It returns
	// portsource.ErrInvalid for a request or a job ID that is not valid,
	// namespace.ErrNotFound for an unknown namespace, and
	// namespace.ErrFenced for a stale fence or a fence of another namespace.
	// It returns ErrConflict when other calls ended the live snapshot again and
	// again. The caller rolls its transaction back before it calls again.
	Begin(ctx context.Context, r Request, job string, fence namespace.Fence) (s Snapshot, created bool, err error)
	// Complete records the end of a fetch with success. A second Complete
	// with the same pack changes nothing. It returns portsource.ErrInvalid
	// for a pack that fails Pack.Validate, ErrNotFound for a snapshot that the
	// namespace of the fence does not have, ErrConflict for a snapshot that
	// failed, whose fetch ended without a result or that has another pack, and
	// namespace.ErrFenced.
	Complete(ctx context.Context, id string, p Pack, fence namespace.Fence) error
	// Fail records a fetch that failed for good, with its reason. The jobs
	// that name the snapshot then fail their phase with the reason. A second
	// Fail changes nothing and keeps the first reason. The reason that Get
	// gives for a fetch that ended without a result stays too. It returns
	// portsource.ErrInvalid for a reason that fails CheckReason, ErrNotFound
	// as Complete, ErrConflict for a ready snapshot, and
	// namespace.ErrFenced.
	Fail(ctx context.Context, id, reason string, fence namespace.Fence) error
	// Get returns the snapshot id of the namespace ns, or ErrNotFound. It
	// gives ErrNotFound for a snapshot of another namespace too.
	Get(ctx context.Context, ns namespace.Name, id string) (Snapshot, error)
	// OfJob returns the snapshot that the job linked to last, or ErrNotFound.
	// It gives ErrNotFound for a job of another namespace too.
	OfJob(ctx context.Context, ns namespace.Name, job string) (Snapshot, error)
}

// SweepStore is the persistence port for the end of snapshots. The sweep of old
// snapshots uses it. An adapter of Store implements it over the same records.
type SweepStore interface {
	// Expired returns at most limit snapshots of every namespace, in the
	// order of their IDs, that nothing used since the time before: no open job
	// names the snapshot, and its creation, each link of a job to it and the
	// end of each of these jobs are before that time. It also returns each
	// snapshot that Retire ended and that still has its record, so that a sweep
	// goes on after a crash. It returns
	// portsource.ErrInvalid for a limit outside 1 to MaxExpired, and for a
	// text after that is not empty and not the ID of a snapshot.
	// The IDs come after the ID after, or from the first one when it is empty,
	// so a snapshot that a sweep cannot delete does not stop the others.
	Expired(ctx context.Context, before time.Time, after string, limit int) ([]Expired, error)
	// Exists reports whether the store has a record of the snapshot id in any
	// namespace, also one that Retire ended. The sweep of the blobs asks it
	// before it deletes a blob that no record names. It returns
	// portsource.ErrInvalid for a text that is not the ID of a snapshot: the sweep
	// must not read it as a snapshot that is gone.
	Exists(ctx context.Context, id string) (bool, error)
	// Retire ends the life of a snapshot, before the caller deletes its blobs.
	// Begin, Get and OfJob do not find the snapshot after it. It checks the
	// condition of Expired again and returns ErrConflict when it does not
	// hold, because a job can start after the read of Expired. A second
	// Retire changes nothing. It returns ErrNotFound as Complete, and
	// namespace.ErrFenced.
	Retire(ctx context.Context, id string, before time.Time, fence namespace.Fence) error
	// Delete removes the record of a snapshot and its links to jobs, after
	// the caller deleted the blobs. It returns ErrConflict for a snapshot that
	// Retire did not end, ErrNotFound as Complete, and namespace.ErrFenced.
	Delete(ctx context.Context, id string, fence namespace.Fence) error
}
