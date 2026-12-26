package sourcesvc

import (
	"context"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Reader gives the code of a runner job to its job session.
type Reader struct {
	store source.Store
	blobs *Blobs
}

// NewReader returns a Reader over the records in store and the packs in blobs.
// Each argument is required.
func NewReader(store source.Store, blobs *Blobs) (*Reader, error) {
	if store == nil || blobs == nil {
		return nil, fmt.Errorf("%w: a source reader needs a snapshot store and the pack blobs", ErrMissingDependency)
	}

	return &Reader{store: store, blobs: blobs}, nil
}

// OfJob returns the snapshot of the job in the namespace ns, or source.ErrNotFound.
func (r *Reader) OfJob(ctx context.Context, ns namespace.Name, job string) (source.Snapshot, error) {
	s, err := r.store.OfJob(ctx, ns, job)
	if err != nil {
		return source.Snapshot{}, fmt.Errorf("get the snapshot of the job: %w", err)
	}

	return s, nil
}

// Open returns the pack of the snapshot s, which OfJob returned. The name of the blob
// comes from the record only. It returns the errors of Blobs.Open.
func (r *Reader) Open(ctx context.Context, s *source.Snapshot) (io.ReadCloser, error) {
	return r.blobs.Open(ctx, Ref{
		NamespaceID: s.NamespaceID, Namespace: s.Request.Namespace, Snapshot: s.ID, Blob: s.Pack.Blob,
	})
}
