package backup_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// testPages gives pages of a list, and err after the last one.
type testPages struct {
	err   error
	pages [][]backup.BlobRef
	count int64
}

func (p testPages) Count() int64 { return p.count }

func (p testPages) Visit(_ context.Context, page func(refs []backup.BlobRef) error) error {
	for _, refs := range p.pages {
		if err := page(refs); err != nil {
			return err
		}
	}

	return p.err
}

// pagesOfOne gives refs in pages of one reference.
func pagesOfOne(refs ...backup.BlobRef) testPages {
	return testPages{err: nil, pages: slices.Collect(slices.Chunk(refs, 1)), count: int64(len(refs))}
}

func pageRef(key string, size int64, sealed bool) backup.BlobRef {
	return backup.BlobRef{MD5: [16]byte{1}, Key: key, Size: size, Sealed: sealed}
}

// TestCompareBlobs proves that the staged references match the pages of the
// manifest only when each key, seal flag, size and MD5 matches. The manifest
// holds the blobs and the damaged blobs as one list, so each change is at the
// first, a middle and the last key.
func TestCompareBlobs(t *testing.T) {
	t.Parallel()

	want := []backup.BlobRef{
		pageRef("namespaces/a", 1, false), pageRef("namespaces/b", 2, false), pageRef("namespaces/c", 3, false),
	}

	changes := map[string]func(refs []backup.BlobRef, i int) []backup.BlobRef{
		"a missing key": func(refs []backup.BlobRef, i int) []backup.BlobRef { return slices.Delete(refs, i, i+1) },
		"an extra key": func(refs []backup.BlobRef, i int) []backup.BlobRef {
			return append(refs, pageRef(refs[i].Key+"x", 1, false))
		},
		"a key two times": func(refs []backup.BlobRef, i int) []backup.BlobRef { return append(refs, refs[i]) },
		"another key": func(refs []backup.BlobRef, i int) []backup.BlobRef {
			refs[i].Key += "x"

			return refs
		},
		"another size": func(refs []backup.BlobRef, i int) []backup.BlobRef {
			refs[i].Size++

			return refs
		},
		"another MD5": func(refs []backup.BlobRef, i int) []backup.BlobRef {
			refs[i].MD5[0]++

			return refs
		},
		"another seal flag": func(refs []backup.BlobRef, i int) []backup.BlobRef {
			refs[i].Sealed = true

			return refs
		},
	}

	for name, change := range changes {
		for i := range want {
			t.Run(name+" at "+strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()

				staged := change(slices.Clone(want), i)
				if err := backup.CompareBlobs(
					t.Context(),
					staged,
					pagesOfOne(want...),
				); !errors.Is(
					err,
					backup.ErrCorrupt,
				) {
					t.Fatalf("CompareBlobs = %v, want ErrCorrupt", err)
				}

				other := change(slices.Clone(want), i)
				var sum backup.Summary
				sum.Blobs = other

				if err := backup.CompareBlobs(t.Context(), slices.Clone(want), backup.WantOf(sum).Blobs); !errors.Is(
					err, backup.ErrCorrupt,
				) {
					t.Fatalf("CompareBlobs with the change in the manifest = %v, want ErrCorrupt", err)
				}
			})
		}
	}
}

// TestCompareBlobsAccepts proves that the order of the staged references and
// the limits of the pages do not matter, and that a sealed key matches with
// another size and MD5.
func TestCompareBlobsAccepts(t *testing.T) {
	t.Parallel()

	want := []backup.BlobRef{
		pageRef("namespaces/a", 1, false), pageRef("namespaces/b", 2, true), pageRef("namespaces/c", 3, false),
	}
	staged := []backup.BlobRef{want[2], {MD5: [16]byte{9}, Key: "namespaces/b", Size: 9, Sealed: true}, want[0]}

	var summary backup.Summary
	summary.Blobs = slices.Clone(staged[:1:1])
	for name, pages := range map[string]backup.BlobPages{
		"pages of one": pagesOfOne(want...),
		"one page":     testPages{err: nil, pages: [][]backup.BlobRef{want}, count: 3},
		"an empty page": testPages{
			err: nil, pages: [][]backup.BlobRef{want[:2], {}, want[2:]}, count: 3,
		},
		"the list of a summary": backup.WantOf(summary).Blobs,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			refs := slices.Clone(staged)
			if pages.Count() == 1 {
				refs = refs[:1]
			}

			if err := backup.CompareBlobs(t.Context(), refs, pages); err != nil {
				t.Fatalf("CompareBlobs = %v, want nil", err)
			}
		})
	}

	var empty backup.Summary
	if err := backup.CompareBlobs(t.Context(), nil, backup.WantOf(empty).Blobs); err != nil {
		t.Fatalf("CompareBlobs of no reference = %v, want nil", err)
	}
}

// TestCompareBlobsFailsClosed proves that pages that are not complete never
// pass.
//
// Removal test: remove the check of nil, of the error of Visit, or of Count.
func TestCompareBlobsFailsClosed(t *testing.T) {
	t.Parallel()

	refs := []backup.BlobRef{pageRef("namespaces/a", 1, false)}

	if err := backup.CompareBlobs(t.Context(), nil, nil); !errors.Is(err, backup.ErrMissingDependency) {
		t.Errorf("CompareBlobs with no pages = %v, want ErrMissingDependency", err)
	}

	broken := testPages{err: errPageRead, pages: [][]backup.BlobRef{refs}, count: 1}
	if err := backup.CompareBlobs(t.Context(), slices.Clone(refs), broken); !errors.Is(err, errPageRead) {
		t.Errorf("CompareBlobs with a failed read = %v, want the error of the read", err)
	}

	short := testPages{err: nil, pages: [][]backup.BlobRef{refs}, count: 2}
	if err := backup.CompareBlobs(t.Context(), slices.Clone(refs), short); !errors.Is(err, backup.ErrCorrupt) {
		t.Errorf("CompareBlobs with pages that end early = %v, want ErrCorrupt", err)
	}
}

// TestWantOfGivesPages proves that WantOf gives the references of a summary in
// the order of their keys in pages of at most 10,000, does not change the
// summary, and stops when the context ends.
func TestWantOfGivesPages(t *testing.T) {
	t.Parallel()

	const total = 10_001

	var sum backup.Summary
	sum.SchemaVersion = 7
	for i := range total {
		sum.Blobs = append(sum.Blobs, pageRef("namespaces/"+strconv.Itoa(2*total-i), 1, false))
	}

	first := sum.Blobs[0]
	want := backup.WantOf(sum)

	if sum.Blobs[0] != first || want.Summary.Blobs != nil || want.Summary.SchemaVersion != 7 ||
		want.Blobs.Count() != total {
		t.Fatal("WantOf changed the summary, or lost a part of it")
	}

	var (
		sizes []int
		keys  []string
	)

	err := want.Blobs.Visit(t.Context(), func(refs []backup.BlobRef) error {
		sizes = append(sizes, len(refs))
		for _, ref := range refs {
			keys = append(keys, ref.Key)
		}

		return nil
	})
	if err != nil || !slices.Equal(sizes, []int{10_000, 1}) || !slices.IsSorted(keys) {
		t.Fatalf(
			"Visit = %v with pages of %v, sorted %v, want pages of 10000 and 1 in order",
			err,
			sizes,
			slices.IsSorted(keys),
		)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := want.Blobs.Visit(ctx, func([]backup.BlobRef) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("Visit after a cancel = %v, want context.Canceled", err)
	}
}
