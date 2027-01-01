package workspace_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// swapBlobs is a blob.Store whose reads fail or give other bytes on demand.
type swapBlobs struct {
	blob.Store

	fail  error
	other func(io.ReadCloser) io.ReadCloser
	reads int
}

// Get implements blob.Store.
func (s *swapBlobs) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	s.reads++

	if s.fail != nil {
		return nil, s.fail
	}

	r, err := s.Store.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", key, err)
	}

	if s.other == nil {
		return r, nil
	}

	return s.other(r), nil
}

// restoredFixture returns a workspace whose current state is content and whose store
// does not know whether the client encrypted it.
func restoredFixture(t *testing.T, content string) (fixture, *swapBlobs, namespace.Fence) {
	t.Helper()

	blobs := &swapBlobs{Store: openFixtureBlobs(t), fail: nil, other: nil, reads: 0}
	f := newFixtureWithBlobs(t, blobs)

	lockForApply(t, f)

	if err := f.push(t, newState("l1", 1, content), content); err != nil {
		t.Fatalf("push: %v", err)
	}

	f.store.forgetEncryption(f.ws.ID)

	blobs.reads = 0

	return f, blobs, namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}
}

// TestFindClientEncryptionReadsTheContent proves that the content decides the bit, that
// the store keeps the answer, and that a second call reads no content.
func TestFindClientEncryptionReadsTheContent(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		content string
		want    workspace.ClientEncrypted
	}{
		"plain":     {`{"serial":1,"lineage":"l1","outputs":{}}`, workspace.ClientEncryptedNo},
		"encrypted": {`{"serial":1,"lineage":"l1","encrypted_data":"aa"}`, workspace.ClientEncryptedYes},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, blobs, fence := restoredFixture(t, tt.content)

			for range 2 {
				if err := f.svc.FindClientEncryption(t.Context(), f.ws.ID, fence); err != nil {
					t.Fatalf("FindClientEncryption: %v", err)
				}
			}

			if got := currentOf(t, f).ClientEncrypted; got != tt.want || blobs.reads != 1 {
				t.Fatalf("bit = %d after %d reads, want %d after one read", got, blobs.reads, tt.want)
			}
		})
	}
}

// cutReader reads from Reader and closes Closer.
type cutReader struct {
	io.Reader
	io.Closer
}

// errBlobGone is the failure of a read of the content.
var errBlobGone = errors.New("the storage does not answer")

// TestFindClientEncryptionFailsClosed proves that a read that fails, content that is not
// the content of the row, and a stale fence each leave the bit unknown.
func TestFindClientEncryptionFailsClosed(t *testing.T) {
	t.Parallel()

	const encrypted = `{"serial":1,"lineage":"l1","encrypted_data":"aa"}`

	for name, tt := range map[string]struct {
		broken func(*swapBlobs, *namespace.Fence)
		// lasting is true when a later call meets the same error.
		lasting bool
	}{
		"storage error": {func(b *swapBlobs, _ *namespace.Fence) { b.fail = errBlobGone }, false},
		"lost content":  {func(b *swapBlobs, _ *namespace.Fence) { b.fail = blob.ErrNotFound }, true},
		"cut content": {func(b *swapBlobs, _ *namespace.Fence) {
			b.other = func(r io.ReadCloser) io.ReadCloser { return cutReader{io.LimitReader(r, 60), r} }
		}, true},
		"content of another key": {func(b *swapBlobs, _ *namespace.Fence) {
			b.other = func(r io.ReadCloser) io.ReadCloser {
				return cutReader{strings.NewReader(strings.Repeat("x", 4096)), r}
			}
		}, true},
		"read that ends early": {func(b *swapBlobs, _ *namespace.Fence) {
			b.other = func(r io.ReadCloser) io.ReadCloser { return cutReader{iotest.ErrReader(errBlobGone), r} }
		}, false},
		"storage failure after the header": {func(b *swapBlobs, _ *namespace.Fence) {
			b.other = func(r io.ReadCloser) io.ReadCloser {
				return cutReader{io.MultiReader(io.LimitReader(r, 60), iotest.ErrReader(errBlobGone)), r}
			}
		}, false},
		"stale fence": {func(_ *swapBlobs, f *namespace.Fence) { f.FailoverVersion = 99 }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, blobs, fence := restoredFixture(t, encrypted)
			tt.broken(blobs, &fence)

			err := f.svc.FindClientEncryption(t.Context(), f.ws.ID, fence)
			if err == nil || errors.Is(err, workspace.ErrContentUnusable) != tt.lasting {
				t.Fatalf("FindClientEncryption = %v, want an error that lasts %t", err, tt.lasting)
			}

			if got := currentOf(t, f).ClientEncrypted; got.Known() {
				t.Fatalf("bit = %d, want unknown", got)
			}
		})
	}
}

// TestFindClientEncryptionOfACanceledRead proves that cut content after a canceled
// request does not count as damage: the cancel can be the cause.
func TestFindClientEncryptionOfACanceledRead(t *testing.T) {
	t.Parallel()

	f, blobs, fence := restoredFixture(t, `{"serial":1,"lineage":"l1","encrypted_data":"aa"}`)
	ctx, cancel := context.WithCancel(t.Context())

	blobs.other = func(r io.ReadCloser) io.ReadCloser {
		cancel()

		return cutReader{io.LimitReader(r, 60), r}
	}

	err := f.svc.FindClientEncryption(ctx, f.ws.ID, fence)
	if err == nil || errors.Is(err, workspace.ErrContentUnusable) {
		t.Fatalf("FindClientEncryption = %v, want an error that can go away", err)
	}
}

// TestFindClientEncryptionOfNoState proves that a workspace with no state needs no work.
func TestFindClientEncryptionOfNoState(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	fence := namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}

	if err := f.svc.FindClientEncryption(t.Context(), f.ws.ID, fence); err != nil {
		t.Fatalf("FindClientEncryption = %v, want nil", err)
	}
}
