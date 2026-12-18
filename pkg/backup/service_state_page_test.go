package backup_test

import (
	"context"
	"crypto/md5" //nolint:gosec // The test computes the MD5 values the manifest records.
	"fmt"
	"io"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
)

// pagedOpener is a streamOpener that records its pages. It
// records the size of each page that the backup prepares, and the number of
// opens that did not go through a page.
type pagedOpener struct {
	*streamOpener

	mu     sync.Mutex
	pages  []int
	direct int
}

func (o *pagedOpener) OpenStateBlob(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	o.mu.Lock()
	o.direct++
	o.mu.Unlock()

	return o.streamOpener.OpenStateBlob(ctx, key)
}

//nolint:ireturn // The method implements the port, which returns the opener as an interface.
func (o *pagedOpener) PrepareStateBlobs(_ context.Context, keys []blob.Key) (backup.StateOpener, error) {
	o.mu.Lock()
	o.pages = append(o.pages, len(keys))
	o.mu.Unlock()

	return o.streamOpener, nil
}

// TestRunPreparesSealedBlobsInPages proves that a backup of many sealed blobs
// prepares them in pages of at most 500 keys, that each page holds only
// sealed blobs, and that no blob opens through the opener without a page.
func TestRunPreparesSealedBlobsInPages(t *testing.T) {
	t.Parallel()

	const (
		sealedCount = 1100
		plainCount  = 30
	)

	plain := []byte("state")
	sum := md5.Sum(plain) //nolint:gosec // The test computes the MD5 values the manifest records.
	streams := &streamOpener{plain: map[string][]byte{}, fail: map[string]error{}}
	opener := &pagedOpener{streamOpener: streams, mu: sync.Mutex{}, pages: nil, direct: 0}
	stored := map[string][]byte{}
	refs := make([]backup.BlobRef, 0, sealedCount+plainCount)

	for i := range sealedCount {
		key := fmt.Sprintf("namespaces/ns-aaaaaaaaaaaaaaaaaaaa/tofu/ws1/sv%04d/a1", i)
		streams.plain[key] = plain
		stored[key] = append([]byte("sealed-v1:"), plain...)
		refs = append(refs, backup.BlobRef{Key: key, Size: int64(len(plain)), MD5: sum, Sealed: true})
	}

	for i := range plainCount {
		key := fmt.Sprintf("namespaces/ns-aaaaaaaaaaaaaaaaaaaa/job-logs/chunk%04d", i)
		stored[key] = plain
		refs = append(refs, backup.BlobRef{Key: key, Size: int64(len(plain)), MD5: sum, Sealed: false})
	}

	fix := newStreamFixture(t, &stubExporter{sum: streamSummary(refs...), data: []byte("sql"), err: nil}, opener)
	seedSource(t, fix.source, stored)

	if done := mustRun(t, fix.service, "bkp-paged"); done.State != backup.StateSucceeded {
		t.Fatalf("finished row = %+v, want succeeded", done)
	}

	total := 0
	for _, size := range opener.pages {
		if size > 500 {
			t.Errorf("a page holds %d keys, want at most 500", size)
		}

		total += size
	}

	if total != sealedCount {
		t.Errorf("the pages hold %d keys in all (%v), want %d: one for each sealed blob and none for a plain one",
			total, opener.pages, sealedCount)
	}

	if opener.direct != 0 {
		t.Errorf("%d opens went around the page, want 0", opener.direct)
	}
}
