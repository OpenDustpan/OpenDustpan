package backup

import (
	"context"
	"errors"
	"io"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
)

var errRegistryWrite = errors.New("registry write unavailable")

type failingRegistryBlobs struct {
	*mapStore

	failKey string
}

func (s *failingRegistryBlobs) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	if key.String() == s.failKey {
		return errRegistryWrite
	}
	return s.mapStore.Put(ctx, key, r)
}

type registryKeys struct {
	kept  string
	first string
	last  string
}

// registryTry returns the context of attempt number n of the copy step. Each
// attempt before it failed.
func registryTry(n int) durable.StepContext {
	var op durable.Operation

	op.Attempt, op.Failures = n, n-1

	return durable.StepContext{Operation: op, Fence: noFence()}
}

func registryRollbackSetup(t *testing.T) (liveBlobSetup, Manifest, registryKeys) {
	t.Helper()
	u := newLiveBlobSetup(true)
	var manifest Manifest
	manifest.RegistryFiles = make(map[string]RegistryFileSection)
	add := func(ns, content string) string {
		data := []byte(content)
		hash := fileSHA(data)
		key, err := RegistryFileBlobKey(ns, hash)
		if err != nil {
			t.Fatal(err)
		}
		u.target.objects["blobs/"+key] = data
		section := manifest.RegistryFiles[ns]
		section.Version = RegistryFileSectionVersion
		section.Files = append(
			section.Files,
			RegistryFileEntry{SHA256: hash, Size: int64(len(data)), Release: "provider", Version: "1.0.0"},
		)
		manifest.RegistryFiles[ns] = section
		return key
	}
	kept := add("ns-a", "existing")
	u.blobs.objects[kept] = []byte("existing")
	first := add("ns-a", "first")
	last := add("ns-b", "second")
	return u, manifest, registryKeys{kept: kept, first: first, last: last}
}

func TestRegistryRollbackAcrossNamespaces(t *testing.T) {
	t.Parallel()
	u, manifest, keys := registryRollbackSetup(t)
	u.svc.blobs = &failingRegistryBlobs{mapStore: u.blobs, failKey: keys.last}
	err := u.svc.restoreRegistryFiles(
		t.Context(),
		registryTry(durable.DefaultMaxAttempts),
		keyInput(),
		checkedManifest{Manifest: manifest},
	)
	if !errors.Is(err, errRegistryWrite) {
		t.Fatalf("write failure = %v", err)
	}
	if len(u.blobs.objects) != 1 || string(u.blobs.objects[keys.kept]) != "existing" {
		t.Fatalf("after rollback = %v, want only existing file", u.blobs.objects)
	}
	u.svc.blobs = u.blobs
	checked := checkedManifest{Manifest: manifest}
	if retryErr := u.svc.restoreRegistryFiles(t.Context(), registryTry(1), keyInput(), checked); retryErr != nil {
		t.Fatal(retryErr)
	}
	if u.blobs.puts[keys.first] != 2 || u.blobs.puts[keys.last] != 1 || u.blobs.puts[keys.kept] != 0 {
		t.Fatalf("writes after retry = %v", u.blobs.puts)
	}
}

func TestRegistryRollbackAfterMissingSource(t *testing.T) {
	t.Parallel()
	u, manifest, keys := registryRollbackSetup(t)
	delete(u.target.objects, "blobs/"+keys.last)
	err := u.svc.restoreRegistryFiles(
		t.Context(),
		registryTry(durable.DefaultMaxAttempts),
		keyInput(),
		checkedManifest{Manifest: manifest},
	)
	if err == nil || len(u.blobs.objects) != 1 || string(u.blobs.objects[keys.kept]) != "existing" {
		t.Fatalf("after missing source = %v, %v", u.blobs.objects, err)
	}
}

func TestRegistryRollbackChecksFence(t *testing.T) {
	t.Parallel()
	u, manifest, keys := registryRollbackSetup(t)
	u.svc.blobs = &failingRegistryBlobs{mapStore: u.blobs, failKey: keys.last}

	checks := 0
	u.live.onFence = func() {
		checks++
		if checks > 2 {
			u.live.fenceErr = durable.ErrClaimLost
		}
	}
	err := u.svc.restoreRegistryFiles(
		t.Context(),
		registryTry(durable.DefaultMaxAttempts),
		keyInput(),
		checkedManifest{Manifest: manifest},
	)
	if !errors.Is(err, errRegistryWrite) || !errors.Is(err, durable.ErrClaimLost) ||
		string(u.blobs.objects[keys.first]) != "first" {
		t.Fatalf("lost fence = %v, %v", u.blobs.objects, err)
	}
}
