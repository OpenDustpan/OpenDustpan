package secret

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// itemKeyBlobVersion is the version of the blob that PrepareItemKey writes. The
// key-encryption key wraps it directly.
const itemKeyBlobVersion = 1

// NamespaceReader reads a namespace for its ID, which names its blob scope.
// namespace.Store and every SQL store adapter implement it.
type NamespaceReader interface {
	GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// ItemSealerConfig holds the dependencies of an ItemKeySealer.
type ItemSealerConfig struct {
	Index ItemKeyIndex
	Blobs *ItemKeyBlobs
	// Wrapper holds the key-encryption key. It may be nil when no key is
	// configured; PrepareItemKey, SealContent and OpenContent then fail with
	// ErrKeyNotConfigured.
	Wrapper    Wrapper
	Namespaces NamespaceReader
	// Now gives the creation times of the records. Nil means time.Now.
	Now func() time.Time
}

// ItemKeySealer is the ItemSealer over the key records of an ItemKeyIndex and
// the wrapped key blobs of ItemKeyBlobs. Each item has its own random key.
// The Wrapper wraps it with the associated data of the item and of the ID of
// its record, and the content seals as a stream under a key that the stream
// derives from the item key. The associated data of each chunk holds the item
// and the ID of the record too.
type ItemKeySealer struct {
	index      ItemKeyIndex
	blobs      *ItemKeyBlobs
	wrapper    Wrapper
	namespaces NamespaceReader
	now        func() time.Time
}

var _ ItemSealer = (*ItemKeySealer)(nil)

// NewItemKeySealer returns an ItemKeySealer. Index, Blobs and Namespaces are
// required.
func NewItemKeySealer(cfg ItemSealerConfig) (*ItemKeySealer, error) {
	switch {
	case cfg.Index == nil:
		return nil, fmt.Errorf("%w: item key index", ErrMissingDependency)
	case cfg.Blobs == nil:
		return nil, fmt.Errorf("%w: item key blobs", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return nil, fmt.Errorf("%w: namespace reader", ErrMissingDependency)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &ItemKeySealer{
		index: cfg.Index, blobs: cfg.Blobs, wrapper: cfg.Wrapper, namespaces: cfg.Namespaces, now: now,
	}, nil
}

// checkRef validates ref again. A caller builds a reference with NewItemRef,
// but a struct literal skips that.
//
// Defense in depth: the index and the blob view check the parts of a
// reference too. This check stays so that a reference that was not built with
// NewItemRef never reaches the associated data.
func checkRef(ref ItemRef) error {
	if _, err := NewItemRef(ref.Scope, ref.Kind, ref.Item); err != nil {
		return err
	}

	return nil
}

// PrepareItemKey implements ItemSealer. It reads the index first, so an item
// that has its record gets no second blob. A failed write can leave a blob that
// no record names. Nothing deletes that blob now.
func (s *ItemKeySealer) PrepareItemKey(
	ctx context.Context, ref ItemRef, ns namespace.Namespace,
) (PreparedItemKey, error) {
	if err := checkRef(ref); err != nil {
		return PreparedItemKey{}, err
	}

	if s.wrapper == nil {
		return PreparedItemKey{}, fmt.Errorf("prepare item key of %s: %w", ref, ErrKeyNotConfigured)
	}

	// Defense in depth: the store compares the namespace of the record with
	// its fence too. This check stays so that no wrapped key is written to the
	// blob scope of another namespace. It does not rely on the store.
	if ref.Scope.Namespace != ns.Name {
		return PreparedItemKey{}, fmt.Errorf("%w: item names %q, the caller names %q", namespace.ErrFenced,
			ref.Scope.Namespace, ns.Name)
	}

	// The attempt starts before the blob write, so the time from the write to
	// the commit is always shorter than the attempt. The store decides on the
	// clock of the database, so the start comes from that clock: a clock of this
	// host that is ahead would make a late commit look early.
	//
	// Defense in depth: the deadline bounds elapsed time on the clock of the
	// process, as the stores and ctx do. It stays so that a late write ends also
	// when the clock of the database is wrong. It does not use the configured
	// clock, which gives the times of the records only.
	deadline := AttemptDeadline(ctx, time.Now())

	existing, started, err := s.index.GetItemKeyNow(ctx, ref)

	switch {
	case err == nil || errors.Is(err, ErrShredded):
		return PreparedItemKey{started: started, deadline: deadline, key: existing, ns: ns.ID, stored: true}, nil
	case !errors.Is(err, ErrKeyNotFound):
		return PreparedItemKey{}, fmt.Errorf("prepare item key of %s: %w", ref, err)
	default:
	}

	key, err := s.putNewKeyBefore(ctx, deadline, ref, ns.ID)
	if err != nil {
		return PreparedItemKey{}, err
	}

	return PreparedItemKey{started: started, deadline: deadline, key: key, ns: ns.ID, stored: false}, nil
}

// discardTimeout bounds the delete of the blob of a prepared key that no
// record names.
const discardTimeout = 10 * time.Second

// DiscardItemKey implements ItemSealer. The delete survives a canceled
// request. A failed delete is not an error: the blob stays, no record names it,
// and nothing deletes it now.
func (s *ItemKeySealer) DiscardItemKey(ctx context.Context, p PreparedItemKey) {
	// A stored key wrote no blob, and its record names a blob in use. A value
	// of NewPreparedItemKey names no namespace, so it has no blob.
	if p.stored || p.ns == "" {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), discardTimeout)
	defer cancel()

	// Defense in depth: the caller calls this only for a key that lost. This
	// check stays so that a wrong call never deletes a blob that a record names:
	// the content of that item could never open again. When the index does not
	// answer, the blob stays.
	rec, err := s.index.GetItemKey(ctx, p.key.Ref)
	if err != nil && !errors.Is(err, ErrKeyNotFound) && !errors.Is(err, ErrShredded) {
		return
	}

	if !errors.Is(err, ErrKeyNotFound) && rec.ID == p.key.ID {
		return
	}

	blobKey, err := s.blobs.Key(p.ns, p.key.ID, p.key.Blob.Version, p.key.Blob.Attempt)
	if err != nil {
		return
	}

	// Defense in depth: the check above keeps the blob of the stored record. The
	// key stays unique to the attempt of p, so that the delete never removes the
	// blob of another write of the same item, whatever the index answered. After
	// a failed delete the blob stays.
	if err = s.blobs.Delete(ctx, p.ns, blobKey); err != nil {
		return
	}
}

// SealContent implements ItemSealer.
func (s *ItemKeySealer) SealContent(
	ctx context.Context, ref ItemRef, binding []byte, r io.Reader,
) (io.Reader, error) {
	if err := checkBinding(binding); err != nil {
		return nil, err
	}

	key, id, err := s.openItemKey(ctx, ref)
	if err != nil {
		return nil, err
	}

	defer clear(key)

	return sealStreamWith(key, itemContent{ref: ref, id: id}, binding, r)
}

// SealPreparedContent seals content with the item key of a prepared key before
// a store commits the record of that key. The caller prepares the key with
// PrepareItemKey, seals the content, writes its blob, and gives the key to the
// store that writes the record in the transaction of the item. It returns the
// errors of PrepareItemKey and of the wrapper.
func (s *ItemKeySealer) SealPreparedContent(
	ctx context.Context, p PreparedItemKey, binding []byte, r io.Reader,
) (io.Reader, error) {
	if err := checkBinding(binding); err != nil {
		return nil, err
	}

	key, id, err := s.openPreparedItemKey(ctx, p)
	if err != nil {
		return nil, err
	}

	defer clear(key)

	return sealStreamWith(key, itemContent{ref: p.key.Ref, id: id}, binding, r)
}

// OpenContent implements ItemSealer. It reads the record before any blob, so
// a shredded key answers ErrShredded at once. The reader holds the item key
// until it reads the stream header or until Close, so the caller closes it.
func (s *ItemKeySealer) OpenContent(
	ctx context.Context, ref ItemRef, binding []byte, r io.Reader,
) (io.ReadCloser, error) {
	if err := checkBinding(binding); err != nil {
		return nil, err
	}

	key, id, err := s.openItemKey(ctx, ref)
	if err != nil {
		return nil, err
	}

	return openStreamWith(key, itemContent{ref: ref, id: id}, binding, r, true), nil
}

// SealContents implements ItemSealer. It checks every binding before it reads
// the key.
func (s *ItemKeySealer) SealContents(ctx context.Context, ref ItemRef, parts []ContentPart) ([][]byte, error) {
	for i := range parts {
		if err := checkBinding(parts[i].Binding); err != nil {
			return nil, fmt.Errorf("part %d: %w", i, err)
		}
	}

	key, id, err := s.openItemKey(ctx, ref)
	if err != nil {
		return nil, err
	}

	defer clear(key)

	content := itemContent{ref: ref, id: id}
	out := make([][]byte, 0, len(parts))

	for i := range parts {
		r, err := sealStreamWith(key, content, parts[i].Binding, bytes.NewReader(parts[i].Data))
		if err != nil {
			return nil, fmt.Errorf("seal part %d: %w", i, err)
		}

		sealed, err := io.ReadAll(r)
		if err != nil {
			return nil, fmt.Errorf("seal part %d: %w", i, err)
		}

		out = append(out, sealed)
	}

	return out, nil
}

// OpenContents implements ItemSealer. It reads the record before any blob, so
// a shredded key answers ErrShredded at once. It reads each part to its end,
// and clears the key after the last part.
func (s *ItemKeySealer) OpenContents(ctx context.Context, ref ItemRef, parts []ContentPart) ([][]byte, error) {
	for i := range parts {
		if err := checkBinding(parts[i].Binding); err != nil {
			return nil, fmt.Errorf("part %d: %w", i, err)
		}
	}

	key, id, err := s.openItemKey(ctx, ref)
	if err != nil {
		return nil, err
	}

	defer clear(key)

	content := itemContent{ref: ref, id: id}
	out := make([][]byte, 0, len(parts))

	for i := range parts {
		plain, err := openPart(key, content, parts[i])
		if err != nil {
			return nil, fmt.Errorf("open part %d: %w", i, err)
		}

		out = append(out, plain)
	}

	return out, nil
}

// openPreparedItemKey returns the raw item key of a prepared key that no
// transaction committed yet. When the store had the record already, it reads
// the record as openItemKey does.
func (s *ItemKeySealer) openPreparedItemKey(
	ctx context.Context, p PreparedItemKey,
) ([]byte, ItemKeyID, error) {
	if p.stored {
		return s.openItemKey(ctx, p.key.Ref)
	}

	if err := checkRef(p.key.Ref); err != nil {
		return nil, "", err
	}

	if p.key.Shredded() {
		return nil, "", fmt.Errorf("item key of %s: %w", p.key.Ref, ErrShredded)
	}

	if _, idErr := ParseItemKeyID(string(p.key.ID)); idErr != nil {
		return nil, "", fmt.Errorf("%w: the prepared key of %s has an ID that is not valid", ErrDecrypt, p.key.Ref)
	}

	if s.wrapper == nil {
		return nil, "", fmt.Errorf("item key of %s: %w", p.key.Ref, ErrKeyNotConfigured)
	}

	if p.key.WrapperID != s.wrapper.ID() {
		return nil, "", fmt.Errorf("%w: key of %s is wrapped by %q, server holds %q",
			ErrDecrypt, p.key.Ref, p.key.WrapperID, s.wrapper.ID())
	}

	ns, err := s.namespaces.GetNamespace(ctx, p.key.Ref.Scope.Namespace)
	if err != nil {
		return nil, "", fmt.Errorf("item key of %s: %w", p.key.Ref, err)
	}

	blobKey, err := s.blobs.KeyOfRecord(ctx, ns.ID, p.key.ID, p.key.Blob)
	if err != nil {
		return nil, "", fmt.Errorf("item key blob of %s: %w", p.key.Ref, err)
	}

	wrapped, err := s.blobs.Get(ctx, ns.ID, blobKey, p.key.Blob)
	if err != nil {
		return nil, "", fmt.Errorf("item key blob of %s: %w", p.key.Ref, err)
	}

	key, err := unwrapKey(
		ctx,
		s.wrapper,
		sealedKey{wrapperID: p.key.WrapperID, ciphertext: wrapped},
		itemKeyAAD(p.key.Ref, p.key.ID),
		"item key of "+p.key.Ref.String(),
	)
	if err != nil {
		return nil, "", err
	}

	return key, p.key.ID, nil
}

// openPart opens one part of a batch and reads it to the end. The reader
// clears the key that it gets, so the part gets its own copy, and Close
// clears that copy also when the read fails before the header.
func openPart(key []byte, content itemContent, part ContentPart) ([]byte, error) {
	rd := openStreamWith(bytes.Clone(key), content, part.Binding, bytes.NewReader(part.Data), true)
	plain, err := io.ReadAll(rd)

	return plain, errors.Join(err, rd.Close())
}

// openItemKey returns the raw item key of ref and the ID of its record. The
// caller clears the key. It reads the record first and returns ErrShredded for
// a shredded record and ErrKeyNotFound for no record or no blob. It reads only
// the blob key that the record names, with its version and its attempt part,
// and it compares the size and the MD5 of the blob with the record before it
// unwraps the key. A blob that does not match gives ErrItemKeyBlobMismatch. A
// key that does not unwrap for ref and the record ID gives ErrDecrypt.
func (s *ItemKeySealer) openItemKey(ctx context.Context, ref ItemRef) ([]byte, ItemKeyID, error) {
	if err := checkRef(ref); err != nil {
		return nil, "", err
	}

	rec, err := s.index.GetItemKey(ctx, ref)
	if err != nil {
		if errors.Is(err, ErrInvalidItemRef) {
			// checkRef accepted ref, so the index refused the stored record:
			// for example a record that names no blob key.
			err = s.refuseInvalidRecord(ctx, ref, err)
		}

		return nil, "", fmt.Errorf("item key of %s: %w", ref, err)
	}

	// Defense in depth: the index looked the record up by the reference. This
	// check stays so that a record of another item never opens the content of
	// this one.
	if rec.Ref != ref {
		return nil, "", fmt.Errorf("%w: the record is not the record of %s", ErrDecrypt, ref)
	}

	// Defense in depth: the store adapter and the blob view check the record
	// ID too, and the associated data puts a length before each part. This
	// check stays so that a record ID that is not valid never reaches the
	// associated data.
	if _, idErr := ParseItemKeyID(string(rec.ID)); idErr != nil {
		return nil, "", fmt.Errorf("%w: the record of %s has an ID that is not valid", ErrDecrypt, ref)
	}

	if s.wrapper == nil {
		return nil, "", fmt.Errorf("item key of %s: %w", ref, ErrKeyNotConfigured)
	}

	// Defense in depth: unwrapKey checks the wrapper ID too. This check stays
	// so that a key of another wrapper reads no namespace and no blob.
	if !Holds(s.wrapper, rec.WrapperID) {
		return nil, "", fmt.Errorf("%w: key of %s is wrapped by %q, server holds %q",
			ErrDecrypt, ref, rec.WrapperID, s.wrapper.ID())
	}

	ns, err := s.namespaces.GetNamespace(ctx, ref.Scope.Namespace)
	if err != nil {
		return nil, "", fmt.Errorf("item key of %s: %w", ref, err)
	}

	// The record names the blob version and the attempt part. A blob of
	// another version or another attempt, for example a stray or planted
	// blob, is never read.
	//
	// Defense in depth: the store adapter refuses a stored record with no
	// valid blob, and Get compares the record with the key. This check stays
	// so that an index that does not check its rows still cannot make the
	// sealer read a blob that the record does not name, and the refusal has
	// its audit entry.
	blobKey, err := s.blobs.KeyOfRecord(ctx, ns.ID, rec.ID, rec.Blob)
	if err != nil {
		return nil, "", fmt.Errorf("item key blob of %s: %w", ref, err)
	}

	// Get compares the size and the MD5 of the blob with the record before it
	// returns the bytes, so a replaced blob never reaches the unwrap.
	wrapped, err := s.blobs.Get(ctx, ns.ID, blobKey, rec.Blob)
	if err != nil {
		return nil, "", fmt.Errorf("item key blob of %s: %w", ref, err)
	}

	// The associated data holds the record ID, so a wrapped key that was
	// put under the blob key of another record does not unwrap.
	key, err := unwrapKey(
		ctx,
		s.wrapper,
		sealedKey{wrapperID: rec.WrapperID, ciphertext: wrapped},
		itemKeyAAD(ref, rec.ID),
		"item key of "+ref.String(),
	)
	if err != nil {
		return nil, "", err
	}

	return key, rec.ID, nil
}

// refuseInvalidRecord writes the refusal of a stored record of ref that the
// index refused with err, in the namespace of ref, and returns err. When the
// namespace cannot be read, the refusal cannot name it, so it returns err
// joined with that failure.
func (s *ItemKeySealer) refuseInvalidRecord(ctx context.Context, ref ItemRef, err error) error {
	ns, nsErr := s.namespaces.GetNamespace(ctx, ref.Scope.Namespace)
	if nsErr != nil {
		return errors.Join(err, fmt.Errorf("record the refusal: %w", nsErr))
	}

	return s.blobs.RefuseInvalidRecord(ctx, ns.ID, err)
}

// putNewKeyBefore is putNewKey with a bound. No store accepts the key after
// deadline, so a blob write that does not end must not hold the caller longer. It
// then returns ErrItemKeyAttemptExpired.
func (s *ItemKeySealer) putNewKeyBefore(
	ctx context.Context, deadline time.Time, ref ItemRef, ns namespace.ID,
) (ItemKey, error) {
	putCtx, cancel := context.WithDeadlineCause(ctx, deadline, ErrItemKeyAttemptExpired)
	defer cancel()

	key, err := s.putNewKey(putCtx, ref, ns)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(putCtx), ErrItemKeyAttemptExpired) {
		return ItemKey{}, fmt.Errorf("%w: %w", ErrItemKeyAttemptExpired, err)
	}

	return key, err
}

// putNewKey wraps a new item key for ref, writes its blob in the scope of the
// namespace ns, and returns the record that names the blob. It writes no record.
func (s *ItemKeySealer) putNewKey(ctx context.Context, ref ItemRef, ns namespace.ID) (ItemKey, error) {
	// The ID comes first: the associated data of the wrapped key holds it.
	id := NewItemKeyID()

	wrapped, err := wrapNewKey(ctx, s.wrapper, itemKeyAAD(ref, id), "item key of "+ref.String())
	if err != nil {
		return ItemKey{}, err
	}

	// Each write has its own attempt part, so this write never replaces a
	// blob of another write, also on a store that does not refuse a second
	// write to a key. The record names the attempt part.
	blobKey, attempt, err := s.blobs.NewKey(ns, id, itemKeyBlobVersion)
	if err != nil {
		return ItemKey{}, fmt.Errorf("item key blob of %s: %w", ref, err)
	}

	if err = s.blobs.Put(ctx, ns, blobKey, wrapped); err != nil {
		return ItemKey{}, fmt.Errorf("store item key blob of %s: %w", ref, err)
	}

	digest := blob.DigestBytes(wrapped)

	return ItemKey{
		CreatedAt:  s.now().UTC(),
		ShreddedAt: time.Time{},
		Ref:        ref,
		ID:         id,
		WrapperID:  s.wrapper.ID(),
		Blob: ItemKeyBlobInfo{
			Version: itemKeyBlobVersion,
			Attempt: attempt,
			Size:    digest.Size,
			MD5:     digest.MD5,
		},
	}, nil
}
