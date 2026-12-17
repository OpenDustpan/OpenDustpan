package service_test

import (
	"errors"
	"io"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

func TestProviderFileIntegrity(t *testing.T) {
	t.Parallel()
	for _, content := range []string{"archive", "sums", "sig"} {
		t.Run(content, func(t *testing.T) {
			t.Parallel()
			e := dlNew(t, nil)
			rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
			sum := hashOf([]byte(content))
			if content != "archive" {
				dlPutBlob(t, e, acme, sum, []byte(content))
			}
			requireListedProvider(t, e, rel)
			readProviderFile(t, e, rel, content)
			dlDropBlob(t, e, acme, sum)
			dlPutBlob(t, e, acme, sum, []byte("X"+content[1:]))
			for range 2 {
				requireDamagedFile(t, e, rel, sum)
			}
			requireExcludedProvider(t, e, rel)
			entries := namespaceEntries(e.aud)
			if len(entries) != 1 {
				t.Fatalf("got %d entries, want one rate-limited denial", len(entries))
			}
			checkEntry(t, entries[0], identity.ActionRegistryRead, audit.OutcomeDenied,
				"stored provider file fails its checksum")
			if entries[0].Subject != "registry-file-url" || entries[0].Namespace != acme ||
				entries[0].Version != rel.Version {
				t.Fatalf("wrong audit identity or scope: %+v", entries[0])
			}
		})
	}
}

func requireListedProvider(t *testing.T, e *dlEnv, rel registry.Release) {
	t.Helper()
	var key registry.KeyRecord
	key.Key.Fingerprint = rel.KeyFingerprint
	e.store.keys[acme] = []registry.KeyRecord{key}
	if rows, err := e.svc.MirrorIndex(t.Context(), acme, rel.Address.Name); err != nil || len(rows) != 1 {
		t.Fatalf("before damage: %v, %v", rows, err)
	}
}

func requireExcludedProvider(t *testing.T, e *dlEnv, rel registry.Release) {
	t.Helper()
	rows, err := e.svc.ServableReleases(t.Context(), acme, rel.Address.Name)
	if !errors.Is(err, registry.ErrNotFound) || len(rows) != 0 {
		t.Fatalf("provider index: %v, %v", rows, err)
	}
	rows, err = e.svc.MirrorIndex(t.Context(), acme, rel.Address.Name)
	if !errors.Is(err, registry.ErrNotFound) || len(rows) != 0 {
		t.Fatalf("mirror index: %v, %v", rows, err)
	}
}

func readProviderFile(t *testing.T, e *dlEnv, rel registry.Release, want string) {
	t.Helper()
	_, body, err := e.svc.OpenFile(t.Context(), acme, rel.Address.Name, rel.Version, hashOf([]byte(want)))
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(body)
	got, err := io.ReadAll(body)
	if err != nil || string(got) != want {
		t.Fatalf("read %q: got %q, %v", want, got, err)
	}
}

func TestProviderFileSize(t *testing.T) {
	t.Parallel()
	e := dlNew(t, nil)
	rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
	for _, size := range []int64{0, 6, 8} {
		dlResize(e, rel, size)
		_, body, err := e.svc.OpenFile(t.Context(), acme, rel.Address.Name, rel.Version, hashOf([]byte("archive")))
		if body != nil {
			closeQuietly(body)
			t.Fatalf("opened archive with stored size %d", size)
		}
		if !errors.Is(err, service.ErrIntegrity) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
}

func TestProviderFileCapacity(t *testing.T) {
	t.Parallel()
	e := dlNew(t, nil)
	rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
	open := func() (io.ReadCloser, error) {
		_, body, err := e.svc.OpenFile(t.Context(), acme, rel.Address.Name, rel.Version, hashOf([]byte("archive")))
		return body, err
	}
	held := make([]io.ReadCloser, 0, service.DefaultMaxPluginSpools)
	for range service.DefaultMaxPluginSpools {
		body, err := open()
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, body)
	}
	body, err := open()
	for _, r := range held {
		closeQuietly(r)
	}
	if body != nil {
		closeQuietly(body)
		t.Fatal("unbounded provider downloads")
	}
	if !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("full: %v", err)
	}
	readProviderFile(t, e, rel, "archive")
}

func requireDamagedFile(t *testing.T, e *dlEnv, rel registry.Release, sum string) {
	t.Helper()

	_, body, err := e.svc.OpenFile(t.Context(), acme, rel.Address.Name, rel.Version, sum)
	if body != nil {
		closeQuietly(body)
		t.Fatal("returned a reader for a damaged file")
	}
	if !errors.Is(err, service.ErrIntegrity) {
		t.Fatalf("open damaged file: %v", err)
	}
}
