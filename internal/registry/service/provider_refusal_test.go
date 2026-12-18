package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

// shortBlobs is a blob store whose reads, while cut is set, end with
// io.ErrUnexpectedEOF after n bytes. It counts the calls of Get.
type shortBlobs struct {
	blob.Store

	n    int64
	cut  *atomic.Bool
	gets *atomic.Int32
}

func (s shortBlobs) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	s.gets.Add(1)

	r, err := s.Store.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("get: %w", err)
	}

	if !s.cut.Load() {
		return r, nil
	}

	return &cutReader{Reader: io.MultiReader(io.LimitReader(r, s.n), eofReader{}), Closer: r}, nil
}

// eofReader fails every read with io.ErrUnexpectedEOF.
type eofReader struct{}

func (eofReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// dlShort returns a download environment whose blob reads go through a
// shortBlobs wrapper that cuts after 3 bytes while the returned flag is set.
func dlShort(t *testing.T) (*dlEnv, *atomic.Bool, *atomic.Int32) {
	t.Helper()

	cut, gets := new(atomic.Bool), new(atomic.Int32)
	e := dlNew(t, func(inner blob.Store) blob.Store {
		return shortBlobs{Store: inner, n: 3, cut: cut, gets: gets}
	})

	return e, cut, gets
}

// openProvider opens the file sum of rel and returns the error. It fails the
// test when a reader comes back with an error.
func openProvider(ctx context.Context, t *testing.T, e *dlEnv, rel registry.Release, sum string) error {
	t.Helper()

	_, body, err := e.svc.OpenFile(ctx, acme, rel.Address.Name, rel.Version, sum)
	if body != nil {
		closeQuietly(body)

		if err != nil {
			t.Fatalf("a reader and an error: %v", err)
		}
	}

	return err
}

// TestProviderFileReadFailure checks that a provider file whose blob read
// fails partway, or whose request is canceled, gives no reader and one failure
// entry in the namespace. It fails when the audit of the read failure is
// removed.
func TestProviderFileReadFailure(t *testing.T) {
	t.Parallel()

	t.Run("short read", func(t *testing.T) {
		t.Parallel()

		e, cut, _ := dlShort(t)
		rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
		cut.Store(true)

		err := openProvider(t.Context(), t, e, rel, hashOf([]byte("archive")))
		requireReadFailure(t, e, rel, err)
	})

	t.Run("canceled request", func(t *testing.T) {
		t.Parallel()

		e := dlNew(t, nil)
		rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		err := openProvider(ctx, t, e, rel, hashOf([]byte("archive")))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled open: %v, want context.Canceled", err)
		}

		requireReadFailure(t, e, rel, err)
	})
}

// requireReadFailure checks err and the one failure entry of a read failure.
func requireReadFailure(t *testing.T, e *dlEnv, rel registry.Release, err error) {
	t.Helper()

	if err == nil || errors.Is(err, service.ErrIntegrity) || errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("read failure: %v, want a read error", err)
	}

	if rows, listErr := e.store.ListUnflagged(t.Context(), rel.Address); listErr != nil || len(rows) != 1 {
		t.Fatalf("after a read failure: %v, %v", rows, listErr)
	}
	entries := namespaceEntries(e.aud)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want one failure entry: %+v", len(entries), entries)
	}

	checkEntry(t, entries[0], identity.ActionRegistryRead, audit.OutcomeFailure, "blob-read-failed")

	if entries[0].Subject != "registry-file-url" || entries[0].Namespace != acme || entries[0].Version != rel.Version {
		t.Fatalf("wrong audit identity or scope: %+v", entries[0])
	}
}

// TestProviderFileBusyAudited checks that a provider download over the spool
// bound opens no blob and writes one denied entry in the installation scope.
// It fails when the slot is taken after the blob is opened, or when the entry
// of the refusal is removed.
func TestProviderFileBusyAudited(t *testing.T) {
	t.Parallel()

	e, _, gets := dlShort(t)
	rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
	sum := hashOf([]byte("archive"))

	held := make([]io.ReadCloser, 0, service.DefaultMaxPluginSpools)
	for range service.DefaultMaxPluginSpools {
		_, body, err := e.svc.OpenFile(t.Context(), acme, rel.Address.Name, rel.Version, sum)
		if err != nil {
			t.Fatal(err)
		}

		held = append(held, body)
	}

	t.Cleanup(func() {
		for _, r := range held {
			closeQuietly(r)
		}
	})

	before := gets.Load()

	if err := openProvider(t.Context(), t, e, rel, sum); !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("open over the bound: %v, want ErrSpoolsBusy", err)
	}

	if got := gets.Load(); got != before {
		t.Fatalf("the refused open called the blob store %d times", got-before)
	}

	denials := spoolDenials(e.aud)
	if len(denials) != 1 {
		t.Fatalf("spool denial entries = %d, want 1: %+v", len(denials), e.aud.serverEntries())
	}

	if d := denials[0]; d.Outcome != audit.OutcomeDenied || d.Namespace != audit.ServerScope ||
		d.Action != string(identity.ActionRegistryRead) {
		t.Fatalf("spool denial entry = %+v", d)
	}
}

// TestProviderFileStoredSizeOverLimit checks that an archive with a stored
// size over the request limit is refused before the blob store is called. It
// fails when the size bound of providerFileLimit is removed.
func TestProviderFileStoredSizeOverLimit(t *testing.T) {
	t.Parallel()

	e, counted := dlCounted(t, testAuthz{deny: nil})
	rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
	dlResize(e, rel, e.svc.RequestBytes()+1)

	before := counted.Calls("Get")

	err := openProvider(t.Context(), t, e, rel, hashOf([]byte("archive")))
	if !errors.Is(err, service.ErrIntegrity) {
		t.Fatalf("open: %v, want ErrIntegrity", err)
	}

	if got := counted.Calls("Get"); got != before {
		t.Fatalf("the blob store was called %d times for a size over the limit", got-before)
	}
}

// dlSetMeta stores data as the checksums file (service.RoleSums) or the
// signature file (service.RoleSignature) of rel, with its SHA-256 in the stored release, and returns
// the sum.
func dlSetMeta(t *testing.T, e *dlEnv, rel registry.Release, role service.FileRole, data []byte) string {
	t.Helper()

	sum := hashOf(data)

	e.store.mu.Lock()
	key := relKey(rel.Address, rel.Version)
	stored := e.store.releases[key]

	if role == service.RoleSignature {
		stored.SignatureSHA256 = sum
	} else {
		stored.SumsSHA256 = sum
	}

	e.store.releases[key] = stored
	e.store.mu.Unlock()

	dlPutBlob(t, e, acme, sum, data)

	return sum
}

// TestProviderFileMetaOverLimit checks that a checksums file or a signature
// file one byte over its publish limit, with the matching stored SHA-256, is
// refused, and that one at the limit is served. It fails when the length
// bound of verifiedSpool is removed, or when the limit of either role grows.
func TestProviderFileMetaOverLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		role  service.FileRole
		limit int
	}{
		{"checksums", service.RoleSums, 64 << 10},
		{"signature", service.RoleSignature, 64 << 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := dlNew(t, nil)
			rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))

			atLimit := dlSetMeta(t, e, rel, tc.role, bytes.Repeat([]byte("a"), tc.limit))
			if err := openProvider(t.Context(), t, e, rel, atLimit); err != nil {
				t.Fatalf("open at the limit: %v", err)
			}

			over := dlSetMeta(t, e, rel, tc.role, bytes.Repeat([]byte("a"), tc.limit+1))
			if err := openProvider(t.Context(), t, e, rel, over); !errors.Is(err, service.ErrIntegrity) {
				t.Fatalf("open over the limit: %v, want ErrIntegrity", err)
			}
		})
	}
}

// TestProviderFileRefusalFreesSlot checks that each refused open frees its
// slot of the spool gate: after more refusals than slots, a good open
// succeeds. It fails when a release of a refusal path is removed.
func TestProviderFileRefusalFreesSlot(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		refuse func(t *testing.T, e *dlEnv, cut *atomic.Bool, rel registry.Release) error
	}{
		{
			name: "read failure",
			refuse: func(t *testing.T, e *dlEnv, cut *atomic.Bool, rel registry.Release) error {
				t.Helper()
				cut.Store(true)
				defer cut.Store(false)

				return openProvider(t.Context(), t, e, rel, hashOf([]byte("archive")))
			},
		},
		{
			name: "integrity",
			refuse: func(t *testing.T, e *dlEnv, _ *atomic.Bool, rel registry.Release) error {
				t.Helper()

				err := openProvider(t.Context(), t, e, rel, rel.SumsSHA256)
				// The flag refuses the next open before the spool, so the test
				// clears it to take a slot again on each refusal.
				e.store.clearFlags()

				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e, cut, _ := dlShort(t)
			rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
			// The checksums blob holds other bytes than its stored SHA-256.
			dlPutBlob(t, e, acme, rel.SumsSHA256, []byte("Xums"))

			for i := range service.DefaultMaxPluginSpools + 1 {
				err := tc.refuse(t, e, cut, rel)
				if err == nil || errors.Is(err, registry.ErrSpoolsBusy) {
					t.Fatalf("refusal %d: %v", i, err)
				}
			}

			readProviderFile(t, e, rel, "archive")
		})
	}
}
