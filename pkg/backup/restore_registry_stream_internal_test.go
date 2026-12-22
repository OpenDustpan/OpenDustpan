package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"runtime"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
)

const streamFile = 256 << 10

// zeroBlobs serves files of one repeated byte without a buffer of their size,
// and drops what a restore writes.
type zeroBlobs struct {
	*mapStore

	files  map[blob.Key]byte
	reads  map[blob.Key]int
	second map[blob.Key]byte // the byte that a file holds from its second read on
}

func (s *zeroBlobs) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	b, ok := s.files[key]
	if !ok {
		return s.mapStore.Get(ctx, key)
	}
	s.reads[key]++
	if other, changed := s.second[key]; changed && s.reads[key] > 1 {
		b = other
	}
	return io.NopCloser(io.LimitReader(repeated(b), streamFile)), nil
}

type repeated byte

func (r repeated) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(r)
	}
	return len(p), nil
}

type dropBlobs struct{ *mapStore }

func (s dropBlobs) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	if _, err := io.Copy(io.Discard, r); err != nil {
		return err
	}
	return s.mapStore.Put(ctx, key, bytes.NewReader(nil))
}

func streamSetup(t *testing.T, n int) (liveBlobSetup, *zeroBlobs, Manifest) {
	t.Helper()
	u := newLiveBlobSetup(true)
	z := &zeroBlobs{mapStore: u.target, files: map[blob.Key]byte{}, reads: map[blob.Key]int{}, second: map[blob.Key]byte{}}
	var m Manifest
	section := RegistryFileSection{Version: RegistryFileSectionVersion}
	for i := range n {
		hash := fileSHA(bytes.Repeat([]byte{byte(i + 1)}, streamFile))
		key, err := RegistryFileBlobKey("ns-a", hash)
		if err != nil {
			t.Fatal(err)
		}
		z.files[blob.Key("blobs/"+key)] = byte(i + 1)
		section.Files = append(section.Files, RegistryFileEntry{SHA256: hash, Size: streamFile, Release: "p", Version: "1.0.0"})
	}
	m.RegistryFiles = map[string]RegistryFileSection{"ns-a": section}
	u.svc.target, u.svc.blobs = z, dropBlobs{u.blobs}
	return u, z, m
}

// A namespace above the old total restores.
func TestRegistryRestoreAboveTotal(t *testing.T) {
	u, _, m := streamSetup(t, int(MaxRegistryFilesTotalBytes/streamFile)+2)
	if err := u.svc.restoreRegistryFiles(t.Context(), noFence(), keyInput(), m); err != nil {
		t.Fatal(err)
	}
}

// The memory does not grow with the size of the namespace.
func TestRegistryRestoreMemoryBound(t *testing.T) {
	used := func(n int) uint64 {
		u, _, m := streamSetup(t, n)
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		if err := u.svc.restoreRegistryFiles(t.Context(), noFence(), keyInput(), m); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&b)
		return b.TotalAlloc - a.TotalAlloc
	}
	few, many := used(2), used(8)
	t.Logf("2 files: %d bytes, 8 files: %d bytes", few, many)
	if many > few+6*streamFile/2 {
		t.Fatalf("8 files allocate %d bytes and 2 files %d: the memory grows with the namespace", many, few)
	}
}

// A file that changed after the check ends the restore and leaves no file.
func TestRegistryRestoreFileChangedBetweenReads(t *testing.T) {
	u, z, m := streamSetup(t, 3)
	for k, b := range z.files {
		if b == 3 {
			z.second[k] = 99
		}
	}
	err := u.svc.restoreRegistryFiles(t.Context(), noFence(), keyInput(), m)
	if !errors.Is(err, ErrCorrupt) || len(u.blobs.objects) != 0 {
		t.Fatalf("restore = %v with %d files left, want ErrCorrupt and none", err, len(u.blobs.objects))
	}
}
