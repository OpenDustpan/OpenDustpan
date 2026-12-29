// Package sourcesvc gets the code of the runner jobs. The operation source.fetch
// gets one commit from its Git host and stores the pack sealed in the blob
// store.
package sourcesvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	portsource "opendustpan.org/opendustpan/pkg/source"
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
	opList   = "list"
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

// spot is a key and the view of its namespace.
type spot struct {
	view *blob.Scoped
	key  blob.Key
}

// place is a pack blob in the view of its namespace.
type place struct {
	spot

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

	return b.refuse(ctx, ref.NamespaceID, opPut, at.spot, err)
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
		return nil, b.refuse(ctx, ref.NamespaceID, opGet, at.spot, err)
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

	return b.refuse(ctx, ref.NamespaceID, opDelete, at.spot, blob.DeleteRetried(ctx, at.view, at.key))
}

// packDir is the directory of the packs in the directory of a namespace.
const packDir = "source/"

// walk calls fn with the key, inside the namespace ns, and the time of each blob in the
// directory of the snapshot id, or of every snapshot when id is empty. The order is that
// of the keys, so the blobs of one snapshot come together. The walk starts after the key
// after, inside the namespace. An empty after is the first blob.
func (b *Blobs) walk(
	ctx context.Context, ns namespace.ID, id string, after blob.Key, fn func(blob.Key, time.Time) error,
) error {
	view, err := blob.NewScoped(b.store, ns)
	if err != nil {
		return fmt.Errorf("scope of the pack blobs: %w", err)
	}

	dir := view.Prefix() + packDir
	if id != "" {
		dir += id + "/"
	}

	if after != "" {
		if after, err = view.Key(after.String()); err != nil {
			return fmt.Errorf("key of a pack blob: %w", err)
		}
	}

	err = blob.WalkAfter(ctx, view, dir, after, func(o blob.Object) error {
		if outside := inside(o.Key, dir); outside != nil {
			return outside
		}

		return fn(blob.Key(strings.TrimPrefix(o.Key.String(), view.Prefix())), o.ModifiedAt)
	})

	return b.refuse(ctx, ns, opList, spot{view: view, key: blob.Key(dir)}, err)
}

// inside returns blob.ErrOutOfScope for a listed key outside the directory dir.
//
// Defense in depth: the view and the walk of the blob store refuse such a key too. This
// check stays so that a store that answers another key never gives the sweep a blob to
// delete.
func inside(key blob.Key, dir string) error {
	if !strings.HasPrefix(key.String(), dir) {
		return blob.ErrOutOfScope
	}

	return nil
}

// snapshotOf returns the ID of the snapshot whose directory has the blob key, which
// walk gave.
func snapshotOf(key blob.Key) (string, bool) {
	rest, ok := strings.CutPrefix(key.String(), packDir)
	if !ok {
		return "", false
	}

	id, name, ok := strings.Cut(rest, "/")

	return id, ok && name != "" && source.ValidID(id)
}

// remove deletes the blob key of the snapshot id. It takes each key of the directory,
// also the pack of a submodule or a large file.
func (b *Blobs) remove(ctx context.Context, ns namespace.ID, id string, key blob.Key) error {
	// Defense in depth: walk gives only the keys of the directory. This check stays so
	// that a new caller cannot delete a blob of another snapshot.
	if of, ok := snapshotOf(key); !ok || of != id {
		return fmt.Errorf("%w: the key of a pack blob", portsource.ErrInvalid)
	}

	view, err := blob.NewScoped(b.store, ns)
	if err != nil {
		return fmt.Errorf("scope of the pack blobs: %w", err)
	}

	full, err := view.Key(key.String())
	if err != nil {
		return fmt.Errorf("key of a pack blob: %w", err)
	}

	return b.refuse(ctx, ns, opDelete, spot{view: view, key: full}, blob.DeleteRetried(ctx, view, full))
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
func (b *Blobs) refuse(ctx context.Context, ns namespace.ID, op string, at spot, err error) error {
	if err == nil {
		return nil
	}

	err = fmt.Errorf("%s a pack blob: %w", op, err)
	if !errors.Is(err, blob.ErrOutOfScope) {
		return err
	}

	return errors.Join(err, b.refusals.RecordOutOfScope(ctx, ns, op, scopeaudit.PlaceOf(at.view, at.key)))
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
