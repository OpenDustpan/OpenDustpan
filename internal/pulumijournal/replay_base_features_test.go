package pulumijournal_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pulumijournal"
)

// featuresOutput is the replay output without its deployment.
type featuresOutput struct {
	Features []string `json:"features"`
	Version  int      `json:"version"`
}

// replayFeatures replays entries on base and returns the output without its
// deployment.
func replayFeatures(t *testing.T, r *pulumijournal.Replayer, base, entries string) featuresOutput {
	t.Helper()

	open := func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(base)), nil
	}

	var (
		out bytes.Buffer
		got featuresOutput
	)

	if err := r.Replay(t.Context(), open, [][]byte{[]byte(entries)}, &out); err != nil {
		t.Fatalf("replay: %v", err)
	}

	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode the output: %v", err)
	}

	return got
}

// TestReplayKeepsByteStringOfTheBase checks that the output keeps the feature
// byteString of the base while a part of the base stays that no entry replaced,
// and drops it when all of the base is gone or replaced.
func TestReplayKeepsByteStringOfTheBase(t *testing.T) {
	t.Parallel()

	const (
		urnOther = "urn:pulumi:dev::app::pkg:mod:New::other"
		begin    = `{"version":1,"kind":0,"sequenceID":1,"operationID":1,"removeOld":null,"removeNew":null}`
		write    = `{"version":1,"kind":1,"sequenceID":2,"operationID":1,"removeNew":null,`
		rebuild  = `{"version":1,"kind":7,"sequenceID":3,"operationID":0,"removeOld":null,"removeNew":null}`
	)

	refreshed := `{"version":1,"kind":3,"sequenceID":2,"operationID":1,"removeOld":0,"removeNew":null,` +
		`"state":` + resourceJSON(urnNewA) + `}`
	snapshot := `{"version":1,"kind":5,"sequenceID":1,"operationID":0,"removeOld":null,"removeNew":null,` +
		`"newSnapshot":` + baseJSON(resourceJSON(urnNewA))
	base := baseJSON(resourceJSON(urnNewA))
	pending := `{"resources":[],"pending_operations":[{"type":"creating","resource":` + resourceJSON(urnNewA) + `}]}`

	for name, tc := range map[string]struct {
		base     string
		features []string
		entries  string
		want     []string
	}{
		"another resource is new": {
			base: base, features: []string{"byteString"},
			entries: batch(begin, write+`"removeOld":null,"state":`+resourceJSON(urnOther)+`}`),
			want:    []string{"byteString"},
		},
		"no entry": {base: base, features: []string{"taint", "byteString"}, entries: batch(), want: []string{"byteString"}},
		"a pending operation stays": {
			base: pending, features: []string{"byteString"}, entries: batch(), want: []string{"byteString"},
		},
		"the resource is replaced": {
			base: base, features: []string{"byteString"},
			entries: batch(begin, write+`"removeOld":0,"state":`+resourceJSON(urnNewA)+`}`),
			want:    nil,
		},
		"the resource is deleted": {
			base: base, features: []string{"byteString"},
			entries: batch(begin, write+`"removeOld":0}`),
			want:    nil,
		},
		"a refresh replaces the resource": {
			base: base, features: []string{"byteString"},
			entries: batch(begin, refreshed),
			want:    nil,
		},
		"a refresh replaces the resource and rebuilds the base": {
			base: base, features: []string{"byteString"},
			entries: batch(begin, refreshed, rebuild),
			want:    nil,
		},
		"a rebuild of the base keeps the resource": {
			base: base, features: []string{"byteString"}, entries: batch(rebuild), want: []string{"byteString"},
		},
		"a refresh replaces one of two resources and rebuilds the base": {
			base: baseJSON(resourceJSON(urnNewA), resourceJSON(urnOther)), features: []string{"byteString"},
			entries: batch(begin, refreshed, rebuild),
			want:    []string{"byteString"},
		},
		"a snapshot replaces the base": {
			base: base, features: []string{"byteString"},
			entries: batch(snapshot + `}`),
			want:    nil,
		},
		"a snapshot with a byte string replaces the base": {
			base: base, features: nil,
			entries: batch(snapshot + `,"requiresByteString":true}`),
			want:    []string{"byteString"},
		},
		"the base has no byte string": {base: base, features: []string{"taint"}, entries: batch(), want: nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			plain := pulumijournal.NewReplayer(time.Now, "")

			version := 3
			if len(tc.want) > 0 {
				version = 4
			}

			got := replayFeatures(t, plain.WithBaseFeatures(tc.features), tc.base, tc.entries)
			if got.Version != version || !slices.Equal(got.Features, tc.want) {
				t.Errorf("output has version %d with %q, want %d with %q", got.Version, got.Features, version, tc.want)
			}
		})
	}
}

// TestWithBaseFeaturesKeepsItsReceiver checks that the replayer of the server,
// which all updates share, does not take the features of one base.
func TestWithBaseFeaturesKeepsItsReceiver(t *testing.T) {
	t.Parallel()

	shared := pulumijournal.NewReplayer(time.Now, "")
	base := baseJSON(resourceJSON(urnNewA))

	if got := replayFeatures(t, shared.WithBaseFeatures([]string{"byteString"}), base, batch()); got.Version != 4 {
		t.Fatalf("the copy gives version %d, want 4", got.Version)
	}

	if got := replayFeatures(t, shared, base, batch()); got.Version != 3 || len(got.Features) != 0 {
		t.Errorf("the receiver gives version %d with %q, want 3 with no feature", got.Version, got.Features)
	}
}
