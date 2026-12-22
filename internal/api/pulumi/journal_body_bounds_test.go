package pulumi_test

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/stack"
)

// TestJournalEntriesHandlerBoundsComeBeforeTheService checks the two body
// bounds of the journal route at the handler itself. The update has no
// journaling, so a body that reaches the update service answers 409. Each
// hostile body must answer 413 from the handler instead:
//   - a batch with two entries over the batch bound;
//   - a gzipped batch with one entry that decompresses to more than the
//     checkpoint bound, while its wire size stays far under that bound.
func TestJournalEntriesHandlerBoundsComeBeforeTheService(t *testing.T) {
	t.Parallel()

	const (
		entry = `{"version":1,"kind":0,"sequenceID":1,"operationID":1,"removeOld":null,"removeNew":null}`
		// checkpointBound is the small checkpoint bound of the gzip case.
		checkpointBound = 2048
	)

	multiPrefix := `{"entries":[` + entry + `,` + strings.Replace(entry, `"sequenceID":1`, `"sequenceID":2`, 1) + `]}`
	multi := multiPrefix + strings.Repeat(" ", stack.MaxJournalBatchBytes+1024-len(multiPrefix))

	singlePrefix := `{"entries":[` + entry + `]}`
	bomb := gzipped(t, singlePrefix+strings.Repeat(" ", 64*checkpointBound))
	if len(bomb) >= checkpointBound {
		t.Fatalf("gzipped batch has %d bytes, want fewer than the checkpoint bound", len(bomb))
	}

	for _, tc := range []struct {
		name  string
		bound int
		body  []byte
		gzip  bool
	}{
		{"two entries over the batch bound", stack.DefaultMaxCheckpointBytes, []byte(multi), false},
		{"a gzipped entry over the checkpoint bound", checkpointBound, bomb, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newUpdateFixtureWithGate(t, allowAll(), tc.bound, int64(tc.bound)+int64(len(tc.body)))
			id, lease := mintForLease(t, f, journalPatterns()[0])

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, journalTarget(id),
				bytes.NewReader(tc.body))
			req.Header.Set("Authorization", "update-token "+lease)
			if tc.gzip {
				req.Header.Set("Content-Encoding", "gzip")
			}

			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d (%s), want %d from the handler before the service",
					rec.Code, rec.Body.String(), http.StatusRequestEntityTooLarge)
			}
		})
	}
}

// gzipped returns s compressed with gzip.
func gzipped(t *testing.T, s string) []byte {
	t.Helper()

	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	return buf.Bytes()
}
