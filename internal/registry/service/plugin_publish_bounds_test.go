package service_test

import (
	"archive/tar"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/registry"
)

// gzipTrailerBytes is the size of the gzip trailer: the CRC-32 and the size.
const gzipTrailerBytes = 8

// TestCheckPluginArchive_RefusesBadGzipTrailer checks the trailer check of
// checkPluginArchive alone: a valid tar archive in a gzip stream whose CRC-32
// is wrong. The tar walk reads every entry with no error, so only the read of
// the rest of the stream finds the damage. It fails when that read is removed.
func TestCheckPluginArchive_RefusesBadGzipTrailer(t *testing.T) {
	t.Parallel()

	name := "pulumi-resource-" + pubName + ".tar.gz"
	data := pubPlugin(t, "plugin bytes")

	if err := service.PluginArchiveCheck(name, data); err != nil {
		t.Fatalf("a whole archive = %v, want nil", err)
	}

	damaged := append([]byte(nil), data...)
	damaged[len(damaged)-gzipTrailerBytes] ^= 0xff

	err := service.PluginArchiveCheck(name, damaged)
	if err == nil || !errors.Is(err, registry.ErrBadArchive) ||
		!strings.Contains(err.Error(), "not a complete gzip stream") {
		t.Fatalf("an archive with a bad trailer = %v, want ErrBadArchive for a gzip stream that is not complete", err)
	}
}

// TestCheckPluginArchive_RefusesFileOverBound checks the per-file bound of
// readPluginEntry alone: one entry of 17 MiB, in an archive that is below the
// ratio bound and the total bound, so no other bound refuses it. It fails when
// the per-file bound is removed.
func TestCheckPluginArchive_RefusesFileOverBound(t *testing.T) {
	t.Parallel()

	name := "pulumi-resource-" + pubName + ".tar.gz"
	data := pubTarGz(t, pubTarEntry{
		name: "pulumi-resource-" + pubName, body: pubOverFileBound(), typ: tar.TypeReg, link: "",
	})

	err := service.PluginArchiveCheck(name, data)
	if err == nil || !errors.Is(err, registry.ErrBadArchive) || !strings.Contains(err.Error(), "is over") {
		t.Fatalf("an entry over the bound = %v, want ErrBadArchive for the bound of one file", err)
	}
}

// TestStreamBoundCheck_RefusesAUsedBound checks the bound of the tar stream
// alone. The tar walk fails on a cut stream too, so only a direct call proves
// the check. It fails when the check is removed.
func TestStreamBoundCheck_RefusesAUsedBound(t *testing.T) {
	t.Parallel()

	name := "pulumi-resource-" + pubName + ".tar.gz"

	for _, n := range []int64{0, -1} {
		if err := service.StreamBoundCheck(name, n); !errors.Is(err, registry.ErrBadArchive) {
			t.Fatalf("a stream with %d bytes left = %v, want ErrBadArchive", n, err)
		}
	}

	if err := service.StreamBoundCheck(name, 1); err != nil {
		t.Fatalf("a stream with 1 byte left = %v, want nil", err)
	}
}

// TestStreamPluginArchive_RefusesNilSpool checks the spool check of
// StreamPluginArchive alone: checkedSpool never returns a nil spool with no
// error, so only a direct call reaches the check. It fails when the check is
// removed.
func TestStreamPluginArchive_RefusesNilSpool(t *testing.T) {
	t.Parallel()

	if err := service.RequireNilSpool(); err == nil {
		t.Fatal("a nil spool = nil error, want a refusal")
	}
}
