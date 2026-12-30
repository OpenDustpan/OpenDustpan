package blobrefs_test

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/blobrefs"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/registry"
)

// sizedRelease returns a release with one archive for each size. Each archive
// has its own content hash, so the collector counts each one.
func sizedRelease(name string, sizes ...int64) registry.Release {
	rel := release(nil)
	rel.Address.Name = name
	rel.Archives = nil
	rel.Files = nil

	for i, size := range sizes {
		hash := fmt.Sprintf("%064x", i+1)

		rel.Archives = append(rel.Archives, registry.Archive{
			Platform: "", FileName: fmt.Sprintf("a%d.zip", i), SHA256: hash, Size: size, H1: "",
		})
		rel.Files = append(rel.Files, registry.StoredFile{SHA256: hash, Size: size, MD5: md5Hex})
	}

	rel.PublishedAt = time.Unix(1, 0).UTC()

	return rel
}

// TestCollectorReleaseRegistryFileLimits sends the sizes at, under and over
// the limit of one file, and a namespace with many large files. The backup refuses a size that
// a restore refuses, so no backup is written that no restore applies. The
// collector is the adapter layer: it does not rely on the service check that
// runs after the export.
func TestCollectorReleaseRegistryFileLimits(t *testing.T) {
	t.Parallel()

	perFile := backup.MaxRegistryFileBytes
	large := func(extra ...int64) []int64 {
		return append(slices.Repeat([]int64{perFile}, 8), extra...)
	}

	tests := []struct {
		name    string
		sizes   []int64
		wantErr bool
	}{
		{name: "one byte under the file limit", sizes: []int64{perFile - 1}, wantErr: false},
		{name: "exactly the file limit", sizes: []int64{perFile}, wantErr: false},
		{name: "one byte over the file limit", sizes: []int64{perFile + 1}, wantErr: true},
		{name: "the largest int64", sizes: []int64{math.MaxInt64}, wantErr: true},
		{name: "a large namespace", sizes: large(1), wantErr: false},
		{name: "the largest int64 after a large namespace", sizes: large(math.MaxInt64), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var c blobrefs.Collector

			err := c.Release(blobrefs.ReleaseRow{NamespaceID: nsID, Release: sizedRelease("net", tt.sizes...)})
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("Release = %v, want nil", err)
				}

				return
			}

			if !errors.Is(err, backup.ErrRegistryFilesTooLarge) {
				t.Fatalf("Release = %v, want ErrRegistryFilesTooLarge", err)
			}
		})
	}
}

// TestCollectorReleaseNegativeSize sends a negative size. It is not a size
// that a restore accepts, so the backup refuses it as corrupt data.
func TestCollectorReleaseNegativeSize(t *testing.T) {
	t.Parallel()

	var c blobrefs.Collector

	err := c.Release(blobrefs.ReleaseRow{NamespaceID: nsID, Release: sizedRelease("net", -1)})
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("Release = %v, want ErrCorrupt", err)
	}
}

// TestCollectorReleaseSharedHashAddsOneEntry sends releases that share one
// file. The manifest names the file once.
func TestCollectorReleaseSharedHashAddsOneEntry(t *testing.T) {
	t.Parallel()

	var c blobrefs.Collector

	for i := range 40 {
		row := blobrefs.ReleaseRow{NamespaceID: nsID, Release: sizedRelease(fmt.Sprintf("s%d", i), 1)}
		if err := c.Release(row); err != nil {
			t.Fatalf("Release %d of one shared file = %v, want nil", i, err)
		}
	}

	if got := len(c.RegistryFiles()[nsID]); got != 1 {
		t.Fatalf("manifest entries = %d, want 1", got)
	}
}

// TestCollectorReleaseRefusalLeavesNoEntry checks that a refused release adds
// no manifest entry and no blob reference.
func TestCollectorReleaseRefusalLeavesNoEntry(t *testing.T) {
	t.Parallel()

	var c blobrefs.Collector

	row := blobrefs.ReleaseRow{NamespaceID: nsID, Release: sizedRelease("big", backup.MaxRegistryFileBytes+1)}
	if err := c.Release(row); !errors.Is(err, backup.ErrRegistryFilesTooLarge) {
		t.Fatalf("Release = %v, want ErrRegistryFilesTooLarge", err)
	}

	if got := c.RegistryFiles(); len(got) != 0 {
		t.Fatalf("RegistryFiles = %v, want none", got)
	}

	assertCollected(t, &c, collected{keys: nil, unverified: nil})
}
