package backup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
)

// BlobPages gives the blob references of a backup in the order of their keys.
type BlobPages interface {
	// Count returns the number of references.
	Count() int64
	// Visit calls page with each page of references, in order. The page is
	// valid only during the call. Visit stops at the first error of page and
	// returns it. A page that does not match the manifest is ErrCorrupt.
	Visit(ctx context.Context, page func(refs []BlobRef) error) error
}

// StageWant is what the staged data must hold. Summary.Blobs is empty: the
// references are in Blobs.
type StageWant struct {
	Blobs   BlobPages
	Summary Summary
}

// WantOf returns the StageWant of sum. It gives the references of sum in
// pages, in the order of their keys, and does not change sum.
func WantOf(sum Summary) StageWant {
	refs := slices.Clone(sum.Blobs)
	slices.SortStableFunc(refs, compareBlobKeys)

	sum.Blobs = nil

	return StageWant{Blobs: refPages{refs: refs, size: blobPageEntries}, Summary: sum}
}

// blobPageEntries is the largest number of references in one page.
const blobPageEntries = 10_000

// refPages gives the references of a list in memory in pages of size.
type refPages struct {
	refs []BlobRef
	size int
}

// Count returns the number of references.
func (p refPages) Count() int64 { return int64(len(p.refs)) }

// Visit calls page with each page of references, in order.
func (p refPages) Visit(ctx context.Context, page func(refs []BlobRef) error) error {
	for refs := range slices.Chunk(p.refs, p.size) {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("read the blob references: %w", err)
		}

		if err := page(refs); err != nil {
			return err
		}
	}

	return nil
}

// errBlobsDiffer stops the visit of the pages at the first difference. It
// does not leave CompareBlobs.
var errBlobsDiffer = errors.New("the blob references differ")

// CompareBlobs returns ErrCorrupt when staged and want do not name the same
// keys with the same seal flag, and the same size and MD5 for a key that is
// not sealed. A sealed entry of the manifest has the size and the MD5 of the
// sealed bytes, and the row has those of the plain bytes, so only the key and
// the flag of it can match. It sorts staged in place. It returns
// ErrMissingDependency when want is nil.
func CompareBlobs(ctx context.Context, staged []BlobRef, want BlobPages) error {
	if want == nil {
		return fmt.Errorf("compare the staged blob references: no reference to compare with: %w", ErrMissingDependency)
	}

	slices.SortStableFunc(staged, compareBlobKeys)

	left, same := staged, true

	err := want.Visit(ctx, func(refs []BlobRef) error {
		if len(refs) > len(left) || !slices.EqualFunc(left[:len(refs)], refs, sameStagedBlob) {
			same = false

			return errBlobsDiffer
		}

		left = left[len(refs):]

		return nil
	})
	if err != nil && same {
		return fmt.Errorf("compare the staged blob references: %w", err)
	}

	// Defense in depth: the pages hold as many references as Count says. The
	// comparison with Count stays so that pages that end early never pass.
	if !same || len(left) > 0 || want.Count() != int64(len(staged)) {
		return fmt.Errorf("staged backup names %d blob references, the manifest names %d: %w",
			len(staged), want.Count(), ErrCorrupt)
	}

	return nil
}

// compareBlobKeys orders two references by their keys.
func compareBlobKeys(a, b BlobRef) int { return cmp.Compare(a.Key, b.Key) }

// sameStagedBlob reports whether the reference of a staged row matches the
// reference of the manifest.
func sameStagedBlob(staged, want BlobRef) bool {
	if staged.Key != want.Key || staged.Sealed != want.Sealed {
		return false
	}

	return staged.Sealed || (staged.Size == want.Size && staged.MD5 == want.MD5)
}
