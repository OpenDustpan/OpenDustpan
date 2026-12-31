package secret

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Sentinel errors of item keys.
var (
	// ErrShredded reports an item key that a redaction, a retention period
	// or a purge destroyed. The content that it sealed cannot be opened
	// again, by this server or from a backup.
	ErrShredded = errors.New("item key is shredded")
	// ErrInvalidItemRef reports an item reference that fails validation.
	ErrInvalidItemRef = errors.New("invalid item reference")
	// ErrItemKeyBlobMismatch reports a wrapped item key blob whose size or
	// MD5 is not the size or the MD5 that its record names. The store
	// replaced the object, or someone changed it. The server does not unwrap
	// such a blob.
	ErrItemKeyBlobMismatch = errors.New("item key blob does not match its record")
	// ErrItemKeyAttemptExpired reports an item key transaction that did not
	// commit before its attempt deadline, or whose attempt is outside its time
	// window by the clock of the database (CheckAttemptStarted). The transaction
	// rolls back.
	ErrItemKeyAttemptExpired = errors.New("item key write passed its attempt deadline")
	// ErrItemKeyBlobClockSkew reports that the clock of the blob store and
	// the clock of the server differ by more than ItemKeyBlobClockSkew, ahead
	// or behind. The cleanup deletes nothing in that run.
	ErrItemKeyBlobClockSkew = errors.New(
		"the blob store clock differs from the server clock by more than the allowed skew",
	)
)

// ItemKeyAttemptDeadline is the longest time from the start of the prepare of
// an item key to the commit of its record. The prepare starts the attempt
// before it puts the wrapped key blob, and the store commits the record later in
// its transaction, so the time from the put to the commit is shorter. A blob that
// no committed record names becomes garbage only after ItemKeyBlobGracePeriod,
// which is longer than this deadline plus ItemKeyBlobClockSkew, so the cleanup
// never deletes the blob of a write that can still commit.
const ItemKeyAttemptDeadline = blob.AttemptDeadline

// ItemKeyBlobClockSkew is the largest difference between the clock of the
// server and the clock of the blob store that the cleanup rule allows. The
// cleanup reads the age of a blob from the time of the store, so each run
// measures the difference with a probe blob first, and a larger difference
// in either direction fails the run.
const ItemKeyBlobClockSkew = 15 * time.Minute

// AttemptDeadline returns the attempt deadline of a prepare or a transaction
// of an item key that starts at start under ctx: the earlier of the deadline of
// ctx and start plus ItemKeyAttemptDeadline.
func AttemptDeadline(ctx context.Context, start time.Time) time.Time {
	deadline := start.Add(ItemKeyAttemptDeadline)

	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		return d
	}

	return deadline
}

// CheckAttemptDeadline returns ErrItemKeyAttemptExpired when now is not
// before deadline. A store calls it after the function of an item key
// transaction and before the commit.
func CheckAttemptDeadline(deadline, now time.Time) error {
	if !now.Before(deadline) {
		return fmt.Errorf(
			"%w: the commit is %s late",
			ErrItemKeyAttemptExpired,
			now.Sub(deadline).Round(time.Millisecond),
		)
	}

	return nil
}

// CheckAttemptStarted returns ErrItemKeyAttemptExpired and
// blob.ErrAttemptExpired unless an attempt that started at started can commit at
// databaseNow. Both times come from the clock of the database: started from
// ItemKeyIndex.GetItemKeyNow before the blob write, and databaseNow from the
// transaction that writes the record, which rolls back on the error. It refuses a
// zero start, a start after databaseNow, and a start more than
// ItemKeyAttemptDeadline before it.
//
// The clock of the writer never counts. A writer with a clock that is ahead could
// otherwise be suspended until its start agrees with the clock of the database,
// after a cleanup deleted its blob. One clock decides, so there is no allowed skew.
func CheckAttemptStarted(started, databaseNow time.Time) error {
	switch age := databaseNow.Sub(started); {
	case started.IsZero():
		return fmt.Errorf("%w: %w: the attempt has no start time", ErrItemKeyAttemptExpired, blob.ErrAttemptExpired)
	case age < 0:
		return fmt.Errorf("%w: %w: the attempt starts %s after the clock of the database", ErrItemKeyAttemptExpired,
			blob.ErrAttemptExpired, -age)
	case age > ItemKeyAttemptDeadline:
		return fmt.Errorf("%w: %w: the attempt started %s before the write of the record, the limit is %s",
			ErrItemKeyAttemptExpired, blob.ErrAttemptExpired, age.Round(time.Second), ItemKeyAttemptDeadline)
	default:
		return nil
	}
}

// ItemKind names what one item key seals. The kinds are the same for
// every tool.
type ItemKind string

// The item kinds.
const (
	// ItemKindState is one Pulumi update. Its key seals the update event
	// payloads and nothing else. No item key seals a checkpoint blob, a
	// journal batch blob or an OpenTofu state version. A restore depends on
	// this: it can go on without such a key, so a change that seals state with
	// it must change the restore too.
	ItemKindState ItemKind = "state"
	// ItemKindPlan is one stored plan of a job.
	ItemKindPlan ItemKind = "plan"
	// ItemKindJobLog is one version of a job log, with all its chunks.
	ItemKindJobLog ItemKind = "job-log"
	// ItemKindFileSet is the tar file of one uploaded file set.
	ItemKindFileSet ItemKind = "file-set"
	// ItemKindUnstoredState is one kept recovery file of a changing step.
	ItemKindUnstoredState ItemKind = "unstored-state"
)

// Valid reports whether k is one of the item kinds.
func (k ItemKind) Valid() bool {
	switch k {
	case ItemKindState, ItemKindPlan, ItemKindJobLog, ItemKindFileSet, ItemKindUnstoredState:
		return true
	default:
		return false
	}
}

// maxItemID bounds the item ID of an item reference.
const maxItemID = 100

// ItemRef names one history item: the scope of its unit, its kind, and
// the ID that the tool gives the item, for example an update ID or a state
// version ID. The core keeps the item ID opaque.
type ItemRef struct {
	Scope Scope
	Kind  ItemKind
	Item  string
}

// NewItemRef validates an item reference. It returns
// ErrInvalidItemRef for an unknown kind or a malformed item ID, and
// ErrInvalidScope for a malformed scope.
func NewItemRef(scope Scope, kind ItemKind, item string) (ItemRef, error) {
	if _, err := NewScope(scope.Namespace, scope.ID); err != nil {
		return ItemRef{}, err
	}

	if !kind.Valid() {
		return ItemRef{}, fmt.Errorf("%w: kind %q", ErrInvalidItemRef, kind)
	}

	if !ident.Valid(item, maxItemID) {
		return ItemRef{}, fmt.Errorf("%w: item %q", ErrInvalidItemRef, item)
	}

	return ItemRef{Scope: scope, Kind: kind, Item: item}, nil
}

// String formats the reference as namespace/scope/kind/item.
func (r ItemRef) String() string {
	return r.Scope.String() + "/" + string(r.Kind) + "/" + r.Item
}

// ItemKeyID is the stable, opaque ID of one item key, with the prefix
// "ik-".
type ItemKeyID string

// itemKeyPrefix starts every item key ID.
const itemKeyPrefix = "ik-"

// itemKeyDir is the directory, inside the scope of one namespace, of the
// blob keys of the wrapped item keys.
const itemKeyDir = "item-keys/"

// NewItemKeyID returns a new random item key ID.
func NewItemKeyID() ItemKeyID {
	return ItemKeyID(ident.NewID(itemKeyPrefix))
}

// ParseItemKeyID validates s as an item key ID. It returns
// ErrInvalidItemRef when s lacks the prefix or is not one blob key
// segment.
func ParseItemKeyID(s string) (ItemKeyID, error) {
	if !strings.HasPrefix(s, itemKeyPrefix) || len(s) == len(itemKeyPrefix) || strings.Contains(s, "/") {
		return "", fmt.Errorf("%w: item key ID %q", ErrInvalidItemRef, s)
	}

	if _, err := blob.ParseKey(itemKeyDir + s); err != nil {
		return "", fmt.Errorf("%w: item key ID %q", ErrInvalidItemRef, s)
	}

	return ItemKeyID(s), nil
}

// ItemKeyBlobInfo describes the wrapped key blob that a record names: its
// version, the attempt part of its key, and the size and MD5 of its bytes, so
// that a backup copies and checks it like every other blob, and a read checks
// the bytes before it unwraps them. The MD5 is a checksum for integrity only.
// The AEAD tag of the wrapped key authenticates the bytes.
//
// Attempt is the attempt part of the blob key. Each write of a wrapped key
// makes a new attempt part, so two writes never share a key, and a store that
// replaces an object on a second write never replaces a key that a record
// names.
type ItemKeyBlobInfo struct {
	Attempt string
	MD5     [16]byte
	Size    int64
	Version int
}

// ItemKey is the record of one item key, as SQL keeps it. The wrapped
// key itself is not part of the record: it is the blob that ItemKeyBlobs.Key
// names with Blob.Version and Blob.Attempt. ShreddedAt is the zero time while the key exists.
type ItemKey struct {
	CreatedAt  time.Time
	ShreddedAt time.Time
	Ref        ItemRef
	ID         ItemKeyID
	WrapperID  string
	Blob       ItemKeyBlobInfo
}

// Shredded reports whether the key is shredded.
func (k ItemKey) Shredded() bool {
	return !k.ShreddedAt.IsZero()
}

// ItemKeyIndex is the persistence port for item key records. Each
// history item has one record. A record never comes back after a shred: a
// new item gets a new key. No method creates a record: only a store method that
// creates an item writes the record, in the transaction of the item row. The
// SQL adapter that implements it also
// implements the tool tables and the Redactor of the history package, so a
// key record and its item row, and a shred and the redaction, commit in one
// transaction.
type ItemKeyIndex interface {
	// GetItemKey returns the record of ref. It returns ErrKeyNotFound
	// when no record exists, and ErrShredded with the record when the key
	// is shredded.
	GetItemKey(ctx context.Context, ref ItemRef) (ItemKey, error)
	// GetItemKeyNow returns what GetItemKey returns, and the time on the clock
	// of the database. The same statement reads both. The time is the time of
	// the read, not the start of a transaction, and it is set also with
	// ErrKeyNotFound and ErrShredded. With each other error it is zero.
	GetItemKeyNow(ctx context.Context, ref ItemRef) (ItemKey, time.Time, error)
	// ShredItemKey marks the record of ref shredded at the time at, and
	// returns it. A second shred returns the record with the first shred
	// time and no error. It returns ErrKeyNotFound when no record exists,
	// and namespace.ErrFenced when the fence is stale. The caller deletes
	// the key blob after the commit.
	ShredItemKey(ctx context.Context, ref ItemRef, at time.Time, fence namespace.Fence) (ItemKey, error)
	// ListItemKeys returns at most limit records of scope, shredded or
	// not, ordered by ID, after the ID after (empty for the first page). A
	// purge reads them to shred every key of a unit.
	ListItemKeys(ctx context.Context, scope Scope, after ItemKeyID, limit int) ([]ItemKey, error)
	// ListItemKeyWrapperIDs returns the distinct wrapper IDs of records that
	// are not shredded, ordered, for the start-up check. It returns an empty
	// list when no such record exists.
	ListItemKeyWrapperIDs(ctx context.Context) ([]string, error)
}

// ItemSealer seals and opens the content of history items, each item
// under its own random item key. It never derives an item key from
// another key, so a shred makes every copy of the content unreadable, also
// the copies in backups. binding is the extra associated data of the
// content, for example the state version ID, so that content of one item
// does not open as another part of the same item.
type ItemSealer interface {
	// PrepareItemKey makes the item key of the new item ref, in the namespace
	// ns: it wraps a random key and writes the blob. The caller calls it before
	// the transaction that creates the item, gives the result to the store,
	// and never calls it while a transaction of the store is open. The content
	// seals only after the store committed the record.
	//
	// When ref has a stored record already, shredded or not, it writes no blob,
	// and the result is Stored. It returns ErrKeyNotConfigured when no
	// key-encryption key is configured, and namespace.ErrFenced when ns is not
	// the namespace of ref. The deadline of the attempt bounds the blob write
	// too: a write that does not end before it fails with
	// ErrItemKeyAttemptExpired. On each error there is no prepared key, so no record
	// can name the blob. ItemKeyBlobs.Garbage finds a blob that no record names
	// after ItemKeyBlobGracePeriod, but nothing calls it now.
	PrepareItemKey(ctx context.Context, ref ItemRef, ns namespace.Namespace) (PreparedItemKey, error)
	// DiscardItemKey deletes the blob of p, best effort. The caller calls it
	// only when the answer of the store proves that no record names p: another
	// record or another item won, or the store refused the write for sure. After
	// any other error it does not call it, because the commit can be unknown:
	// the blob stays, and nothing deletes it now.
	//
	// It deletes only the blob that the prepare of p wrote, and only when the
	// stored record of the item is not the record of p.
	DiscardItemKey(ctx context.Context, p PreparedItemKey)
	// SealContent seals the plaintext in r with the item key of ref. The
	// caller streams the result. It returns ErrKeyNotFound when ref has no
	// item key and ErrShredded when the key is shredded.
	SealContent(ctx context.Context, ref ItemRef, binding []byte, r io.Reader) (io.Reader, error)
	// OpenContent opens a stream that SealContent sealed for ref and
	// binding. It reads the record before any blob, so it returns
	// ErrShredded at once after a shred on any instance. It returns
	// ErrKeyNotFound when ref has no item key, and ErrDecrypt for a
	// stream of another item, record or binding, or a changed stream. The
	// reader can hold the raw item key until it reads the stream header. The
	// caller closes the reader: Close clears the key, also when the reader
	// was never read, and a Read after Close returns ErrStreamClosed.
	OpenContent(ctx context.Context, ref ItemRef, binding []byte, r io.Reader) (io.ReadCloser, error)
	// SealContents seals the Data of each part with the item key of ref and
	// the Binding of the part, as SealContent does, and opens the key one
	// time for all of them. It returns the sealed bytes in the order of
	// parts, and the errors of SealContent. On an error it returns no part.
	// The caller bounds the number and the size of the parts.
	SealContents(ctx context.Context, ref ItemRef, parts []ContentPart) ([][]byte, error)
	// OpenContents opens the Data of each part, as OpenContent does, and
	// opens the key one time for all of them. It returns the plain bytes in
	// the order of parts, and the errors of OpenContent, also ErrDecrypt for
	// a part of another item or binding. On an error it returns no part.
	OpenContents(ctx context.Context, ref ItemRef, parts []ContentPart) ([][]byte, error)
}

// ContentPart is one content of a batch of SealContents or OpenContents:
// its binding and its bytes.
type ContentPart struct {
	Binding []byte
	Data    []byte
}

// itemKeyAADLabel starts the associated data of a wrapped item key, and
// itemContentAADLabel starts the associated data of each chunk of the content
// that an item key seals. Each purpose has its own label, so a wrapped key
// never opens as content and content never opens as a wrapped key. Both
// differ from aadLabel, so no item ciphertext opens as the value of a scope,
// and no value of a scope opens as an item. Both differ from streamKeyInfo,
// the HKDF info of a stream key.
const (
	itemKeyAADLabel     = "opendustpan/item-key/v1"
	itemContentAADLabel = "opendustpan/item-content/v1"
)

// itemAADLengthBase is the base of the length before each part of itemAAD.
const itemAADLengthBase = 10

// itemAAD is the associated data of one purpose, label, for the item ref and
// the item key record id. Each part has its length before it, in decimal
// digits and then a colon, so the encoding alone keeps the parts apart: no
// value of one part, a zero byte or a colon included, can move bytes into the
// next part.
//
// Defense in depth: NewItemRef and ParseItemKeyID refuse a part with a zero
// byte. The length prefix stays so that the encoding does not rely on them.
func itemAAD(label string, ref ItemRef, id ItemKeyID) []byte {
	parts := []string{
		label, ref.Scope.Namespace.String(), ref.Scope.ID, string(ref.Kind), ref.Item, string(id),
	}

	var aad []byte

	for _, p := range parts {
		aad = strconv.AppendInt(aad, int64(len(p)), itemAADLengthBase)
		aad = append(aad, ':')
		aad = append(aad, p...)
	}

	return aad
}

// itemKeyAAD is the associated data that binds a wrapped item key to the
// scope, the kind and the item ID of ref, and to the ID of its record. A
// wrapped key that is put under another record does not unwrap.
func itemKeyAAD(ref ItemRef, id ItemKeyID) []byte {
	return itemAAD(itemKeyAADLabel, ref, id)
}

// itemContent is the aadSource of the content that one item key seals: the
// reference of the item and the ID of its key record.
type itemContent struct {
	ref ItemRef
	id  ItemKeyID
}

// aad binds each chunk of the content to the scope, the kind and the item ID
// of the reference, and to the ID of the key record. Content that is put
// under another record does not open.
func (c itemContent) aad() []byte {
	return itemAAD(itemContentAADLabel, c.ref, c.id)
}
