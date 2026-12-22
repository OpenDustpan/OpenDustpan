package pulumi_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestStartAnswersJournalVersionZeroForPreview checks that the start of a
// preview answers journal version 0 even when the CLI offers version 2 with
// a verified User-Agent.
func TestStartAnswersJournalVersionZeroForPreview(t *testing.T) {
	t.Parallel()

	f := newUpdateFixture(t, allowAll())
	id := createPreviewUpdate(t, f)
	paths := mintedPaths(id)

	status, body := f.doUpdate(t, updateRequest{
		Method:    http.MethodPost,
		Target:    paths.Start,
		Access:    "test-token",
		Lease:     "",
		Body:      `{"journalVersion":2}`,
		UserAgent: "pulumi-cli/1 (v3.268.0; linux)",
	})
	if status != http.StatusOK {
		t.Fatalf("start answers %d, want %d (%s)", status, http.StatusOK, body)
	}

	var started struct {
		JournalVersion int `json:"journalVersion"`
	}

	if err := json.Unmarshal([]byte(body), &started); err != nil {
		t.Fatalf("decode start: %v (%s)", err, body)
	}

	if started.JournalVersion != 0 {
		t.Fatalf("preview start answers journalVersion %d, want 0", started.JournalVersion)
	}
}
