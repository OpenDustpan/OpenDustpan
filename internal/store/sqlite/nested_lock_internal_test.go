package sqlite

import (
	"bytes"
	"context"
	"io"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// writeUnderLock takes the write lock of s, as Close and a swap do.
func writeUnderLock(s *Store) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.stagingPath = ""
}

// nopWriteCloser is a table file of an export that a test does not read.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// TestExportLeavesTheStoreFree proves that an export holds the lock of the
// store only for the snapshot. The target of a backup reads the store before
// each table file, so with a writer that waits for the lock, for example the
// swap of a restore, both would wait with no end.
func TestExportLeavesTheStoreFree(t *testing.T) {
	t.Parallel()

	s := openSwapStore(t)

	_, _, err := s.ExportPortable(t.Context(), func(string) (io.WriteCloser, error) {
		writeUnderLock(s) // It never ends when the export holds the lock.

		return nopWriteCloser{Writer: &bytes.Buffer{}}, s.Ping(t.Context())
	})
	if err != nil {
		t.Errorf("export: %v", err)
	}
}

// TestPutIssuerSettingsWithWaitingWriters proves that a change of the issuer
// settings takes the lock of the store one time. Writers ask for the lock all
// the time, so a second read lock in one call soon waits for a writer that
// waits for the first.
func TestPutIssuerSettingsWithWaitingWriters(t *testing.T) {
	t.Parallel()

	s := openSwapStore(t)
	ns := createAcme(t, s)

	var stop atomic.Bool

	writers := make(chan struct{})

	go func() {
		defer close(writers)

		for !stop.Load() {
			writeUnderLock(s)
		}
	}()

	putIssuerSettings(t.Context(), t, s, ns.Fence())
	stop.Store(true)
	<-writers
}

// putIssuerSettings changes the issuer settings of the namespace of fence 200
// times.
func putIssuerSettings(ctx context.Context, t *testing.T, s *Store, fence namespace.Fence) {
	t.Helper()

	entry := activeMemberEntry()
	entry.Namespace, entry.Action, entry.Object = fence.Namespace, "namespace:manage-issuer", "namespace:acme"

	in := profile.DefaultIssuerSettings(fence.Namespace)
	in.IssuerURL, in.UpdatedAt, in.UpdatedBy = "https://keys.example.com/acme", entry.At, "admin"

	for version := range int64(200) {
		if _, err := s.Issuer().PutIssuerSettings(ctx, in, version, fence, []audit.Entry{entry}); err != nil {
			t.Errorf("put %d: %v", version, err)

			return
		}
	}
}
