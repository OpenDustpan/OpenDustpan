package pulumijournal_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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

	// The fixed document that a replayer with the empty version writes: the
	// replay time, an empty magic and version, the base resource, and the
	// metadata object that a base without metadata gets, and the newline that
	// ends the document.
	wantBare := `{"version":3,"deployment":{"manifest":{"time":"` + replayTime +
		`","magic":"","version":""},"resources":[` + resourceJSON(urnNewA) + `],"metadata":{}}}` + "\n"

	if got := replayOf(bare); got != wantBare {
		i := firstDifference(got, wantBare)
		t.Fatalf("replay with the empty version differs at byte %d: got %q, want %q", i, got[i:], wantBare[i:])
	}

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

	if got := replayOf(bare); got != wantBare {
		i := firstDifference(got, wantBare)
		t.Fatalf("the receiver changed: its replay differs at byte %d: got %q, want %q", i, got[i:], wantBare[i:])
	}
}

// firstDifference answers the index of the first byte where a and b differ,
// or the length of the shorter string when one is a prefix of the other.
func firstDifference(a, b string) int {
	n := min(len(a), len(b))
	for i := range n {
		if a[i] != b[i] {
			return i
		}
	}

	return n
}

// TestReplayerWithCLIVersionRefusesHostileValues sends hostile versions
// straight to WithCLIVersion, as if the handler, the store and the domain
// checks did not run. Defense in depth: the replayer refuses each value that
// is not a release version with ErrCLIVersion and writes nothing. A release
// version with the leading v, as the CLI writes it, gives one valid JSON
// document with a magic of fixed length.
func TestReplayerWithCLIVersionRefusesHostileValues(t *testing.T) {
	t.Parallel()

	now := func() time.Time {
		return time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC)
	}

	hostile := map[string]string{
		"carriage return":  "3.268.0\r\nX-Injected: 1",
		"quote and brace":  `3.268.0","magic":"x"}}`,
		"long value":       strings.Repeat("9", 200),
		"long digits":      "v" + strings.Repeat("9", 31) + ".1.2",
		"pre-release":      "3.268.0-rc1",
		"nul and newline":  "3.268.0\x00\n",
		"invalid UTF-8":    "3.268.\xff",
		"markup":           "<script>3.268.0</script>",
		"sql quote":        "3.268.0'; DROP TABLE updates;--",
		"two parts":        "v3.268",
		"empty part":       "v3..0",
		"double v":         "vv3.268.0",
		"non-ASCII digits": "٣.٢.٠",
	}

	for name, value := range hostile {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			out, err := replayWithVersion(now, value)
			if !errors.Is(err, pulumijournal.ErrCLIVersion) || out != "" {
				t.Fatalf("replay with version %q = %v with %d bytes, want ErrCLIVersion and no output",
					value, err, len(out))
			}
		})
	}

	for _, value := range []string{"v3.268.0", "3.268.0", ""} {
		out, err := replayWithVersion(now, value)
		if err != nil {
			t.Fatalf("replay with version %q: %v", value, err)
		}

		if value != "" {
			checkEscapedManifest(t, out, value)
		}
	}
}

// replayWithVersion replays one batch over a small base with the CLI version.
func replayWithVersion(now func() time.Time, version string) (string, error) {
	open := func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(baseJSON(resourceJSON(urnNewA)))), nil
	}

	var out bytes.Buffer

	err := pulumijournal.NewReplayer(now, "").WithCLIVersion(version).
		Replay(context.Background(), open, [][]byte{[]byte(batch())}, &out)

	return out.String(), err
}

// checkEscapedManifest checks that out is one JSON document with a magic of
// fixed length and no raw control byte.
func checkEscapedManifest(t *testing.T, out, version string) {
	t.Helper()

	var got builtDeployment

	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not one JSON document for version %q: %v", version, err)
	}

	if len(got.Deployment.Manifest.Magic) != sha256.Size*2 {
		t.Fatalf("magic length = %d, want %d", len(got.Deployment.Manifest.Magic), sha256.Size*2)
	}

	if strings.ContainsAny(out, "\r\x00") {
		t.Fatalf("output holds a raw control byte for version %q", version)
	}
}
