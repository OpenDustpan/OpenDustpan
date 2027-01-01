package backup_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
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

func (o *pagedOpener) PrepareStateBlobs(
	_ context.Context, keys []blob.Key,
) (func(context.Context, blob.Key) (io.ReadCloser, error), error) {
	o.mu.Lock()
	o.pages = append(o.pages, len(keys))
	o.mu.Unlock()

	return o.streamOpener.OpenStateBlob, nil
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
	hash := blob.NewMD5()
	_, _ = hash.Write(plain)

	sum := [16]byte(hash.Sum(nil))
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

// errPageRead is the error of a failed page read.
var errPageRead = errors.New("page read failed")

// failingPageOpener is a streamOpener whose page read fails.
type failingPageOpener struct {
	*streamOpener

	err error
}

func (o *failingPageOpener) PrepareStateBlobs(
	context.Context, []blob.Key,
) (func(context.Context, blob.Key) (io.ReadCloser, error), error) {
	return nil, o.err
}

// TestRunStopsWhenThePageReadFails proves that a failed read of a page of
// state rows and keys stops the backup with that error. The copy does not
// continue without the page.
func TestRunStopsWhenThePageReadFails(t *testing.T) {
	t.Parallel()

	plain := []byte("state")
	hash := blob.NewMD5()
	_, _ = hash.Write(plain)

	sum := [16]byte(hash.Sum(nil))
	key := "namespaces/ns-aaaaaaaaaaaaaaaaaaaa/tofu/ws1/sv0001/a1"
	streams := &streamOpener{plain: map[string][]byte{key: plain}, fail: map[string]error{}}
	opener := &failingPageOpener{streamOpener: streams, err: errPageRead}
	ref := backup.BlobRef{Key: key, Size: int64(len(plain)), MD5: sum, Sealed: true}

	fix := newStreamFixture(t, &stubExporter{sum: streamSummary(ref), data: []byte("sql"), err: nil}, opener)
	seedSource(t, fix.source, map[string][]byte{key: append([]byte("sealed-v1:"), plain...)})

	done, err := fix.service.Run(t.Context(), "bkp-page-fails")
	if done.State == backup.StateSucceeded {
		t.Fatalf("finished row = %+v, want a failed backup", done)
	}

	if !strings.Contains(done.Error, "cannot read the data that opens the OpenTofu states") &&
		(err == nil || !strings.Contains(err.Error(), "cannot read the data that opens the OpenTofu states")) {
		t.Errorf("run = %+v, %v; want the error of the page read", done, err)
	}
}
