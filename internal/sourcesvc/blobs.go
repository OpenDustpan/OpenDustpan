// Package sourcesvc gets the code of the runner jobs. The operation source.fetch
// gets one commit from its Git host and stores the pack sealed in the blob
// store.
package sourcesvc

import (
	"context"
	"errors"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// ErrMissingDependency reports a constructor call with no value for a dependency.
var ErrMissingDependency = errors.New("the source service has a missing dependency")

// scopeID is the ID of the data key of the packs of one namespace.
const scopeID = "source-snapshots"

// The operations that the audit entry of a refused key names.
const (
	opPut    = "put"
	opGet    = "get"
	opDelete = "delete"
)

// BlobFamily is the family of the pack blobs, as the audit entry of a refusal
// names it.
func BlobFamily() scopeaudit.Family {
	return scopeaudit.Family{Blobs: "source pack blob", Dir: "source"}
}

// Sealer seals and opens a stream with the data key of a scope. The secret
// service implements it.
type Sealer interface {
	SealStream(ctx context.Context, scope secret.Scope, binding []byte, r io.Reader) (io.Reader, error)
	OpenStream(ctx context.Context, scope secret.Scope, binding []byte, r io.Reader) (io.ReadCloser, error)
}

// Blobs reads and writes the sealed packs. The scope of each call is the
// namespace of the record of the snapshot, and never a value of a request.
type Blobs struct {
	store    blob.Store
	sealer   Sealer
	refusals scopeaudit.Recorder
}

// NewBlobs returns the sealed packs over store. Each argument is required.
func NewBlobs(store blob.Store, sealer Sealer, refusals scopeaudit.Recorder) (*Blobs, error) {
	if store == nil || sealer == nil || refusals == nil {
		return nil, fmt.Errorf("%w: the packs need a blob store, the secrets and the recorder of refusals",
			ErrMissingDependency)
	}

	return &Blobs{store: store, sealer: sealer, refusals: refusals}, nil
}

// Ref names one pack blob. The caller takes the namespace from the record of the
// snapshot.
type Ref struct {
	NamespaceID namespace.ID
	Namespace   namespace.Name
	Snapshot    string
	Blob        string
}

// place is a pack blob in the view of its namespace.
type place struct {
	view    *blob.Scoped
	key     blob.Key
	scope   secret.Scope
	binding []byte
}

// Put seals the pack in r and stores it.
func (b *Blobs) Put(ctx context.Context, ref Ref, r io.Reader) error {
	at, err := b.place(ref)
	if err != nil {
		return err
	}

	sealed, err := b.sealer.SealStream(ctx, at.scope, at.binding, r)
	if err != nil {
		return fmt.Errorf("seal the pack: %w", err)
	}

	all := &whole{r: sealed, end: false}
	if err = at.view.Put(ctx, at.key, all); err == nil && !all.end {
		// Without this, a store that stops early leaves a pack that nobody can open.
		err = errCut
	}

	return b.refuse(ctx, ref, opPut, at, err)
}

// errCut reports a blob store that ended a write before the end of the pack.
var errCut = errors.New("the blob store did not read the whole pack")

// whole records whether its reader read r to its end.
type whole struct {
	r   io.Reader
	end bool
}

// Read implements io.Reader.
func (w *whole) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	// Only io.EOF itself is the end. An error that wraps it is a failure, for example
	// of a connection, and the store must not keep a pack that is cut there.
	if err == io.EOF {
		w.end = true

		return n, io.EOF
	}

	if err != nil {
		return n, fmt.Errorf("read the sealed pack: %w", err)
	}

	return n, nil
}

// Open returns the pack. It returns blob.ErrNotFound for a pack that does not
// exist. A read returns secret.ErrDecrypt for a blob that changed or that is the
// blob of another snapshot.
func (b *Blobs) Open(ctx context.Context, ref Ref) (io.ReadCloser, error) {
	at, err := b.place(ref)
	if err != nil {
		return nil, err
	}

	sealed, err := at.view.Get(ctx, at.key)
	if err != nil {
		return nil, b.refuse(ctx, ref, opGet, at, err)
	}

	plain, err := b.sealer.OpenStream(ctx, at.scope, at.binding, sealed)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open the pack: %w", err), sealed.Close())
	}

	return &opened{ReadCloser: plain, sealed: sealed}, nil
}

// Delete deletes the pack. A pack that does not exist is not an error.
func (b *Blobs) Delete(ctx context.Context, ref Ref) error {
	at, err := b.place(ref)
	if err != nil {
		return err
	}

	return b.refuse(ctx, ref, opDelete, at, blob.DeleteRetried(ctx, at.view, at.key))
}

// place returns the place of ref.
func (b *Blobs) place(ref Ref) (place, error) {
	var none place

	rel, err := source.PackKey(ref.Snapshot, ref.Blob)
	if err != nil {
		return none, err
	}

	view, err := blob.NewScoped(b.store, ref.NamespaceID)
	if err != nil {
		return none, fmt.Errorf("scope of the pack blobs: %w", err)
	}

	scope, err := secret.NewScope(ref.Namespace, scopeID)
	if err != nil {
		return none, fmt.Errorf("scope of the pack key: %w", err)
	}

	key, err := view.Key(rel.String())
	if err != nil {
		return none, fmt.Errorf("key of a pack blob: %w", err)
	}

	// The binding is the whole key, so the blob of another snapshot or of another
	// attempt does not open, also when a person copies it to this key.
	return place{view: view, key: key, scope: scope, binding: []byte(key)}, nil
}

// refuse returns err with the operation, and writes the audit entry of a key
// outside the namespace.
//
// Defense in depth: source.PackKey builds the key from checked parts. The view
// refuses a key outside its namespace too, and this entry shows the attempt.
func (b *Blobs) refuse(ctx context.Context, ref Ref, op string, at place, err error) error {
	if err == nil {
		return nil
	}

	err = fmt.Errorf("%s a pack blob: %w", op, err)
	if !errors.Is(err, blob.ErrOutOfScope) {
		return err
	}

	return errors.Join(err, b.refusals.RecordOutOfScope(ctx, ref.NamespaceID, op, scopeaudit.PlaceOf(at.view, at.key)))
}

// opened closes the sealed blob with its plaintext.
type opened struct {
	io.ReadCloser

	sealed io.Closer
}

// Close implements io.Closer.
func (o *opened) Close() error {
	return errors.Join(o.ReadCloser.Close(), o.sealed.Close())
}
