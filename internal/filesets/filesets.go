// Package filesets keeps the file sets of the units: the files of one upload,
// as a manifest and a tar file. The record is in the database, with the sealed
// manifest. The sealed tar file is a blob. The format of a file set is in
// internal/source/fileset.
package filesets

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// Bounds of a record.
const (
	// MaxSealedManifest is the largest sealed manifest in bytes.
	MaxSealedManifest = 16 << 20

	digestPrefix  = "sha256:"
	digestHex     = 64
	blobDir       = "file-sets/"
	attemptPrefix = "tar-"
	maxSubject    = 1024
	maxTarSize    = 1 << 50
	maxTool       = 64
	maxUnitID     = 100
)

// attemptPattern is the form of the names that NewAttempt gives.
var attemptPattern = regexp.MustCompile(`^tar-[a-z0-9]{1,64}$`)

// Errors of the port of file sets.
var (
	// ErrInvalid reports a file set that breaks a rule of its record.
	ErrInvalid = errors.New("invalid file set")
	// ErrNotFound reports that the unit has no stored file set of the digest.
	ErrNotFound = errors.New("file set not found")
	// ErrUnitNotFound reports a unit that is not live in its namespace.
	ErrUnitNotFound = errors.New("the unit of the file set does not exist")
	// ErrCorrupt reports a stored file set that does not match its digest, or
	// a tar file that does not match the manifest.
	ErrCorrupt = errors.New("file set is damaged")
)

// Ref names one file set. Two units never share a file set, also when the
// digest is equal.
type Ref struct {
	Unit history.Unit
	// Digest is "sha256:" and the SHA-256 of the manifest in lowercase hex.
	Digest string
}

// Validate returns ErrInvalid for a unit or a digest that is not valid.
func (r Ref) Validate() error {
	if err := r.Unit.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if hash, ok := strings.CutPrefix(r.Digest, digestPrefix); !ok || !validHash(hash) {
		return fmt.Errorf("%w: the digest is not a SHA-256 in lowercase hex", ErrInvalid)
	}

	return nil
}

// Item returns the history item of the file set. The ID of the item is the hash
// of the digest, because an item ID has no colon.
func (r Ref) Item() history.ItemRef {
	return history.ItemRef{
		Unit: r.Unit, Kind: secret.ItemKindFileSet, Item: strings.TrimPrefix(r.Digest, digestPrefix),
	}
}

// RefOf returns the file set of a history item. It returns
// history.ErrInvalidItem for an item that is not a file set.
func RefOf(item history.ItemRef) (Ref, error) {
	if err := item.Validate(); err != nil {
		return Ref{}, err
	}

	if item.Kind != secret.ItemKindFileSet || !validHash(item.Item) {
		return Ref{}, fmt.Errorf("%w: the item is not a file set", history.ErrInvalidItem)
	}

	return Ref{Unit: item.Unit, Digest: digestPrefix + item.Item}, nil
}

// Stored names the sealed tar file in the blob store. Each write makes a blob
// of its own, so a write never changes a blob that a record names.
type Stored struct {
	// Attempt is the last part of the blob key, from NewAttempt.
	Attempt string
	// Digest is the size and the MD5 of the sealed bytes. A backup checks its
	// copy against it.
	Digest blob.Digest
}

// Record is the stored record of a file set.
type Record struct {
	CreatedAt time.Time
	// RedactedAt is the time of the redaction, or zero.
	RedactedAt time.Time
	Ref        Ref
	// CreatedBy is the subject of the principal that uploaded the files.
	CreatedBy string
	// ItemKey is the item key that seals the tar file.
	ItemKey secret.ItemKeyID
	// TarSize is the size of the plain tar file. Its hash is only in the sealed
	// manifest: a hash in plain text lets a reader of the database test guesses
	// of a short secret in a file.
	TarSize int64
	Stored  Stored
	// Manifest is the sealed manifest.
	Manifest []byte
}

// Committed reports whether the record names its tar file.
func (r *Record) Committed() bool { return r.Stored.Attempt != "" }

// Reserve is the request of Store.Reserve.
type Reserve struct {
	CreatedAt time.Time
	// Key is prepared before the transaction and recorded with the file set.
	Key       secret.PreparedItemKey
	Ref       Ref
	CreatedBy string
	TarSize   int64
	// Manifest is the sealed manifest.
	Manifest []byte
}

// Validate returns ErrInvalid for a request that a store must refuse.
func (r *Reserve) Validate() error {
	if r.Key.Ref().Item == "" {
		return fmt.Errorf("%w: no prepared item key", ErrInvalid)
	}

	rec := Record{
		CreatedAt:  r.CreatedAt,
		RedactedAt: time.Time{},
		Ref:        r.Ref,
		CreatedBy:  r.CreatedBy,
		ItemKey:    "",
		TarSize:    r.TarSize,
		Stored:     Stored{Attempt: "", Digest: blob.Digest{Size: 0, MD5: [16]byte{}}},
		Manifest:   r.Manifest,
	}

	return rec.Validate()
}

// Validate returns ErrInvalid for a record with a value outside its bounds. It
// does not check the item key or the stored tar file.
func (r *Record) Validate() error {
	if err := r.Ref.Validate(); err != nil {
		return err
	}

	switch {
	case !validSubject(r.CreatedBy):
		return fmt.Errorf("%w: a file set has a creator of 1 to %d bytes", ErrInvalid, maxSubject)
	case !validTime(r.CreatedAt):
		return fmt.Errorf("%w: a file set has a time in full milliseconds", ErrInvalid)
	case r.TarSize < 1 || r.TarSize > maxTarSize:
		return fmt.Errorf("%w: a file set has the size of its tar file", ErrInvalid)
	case len(r.Manifest) == 0 || len(r.Manifest) > MaxSealedManifest:
		return fmt.Errorf("%w: a sealed manifest has 1 to %d bytes", ErrInvalid, MaxSealedManifest)
	default:
		return nil
	}
}

func validSubject(s string) bool {
	return s != "" && len(s) <= maxSubject && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// Validate returns ErrInvalid for a blob that NewAttempt did not name, or for
// a sealed tar file with no size.
func (s Stored) Validate() error {
	if !validAttempt(s.Attempt) {
		return fmt.Errorf("%w: the name of the tar file", ErrInvalid)
	}

	if s.Digest.Size < 1 || s.Digest.IsZero() {
		return fmt.Errorf("%w: a sealed tar file has a size and an MD5", ErrInvalid)
	}

	return nil
}

// NewAttempt returns the name of the tar file for one write.
func NewAttempt() string { return ident.NewID(attemptPrefix) }

// UnitDir returns the directory of the tar files of a unit, inside the scope of
// its namespace. A purge of the unit deletes each blob in it.
func UnitDir(tool, unitID string) (string, error) {
	// Defense in depth: the caller validates the unit too. This check stays so
	// that a purge never lists the directory of another unit or of all units.
	if !ident.ValidSlug(tool, maxTool) || !ident.Valid(unitID, maxUnitID) {
		return "", fmt.Errorf("%w: the unit of a file set", ErrInvalid)
	}

	return blobDir + tool + "/" + unitID + "/", nil
}

// BlobKey returns the blob key of the tar file attempt of r, inside the scope
// of the namespace: file-sets/<tool>/<unit ID>/<hash>/<attempt>.
//
// Defense in depth: the store checks the names when it writes the row, and
// blob.ParseKey refuses a part "..". This check stays so that a stored row of
// another version cannot name the blob of another file set.
func BlobKey(r Ref, attempt string) (blob.Key, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}

	if !validAttempt(attempt) {
		return "", fmt.Errorf("%w: the name of the tar file", ErrInvalid)
	}

	dir, err := UnitDir(r.Unit.Tool, r.Unit.ID)
	if err != nil {
		return "", err
	}

	key, err := blob.ParseKey(dir + r.Item().Item + "/" + attempt)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return key, nil
}

// CheckRedaction is the rule for the redaction of a file set, in the transaction
// that marks the record r. The redaction must name the blob of the tar file,
// because the delete after a redaction reads its keys from there. It returns
// history.ErrInProgress for a file set whose tar file is not stored yet, or whose
// upload ended after the caller read the record: the caller tries again. It
// returns ErrInvalid for the key of another blob.
func CheckRedaction(r *Record, blobs []blob.Key) error {
	if !r.Committed() || len(blobs) == 0 {
		return fmt.Errorf("%w: the upload of the file set did not end before the redaction", history.ErrInProgress)
	}

	rel, err := BlobKey(r.Ref, r.Stored.Attempt)
	if err != nil {
		return err
	}

	ns, ok := strings.CutSuffix(blobs[0].String(), "/"+rel.String())
	if !ok || len(blobs) != 1 || strings.Count(ns, "/") != 1 {
		return fmt.Errorf("%w: the redaction names another blob than the tar file", ErrInvalid)
	}

	return nil
}

// Store is the persistence port for file sets. A file set is data of its
// namespace, so every write checks the fence and returns an error that matches
// namespace.ErrFenced for a stale fence or a fence of another namespace. The
// caller authorizes the unit first: the store does not know the principal.
type Store interface {
	// Reserve stores the record of a file set and its item key, before the tar
	// file is written. When the record exists, it changes nothing and returns
	// it: the first manifest stays. It returns ErrInvalid for a request that
	// Reserve.Validate refuses, ErrUnitNotFound for a unit that is not live in
	// the namespace, and history.ErrRedacted with the record when the file set
	// is redacted. A unit that is not live takes no upload, also when the record
	// exists.
	Reserve(ctx context.Context, r Reserve, fence namespace.Fence) (Record, error)
	// Commit names the tar file of a reserved record. The first commit wins:
	// a later one changes nothing and returns the record with the first tar
	// file, so the caller deletes its own. It returns ErrInvalid for a name or
	// a size that Stored.Validate refuses, ErrNotFound for a file set with no
	// record, ErrUnitNotFound for a unit that is not live, and
	// history.ErrRedacted.
	Commit(ctx context.Context, ref Ref, s Stored, fence namespace.Fence) (Record, error)
	// CheckUnit returns ErrUnitNotFound for a unit that is not live in its
	// namespace.
	CheckUnit(ctx context.Context, u history.Unit) error
	// Get returns the record of ref, also a redacted one. It returns
	// ErrNotFound for a file set with no record, for one whose tar file is not
	// stored yet, and for a unit of another namespace.
	Get(ctx context.Context, ref Ref) (Record, error)
	// NextUnredacted returns the next committed, unredacted record of u in
	// item order, or false at the end. Use an empty after for the first
	// record. An invalid unit or item returns ErrInvalid.
	NextUnredacted(ctx context.Context, u history.Unit, after string) (Record, bool, error)
	// RedactItem redacts the file set of r.Item in one transaction, with the
	// rules and the errors of history.Redactor: it marks the record, shreds the
	// item key, stores the redaction and writes the audit entry e. The rule of
	// the item is CheckRedaction, with the record that the transaction read.
	RedactItem(
		ctx context.Context, r history.Redaction, targets []string, e audit.Entry, fence namespace.Fence,
	) (history.Redaction, error)
}

func validHash(s string) bool {
	raw, err := hex.DecodeString(s)

	return err == nil && len(s) == digestHex && hex.EncodeToString(raw) == s
}

func validAttempt(s string) bool { return attemptPattern.MatchString(s) }

// validTime reports whether t keeps its value in a column of milliseconds.
func validTime(t time.Time) bool {
	return t.UnixMilli() > 0 && t.Equal(time.UnixMilli(t.UnixMilli()))
}
