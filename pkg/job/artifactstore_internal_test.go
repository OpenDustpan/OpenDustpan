package job

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/secret"
)

// TestArtifactStoresAppendChunkRefusesTheChunkAfterTheLimit calls the writer of
// one chunk at the limit with a record that makes the key of a blob invalid. The
// error and the message of the limit come from the count check alone: without
// it, the call reaches the key and answers another error.
func TestArtifactStoresAppendChunkRefusesTheChunkAfterTheLimit(t *testing.T) {
	t.Parallel()

	w := &logWrite{
		ns: "", rec: &ArtifactRecord{
			Job: "job-art-1", Unit: identity.Object{}, Step: "", Plan: nil, Log: nil, ChunkKeys: nil,
		},
		version: "",
		item: secret.ItemRef{
			Scope: secret.Scope{Namespace: "acme", ID: "unt-1"}, Kind: secret.ItemKindJobLog, Item: "jlv-old",
		},
	}

	err := (&ArtifactStores{
		ArtifactReads: nil, records: nil, redactions: nil, jobs: nil, blobs: nil, sealer: nil, namespaces: nil,
		now: nil,
	}).appendChunk(t.Context(), w, &chunkSet{
		rows: nil, stored: nil, refs: nil, whole: nil, sum: "", size: 0,
	}, MaxLogChunks, []byte("x"))
	if err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "a log has at most") {
		t.Fatalf("appendChunk at the limit = %v, want ErrInvalid and the limit text", err)
	}
}
