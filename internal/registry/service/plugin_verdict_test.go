package service_test

import (
	"bytes"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/registry"
)

// dlCorrupt replaces the stored blob of rel in the raw blob store with data.
// The blob store port has no fault that changes bytes, so the test deletes the
// content key and puts the other bytes under it, as a damaged disk would.
func dlCorrupt(t *testing.T, e *dlEnv, rel registry.Release, data []byte) {
	t.Helper()

	sum := rel.Archives[0].SHA256

	dlDropBlob(t, e, rel.Address.Namespace, sum)
	dlPutBlob(t, e, rel.Address.Namespace, sum, data)
}

// dlResize changes the stored size of the archive of rel in the release store.
func dlResize(e *dlEnv, rel registry.Release, size int64) {
	e.store.mu.Lock()
	defer e.store.mu.Unlock()

	key := relKey(rel.Address, rel.Version)
	stored := e.store.releases[key]
	stored.Archives = append([]registry.Archive(nil), stored.Archives...)
	stored.Archives[0].Size = size
	e.store.releases[key] = stored
}

// TestPluginDownload_CorruptBlobRefused checks that a stored archive whose blob
// fails its checksum gives ErrIntegrity and no byte, and one denied entry.
func TestPluginDownload_CorruptBlobRefused(t *testing.T) {
	t.Parallel()

	good := []byte("plugin archive bytes of aws-extra")

	flipped := append([]byte(nil), good...)
	flipped[0] ^= 0xff

	tests := []struct {
		name  string
		guard string
		// stored is the bytes that replace the blob, or nil to keep it.
		stored []byte
		// size is the stored size of the archive, or 0 to keep it.
		size int64
	}{
		{name: "one flipped byte, same size", guard: "digest check", stored: flipped, size: 0},
		{name: "a truncated blob", guard: "digest check", stored: good[:len(good)-1], size: 0},
		{
			name: "a blob with extra bytes", guard: "digest check",
			stored: append(append([]byte(nil), good...), 'x'), size: 0,
		},
		{name: "an empty blob", guard: "digest check", stored: []byte{}, size: 0},
		{
			name: "a stored size above the blob size, digest right", guard: "size check",
			stored: nil, size: int64(len(good)) + 1,
		},
		{
			name: "a stored size below the blob size, digest right", guard: "size check",
			stored: nil, size: int64(len(good)) - 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name+" (guard: "+tt.guard+")", func(t *testing.T) {
			t.Parallel()

			checkCorruptRefused(t, good, tt.stored, tt.size)
		})
	}

	t.Run("an intact blob passes the same checks", func(t *testing.T) {
		t.Parallel()

		e := dlNew(t, nil)
		dlSeed(t, e, registry.KindPlugin, good)

		got, err := dlOpen(t, e, dlRequest(acme))
		if err != nil {
			t.Fatalf("open = %v", err)
		}

		if body := dlReadAll(t, got); !bytes.Equal(body, good) {
			t.Fatalf("body = %q", body)
		}
	})
}

// checkCorruptRefused seeds good, replaces its blob with stored when stored is
// not nil, sets its stored size to size when size is not 0, and checks that
// the download is refused with ErrIntegrity, no byte and one denied entry.
func checkCorruptRefused(t *testing.T, good, stored []byte, size int64) {
	t.Helper()

	e := dlNew(t, nil)
	rel := dlSeed(t, e, registry.KindPlugin, good)

	if stored != nil {
		dlCorrupt(t, e, rel, stored)
	}

	if size != 0 {
		dlResize(e, rel, size)
	}

	got, err := dlOpen(t, e, dlRequest(acme))

	// No byte reaches the caller: the refusal returns no archive to read.
	dlNoBytes(t, got)

	if !errors.Is(err, service.ErrIntegrity) {
		t.Fatalf("open = %v, want ErrIntegrity", err)
	}

	en := dlOnlyEntry(t, e)
	dlCheckDenied(t, en, "stored archive fails its checksum", hashOf(stored), string(stored))

	if dlChange(en, "registry.plugin") != dlName || dlChange(en, "registry.platform") != dlPlatform ||
		dlChange(en, "registry.archiveSha256") != rel.Archives[0].SHA256 {
		t.Fatalf("entry changes = %+v", en.Changes)
	}
}
