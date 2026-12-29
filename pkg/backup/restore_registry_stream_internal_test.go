package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
)

// streamFile is the size of each file of a streamSetup.
const streamFile = 256 << 10

// patternBlobs serves files of one repeated byte with no buffer of their size.
type patternBlobs struct {
	*mapStore

	files map[blob.Key]byte
	reads map[blob.Key]int
	// second holds the byte that a file has from its second read on.
	second map[blob.Key]byte
}

func (s *patternBlobs) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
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

// repeated is an endless reader of one byte.
type repeated byte

func (r repeated) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(r)
	}

	return len(p), nil
}

// dropBlobs is a live store that reads each object to its end and keeps only
// its key.
type dropBlobs struct {
	*mapStore
}

func (s dropBlobs) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	if _, err := io.Copy(io.Discard, r); err != nil {
		return fmt.Errorf("read the object: %w", err)
	}

	return s.mapStore.Put(ctx, key, bytes.NewReader(nil))
}

// streamSetup returns a restore of n files of one namespace, its backup and its
// manifest.
func streamSetup(t *testing.T, n int) (liveBlobSetup, *patternBlobs, Manifest) {
	t.Helper()

	u := newLiveBlobSetup(true)
	z := &patternBlobs{
		mapStore: u.target, files: map[blob.Key]byte{}, reads: map[blob.Key]int{}, second: map[blob.Key]byte{},
	}
	section := RegistryFileSection{Version: RegistryFileSectionVersion, Files: nil}

	for i := range n {
		b := byte(i + 1)
		entry := RegistryFileEntry{
			SHA256: fileSHA(bytes.Repeat([]byte{b}, streamFile)), Size: streamFile, Release: "p", Version: "1.0.0",
		}

		file, err := newRegistryRestoreFile("ns-a", entry)
		if err != nil {
			t.Fatal(err)
		}

		z.files[file.source] = b
		section.Files = append(section.Files, entry)
	}

	var m Manifest

	m.RegistryFiles = map[string]RegistryFileSection{"ns-a": section}
	u.svc.target, u.svc.blobs = z, dropBlobs{u.blobs}

	return u, z, m
}

// TestRegistryRestoreMemoryBound proves that a restore holds no file in memory:
// the bytes that it allocates for 16 files are less than the size of one file.
func TestRegistryRestoreMemoryBound(t *testing.T) {
	// The measurement reads the allocations of the whole process. t.Setenv
	// forbids t.Parallel, so the test runs alone.
	t.Setenv("DUSTPAN_TEST_ALLOC", "1")

	u, _, m := streamSetup(t, 16)

	var before, after runtime.MemStats

	runtime.ReadMemStats(&before)

	checked := checkedManifest{Manifest: m}
	if err := u.svc.restoreRegistryFiles(t.Context(), registryTry(1), keyInput(), checked); err != nil {
		t.Fatalf("restore = %v", err)
	}

	runtime.ReadMemStats(&after)

	if len(u.blobs.objects) != 16 {
		t.Fatalf("the restore wrote %d files, want 16", len(u.blobs.objects))
	}

	if used := after.TotalAlloc - before.TotalAlloc; used >= streamFile {
		t.Fatalf("the restore of 16 files allocated %d bytes, want less than the %d of one file", used, streamFile)
	}
}

// TestRegistryRestoreFileChangedBetweenReads proves that a file that changes
// after the first pass ends the restore and leaves no file, also the files that
// the second pass wrote before it.
func TestRegistryRestoreFileChangedBetweenReads(t *testing.T) {
	t.Parallel()

	u, z, m := streamSetup(t, 3)

	for key, b := range z.files {
		if b == 3 {
			z.second[key] = 99
		}
	}

	err := u.svc.restoreRegistryFiles(t.Context(), registryTry(1), keyInput(), checkedManifest{Manifest: m})
	if err == nil || !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "does not match its SHA-256") {
		t.Fatalf("restore = %v, want ErrCorrupt that names the content key", err)
	}

	if len(u.blobs.puts) != 2 || len(u.blobs.objects) != 0 {
		t.Fatalf("the restore wrote %v and left %v, want 2 writes and no file", u.blobs.puts, u.blobs.objects)
	}
}

// TestRegistryRestoreFirstPassWritesNothing sends a bad backup or a bad live
// file. The bad file is the last one of the last namespace, and the restore
// ends before the first write.
func TestRegistryRestoreFirstPassWritesNothing(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(u liveBlobSetup, m Manifest, keys registryKeys)
		want   error
		text   string
	}{
		{
			name: "a missing file",
			change: func(u liveBlobSetup, _ Manifest, keys registryKeys) {
				delete(u.target.objects, "blobs/"+keys.last)
			},
			want: blob.ErrNotFound, text: "",
		},
		{
			name: "a file with other bytes of the same size",
			change: func(u liveBlobSetup, _ Manifest, keys registryKeys) {
				u.target.objects["blobs/"+keys.last] = []byte("SECOND")
			},
			want: ErrCorrupt, text: "run opendustpan backup again",
		},
		{
			name: "a live key with other bytes",
			change: func(u liveBlobSetup, _ Manifest, keys registryKeys) {
				u.blobs.objects[keys.last] = []byte("SECOND")
			},
			want: ErrCorrupt, text: "The file of the backup is good",
		},
		{
			name: "a size shorter than the file",
			change: func(_ liveBlobSetup, m Manifest, _ registryKeys) {
				m.RegistryFiles["ns-b"].Files[0].Size--
			},
			want: ErrCorrupt, text: "more bytes",
		},
		{
			name: "a size longer than the file",
			change: func(_ liveBlobSetup, m Manifest, _ registryKeys) {
				m.RegistryFiles["ns-b"].Files[0].Size++
			},
			want: ErrCorrupt, text: "has 6 bytes and the manifest says 7",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u, manifest, keys := registryRollbackSetup(t)
			tc.change(u, manifest, keys)

			err := u.svc.restoreRegistryFiles(
				t.Context(),
				registryTry(1),
				keyInput(),
				checkedManifest{Manifest: manifest},
			)
			if err == nil || !matchesRegistryError(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("restore = %v, want %v with the text %q", err, tc.want, tc.text)
			}

			if len(u.blobs.puts) != 0 {
				t.Fatalf("the restore wrote %v, want no write", u.blobs.puts)
			}
		})
	}
}

// matchesRegistryError reports whether err wraps want. A missing file of the
// backup is a *MissingObjectError.
func matchesRegistryError(err, want error) bool {
	if errors.Is(want, blob.ErrNotFound) {
		missing, ok := errors.AsType[*MissingObjectError](err)

		return ok && missing != nil
	}

	return errors.Is(err, want)
}

// TestRegistryRestoreRefusesHostileSections sends a hostile manifest. The
// restore refuses it before it reads or writes one file.
func TestRegistryRestoreRefusesHostileSections(t *testing.T) {
	t.Parallel()

	good := RegistryFileEntry{SHA256: strings.Repeat("a", 64), Size: 1, Release: "p", Version: "1.0.0"}
	with := func(hash string, size int64) []RegistryFileEntry {
		return []RegistryFileEntry{{SHA256: hash, Size: size, Release: "p", Version: "1.0.0"}}
	}

	tests := []struct {
		name  string
		ns    string
		files []RegistryFileEntry
	}{
		{name: "a path as the namespace", ns: "ns-a/../ns-b", files: nil},
		{name: "an empty namespace", ns: "", files: nil},
		{name: "a path as the hash", ns: "ns-a", files: with("../escape", 1)},
		{name: "an uppercase hash", ns: "ns-a", files: with(strings.Repeat("A", 64), 1)},
		{name: "a negative size", ns: "ns-a", files: with(good.SHA256, -1)},
		{name: "a size above the limit of one file", ns: "ns-a", files: with(good.SHA256, MaxRegistryFileBytes+1)},
		{name: "one file two times", ns: "ns-a", files: []RegistryFileEntry{good, good}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u := newLiveBlobSetup(true)
			target := &getCounter{mapStore: u.target, gets: 0}
			u.svc.target = target

			var manifest Manifest

			manifest.RegistryFiles = map[string]RegistryFileSection{
				tc.ns: {Version: RegistryFileSectionVersion, Files: tc.files},
			}

			err := u.svc.restoreRegistryFiles(
				t.Context(),
				registryTry(1),
				keyInput(),
				checkedManifest{Manifest: manifest},
			)
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("restore = %v, want ErrCorrupt", err)
			}

			if target.gets != 0 || len(u.blobs.puts) != 0 {
				t.Fatalf("the restore made %d reads and the writes %v, want none", target.gets, u.blobs.puts)
			}
		})
	}
}

// getCounter counts the reads of a store.
type getCounter struct {
	*mapStore

	gets int
}

func (s *getCounter) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	s.gets++

	return s.mapStore.Get(ctx, key)
}

// TestRegistryRestoreKeepsAKeyOfAnotherTry writes a live key between the two
// passes, as an earlier holder can. The restore does not write that key, and it
// does not remove it when a later file fails.
func TestRegistryRestoreKeepsAKeyOfAnotherTry(t *testing.T) {
	t.Parallel()

	u, manifest, keys := registryRollbackSetup(t)
	u.svc.blobs = &failingRegistryBlobs{mapStore: u.blobs, failKey: keys.last}
	u.live.onFence = func() { u.blobs.objects[keys.first] = []byte("first") }

	err := u.svc.restoreRegistryFiles(
		t.Context(),
		registryTry(durable.DefaultMaxAttempts),
		keyInput(),
		checkedManifest{Manifest: manifest},
	)
	if !errors.Is(err, errRegistryWrite) {
		t.Fatalf("restore = %v, want the write error", err)
	}

	if u.blobs.puts[keys.first] != 0 || string(u.blobs.objects[keys.first]) != "first" {
		t.Fatalf("writes = %v, files = %v, want the key of the other try as it was", u.blobs.puts, u.blobs.objects)
	}
}

// TestRegistryRestoreLostClaimWritesNothing proves that a holder that lost its
// claim writes no registry file.
func TestRegistryRestoreLostClaimWritesNothing(t *testing.T) {
	t.Parallel()

	u, manifest, _ := registryRollbackSetup(t)
	u.live.fenceErr = durable.ErrClaimLost

	err := u.svc.restoreRegistryFiles(t.Context(), registryTry(1), keyInput(), checkedManifest{Manifest: manifest})
	if !errors.Is(err, durable.ErrClaimLost) || len(u.blobs.puts) != 0 {
		t.Fatalf("restore = %v with the writes %v, want ErrClaimLost and no write", err, u.blobs.puts)
	}
}

// shortBlobs is a live store that breaks its contract: it stores the first byte
// of an object and reports success.
type shortBlobs struct {
	*mapStore
}

func (s shortBlobs) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	return s.mapStore.Put(ctx, key, io.LimitReader(r, 1))
}

// TestRegistryRestoreRefusesAShortWrite proves that the restore removes a file
// that the live store did not read to its end.
func TestRegistryRestoreRefusesAShortWrite(t *testing.T) {
	t.Parallel()

	u, manifest, keys := registryRollbackSetup(t)
	u.svc.blobs = shortBlobs{u.blobs}

	err := u.svc.restoreRegistryFiles(t.Context(), registryTry(1), keyInput(), checkedManifest{Manifest: manifest})
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("restore = %v, want ErrCorrupt", err)
	}

	if len(u.blobs.objects) != 1 || string(u.blobs.objects[keys.kept]) != "existing" {
		t.Fatalf("files after the restore = %v, want only the file from before", u.blobs.objects)
	}
}

// endless is an endless object that counts the bytes that it gave.
type endless struct {
	read int64
}

func (r *endless) Read(p []byte) (int, error) {
	r.read += int64(len(p))

	return len(p), nil
}

// TestRegistryFileReaderBoundsTheRead sends an endless object straight to the
// reader. It stops one byte after the size, and it stays failed.
func TestRegistryFileReaderBoundsTheRead(t *testing.T) {
	t.Parallel()

	const size = 1024

	source := &endless{read: 0}
	entry := RegistryFileEntry{SHA256: strings.Repeat("a", 64), Size: size, Release: "p", Version: "1.0.0"}
	reader := newRegistryFileReader(source, entry)

	if _, err := io.Copy(io.Discard, reader); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("read of an endless object = %v, want ErrCorrupt", err)
	}

	if source.read != size+1 {
		t.Fatalf("the reader took %d bytes, want %d", source.read, size+1)
	}

	if n, err := reader.Read(make([]byte, 1)); n != 0 || !errors.Is(err, ErrCorrupt) {
		t.Fatalf("read after the failure = %d, %v, want 0 and ErrCorrupt", n, err)
	}
}
