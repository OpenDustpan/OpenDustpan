package pulumijournal_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pulumijournal"
)

// builtManifest is the manifest of a replayed deployment.
type builtManifest struct {
	Magic   string `json:"magic"`
	Version string `json:"version"`
}

// builtInner is the deployment member of the replay output.
type builtInner struct {
	Manifest builtManifest `json:"manifest"`
}

// builtDeployment is the document that a replay writes.
type builtDeployment struct {
	Deployment builtInner `json:"deployment"`
}

// TestReplayerWithCLIVersionKeepsManifestMagicFixed checks that WithCLIVersion
// changes only the manifest of the copy that it returns: the copy writes the
// magic of the version that it got, a replayer from NewReplayer with the
// empty version keeps its output, and WithCLIVersion does not change the
// receiver.
func TestReplayerWithCLIVersionKeepsManifestMagicFixed(t *testing.T) {
	t.Parallel()

	now := func() time.Time {
		return time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC)
	}

	base := baseJSON(resourceJSON(urnNewA))

	replayOf := func(r *pulumijournal.Replayer) string {
		t.Helper()

		open := func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(base)), nil
		}

		var out bytes.Buffer

		err := r.Replay(context.Background(), open, [][]byte{[]byte(batch())}, &out)
		if err != nil {
			t.Fatalf("replay: %v", err)
		}

		return out.String()
	}

	manifestOf := func(deployment string) (string, string) {
		t.Helper()

		var got builtDeployment

		if err := json.Unmarshal([]byte(deployment), &got); err != nil {
			t.Fatalf("decode deployment: %v (%s)", err, deployment)
		}

		return got.Deployment.Manifest.Magic, got.Deployment.Manifest.Version
	}

	bare := pulumijournal.NewReplayer(now, "")

	emptyMagic, emptyVersion := manifestOf(replayOf(bare))
	if emptyMagic != "" || emptyVersion != "" {
		t.Fatalf("manifest of the empty version = magic %q, version %q, want empty values", emptyMagic, emptyVersion)
	}

	versioned := bare.WithCLIVersion(cliVersion)

	gotMagic, gotVersion := manifestOf(replayOf(versioned))
	sum := sha256.Sum256([]byte(cliVersion))

	if gotMagic != hex.EncodeToString(sum[:]) || gotVersion != cliVersion {
		t.Fatalf(
			"manifest of the copy = magic %q, version %q, want the magic of %s and that version",
			gotMagic,
			gotVersion,
			cliVersion,
		)
	}

	if replayOf(bare) != replayOf(pulumijournal.NewReplayer(now, "")) {
		t.Fatal("the receiver changed: its replay is no longer byte-equal to a fresh replayer")
	}
}
