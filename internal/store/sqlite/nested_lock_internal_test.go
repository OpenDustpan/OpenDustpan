package sqlite

import (
	"bytes"
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// waitDone fails the test when done does not close in one minute.
func waitDone(t *testing.T, done <-chan struct{}, text string) {
	t.Helper()

	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal(text)
	}
}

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
	done := make(chan struct{})

	go func() {
		defer close(done)

		_, _, err := s.ExportPortable(t.Context(), func(string) (io.WriteCloser, error) {
			writeUnderLock(s) // It waits when the export holds the lock.

			return nopWriteCloser{Writer: &bytes.Buffer{}}, s.Ping(t.Context())
		})
		if err != nil {
			t.Errorf("export: %v", err)
		}
	}()

	waitDone(t, done, "the export holds the lock of the store while it writes the files")
}

// TestPutIssuerSettingsWithWaitingWriters proves that a change of the issuer
// settings takes the lock of the store one time. Writers ask for the lock all
// the time, so a second read lock in one call soon waits for a writer that
// waits for the first.
func TestPutIssuerSettingsWithWaitingWriters(t *testing.T) {
	t.Parallel()

	s := openSwapStore(t)
	ns := createAcme(t, s)
	done := make(chan struct{})

	var stop atomic.Bool

	writers := make(chan struct{})

	go func() {
		defer close(writers)

		for !stop.Load() {
			writeUnderLock(s)
		}
	}()

	go func() {
		defer close(done)

		putIssuerSettings(t.Context(), t, s, ns.Fence())
	}()

	waitDone(t, done, "the change and a writer wait for each other")
	stop.Store(true)
	waitDone(t, writers, "the writers did not end")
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
