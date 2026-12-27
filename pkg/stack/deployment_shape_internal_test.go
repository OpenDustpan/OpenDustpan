package stack

// White-box tests: checkDeploymentShape and innerDeploymentBytes have no
// exported caller without a store, so the fuzz test and the benchmark live in
// the internal test file, as the lint rules allow for _internal_test.go.

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// readableDeployment reports whether the CLI can read deployment by the rules
// of the shape check. It decodes the whole value with encoding/json, so it
// does not share code with the streamed scan of checkDeploymentShape. As in
// the CLI, a known member name matches in any case.
func readableDeployment(deployment []byte) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal(deployment, &members) != nil || members == nil {
		return false
	}

	for name, raw := range members {
		if !readableMember(name, raw) {
			return false
		}
	}

	return true
}

// readableMember reports whether raw is a value that the CLI can read for the
// member name of a deployment.
func readableMember(name string, raw json.RawMessage) bool {
	switch {
	case strings.EqualFold(name, "manifest"), strings.EqualFold(name, SecretsProvidersMember):
		return raw[0] == '{' || raw[0] == 'n'
	case strings.EqualFold(name, "pending_operations"):
		return readableEntries(raw)
	case strings.EqualFold(name, "resources"):
		return readableResources(raw)
	default:
		return true
	}
}

// readableResources reports whether raw is null or an array of objects that
// each have a urn member that is a string. The name urn matches in any case,
// and each member with that name must be a string.
func readableResources(raw json.RawMessage) bool {
	if raw[0] == 'n' {
		return true
	}

	var entries []map[string]json.RawMessage
	if raw[0] != '[' || json.Unmarshal(raw, &entries) != nil {
		return false
	}

	for _, entry := range entries {
		if !readableURN(entry) {
			return false
		}
	}

	return true
}

// readableURN reports whether entry has a member urn, in any case, and
// whether each such member is a string.
func readableURN(entry map[string]json.RawMessage) bool {
	found := false

	for name, raw := range entry {
		if !strings.EqualFold(name, "urn") {
			continue
		}

		if raw[0] != '"' {
			return false
		}

		found = true
	}

	return found
}

// readableEntries reports whether raw is null or an array of objects.
func readableEntries(raw json.RawMessage) bool {
	if raw[0] == 'n' {
		return true
	}

	var entries []json.RawMessage
	if raw[0] != '[' || json.Unmarshal(raw, &entries) != nil {
		return false
	}

	for _, entry := range entries {
		if entry[0] != '{' {
			return false
		}
	}

	return true
}

// FuzzDeploymentShape proves that the shape check accepts a save only when the
// deployment that the reads serve for it is one that the CLI can read. For a
// sequenced save, the reads serve the inner deployment that
// innerDeploymentBytes takes from the envelope, and the check reads the
// envelope and that deployment in one pass.
func FuzzDeploymentShape(f *testing.F) {
	for _, seed := range []string{
		`{"resources":[]}`,
		`{"resources":[1]}`,
		`{"version":3,"deployment":{"resources":[]}}`,
		`{"version":3,"deployment":{"resources":[1]}}`,
		`{"version":3,"Deployment":{"resources":[{}]}}`,
		`{"version":3,"deployment":{"resources":[]},"deployment":null}`,
		`{"version":3,"deployment":{"resources":[1]},"deployment":{"resources":[]}}`,
		`{"version":3,"deployment":{"manifest":[]}}`,
		`{"version":3}`,
		`{"version":3,"deployment":"x"}`,
		`{"resources":[{"urn":"urn:pulumi:dev::web::pulumi:pulumi:Stack::web-dev"}]}`,
		`{"resources":[{"urn":1}]}`,
		`{"version":3,"deployment":{"resources":[{"type":"x","urn":"u"},{}]}}`,
		`{"RESOURCES":5}`,
		`{"resources":[{"URN":"u"}]}`,
		`{"resources":[{"urn":"u","URN":5}]}`,
	} {
		f.Add([]byte(seed), int64(0))
		f.Add([]byte(seed), int64(1))
	}

	f.Fuzz(func(t *testing.T, deployment []byte, seq int64) {
		if _, err := checkDeploymentShape(deployment, seq); err != nil {
			return
		}

		if inner := innerDeploymentBytes(deployment, seq); !readableDeployment(inner) {
			t.Fatalf("check accepts %q (sequence %d), but the reads serve %q", deployment, seq, inner)
		}
	})
}

// benchShape runs the shape check of a deployment of about size bytes per
// iteration. A sequence above 0 wraps it in the versioned envelope of a
// sequenced save, as each delta result is.
func benchShape(b *testing.B, size int, seq int64) {
	b.Helper()

	body := deltaApplyBenchBody(b, size)
	if seq > 0 {
		body = append(append([]byte(`{"version":3,"deployment":`), body...), '}')
	}

	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		if _, err := checkDeploymentShape(body, seq); err != nil {
			b.Fatalf("check the shape: %v", err)
		}
	}
}

// BenchmarkDeploymentShape1M checks a 1 MB whole save per iteration.
func BenchmarkDeploymentShape1M(b *testing.B) {
	benchShape(b, 1048576, 0)
}

// BenchmarkDeploymentShapeSequenced1M checks a 1 MB sequenced save per
// iteration: the shape of a delta result.
func BenchmarkDeploymentShapeSequenced1M(b *testing.B) {
	benchShape(b, 1048576, 1)
}

// BenchmarkDeploymentShapeSequenced4M checks a 4 MB sequenced save per
// iteration: the large load harness checkpoint.
func BenchmarkDeploymentShapeSequenced4M(b *testing.B) {
	benchShape(b, 4194304, 1)
}

// TestDeploymentShapeRefusesTextThatIsNotUTF8 pins the strict text rule of
// the check: a raw byte that is not UTF-8 and a lone surrogate escape are
// refused, in a deployment and in the envelope of a sequenced save, and a
// surrogate pair passes.
func TestDeploymentShapeRefusesTextThatIsNotUTF8(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		body string
		seq  int64
		ok   bool
	}{
		{name: "a raw byte that is not UTF-8", body: "{\"x\":\"a\xffb\"}", seq: 0, ok: false},
		{name: "a lone surrogate escape", body: `{"x":"\ud800"}`, seq: 0, ok: false},
		{name: "a lone surrogate escape in the envelope", body: `{"deployment":{"x":"\udfff"}}`, seq: 1, ok: false},
		{name: "a surrogate pair", body: `{"x":"\ud83d\ude00"}`, seq: 0, ok: true},
	} {
		_, err := checkDeploymentShape([]byte(tc.body), tc.seq)
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, ErrInvalidUpdate)) {
			t.Errorf("%s: checkDeploymentShape = %v, want ok %t or ErrInvalidUpdate", tc.name, err, tc.ok)
		}
	}
}

// TestDeploymentShapeRefusesASequencedSaveWithNoDeployment pins the rule that
// a sequenced save needs a deployment member, in any case of its name, and
// that an unsequenced save is not an envelope.
func TestDeploymentShapeRefusesASequencedSaveWithNoDeployment(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		body string
		seq  int64
		ok   bool
	}{
		{name: "an empty object", body: `{}`, seq: 1, ok: false},
		{name: "an envelope with only a version", body: `{"version":3}`, seq: 1, ok: false},
		{name: "a deployment with no envelope", body: `{"resources":[]}`, seq: 2, ok: false},
		{name: "an envelope", body: `{"version":3,"deployment":{}}`, seq: 1, ok: true},
		{name: "the member name in another case", body: `{"Deployment":{}}`, seq: 1, ok: true},
		{name: "an unsequenced save with no envelope", body: `{}`, seq: 0, ok: true},
	} {
		_, err := checkDeploymentShape([]byte(tc.body), tc.seq)
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, ErrInvalidUpdate)) {
			t.Errorf("%s: checkDeploymentShape = %v, want ok %t or ErrInvalidUpdate", tc.name, err, tc.ok)
		}
	}
}

// TestDeploymentShapeReturnsTheFeaturesOfAnEnvelope checks that a sequenced save
// gives the features of its envelope, and that a list that the CLI cannot read,
// or that is over a limit, is refused.
func TestDeploymentShapeReturnsTheFeaturesOfAnEnvelope(t *testing.T) {
	t.Parallel()

	list := func(n int) string { return `"a"` + strings.Repeat(`,"a"`, n-1) }

	for _, tc := range []struct {
		name     string
		features string
		seq      int64
		want     []string
		ok       bool
	}{
		{name: "two features", features: `["taint","views"]`, seq: 1, want: []string{"taint", "views"}, ok: true},
		{name: "a feature that no CLI knows", features: `["x-new"]`, seq: 1, want: []string{"x-new"}, ok: true},
		{name: "no features", features: `null`, seq: 1, want: nil, ok: true},
		{name: "a second list", features: `["a"],"Features":["b"]`, seq: 1, want: []string{"b"}, ok: true},
		{name: "an unsequenced save", features: `["taint"]`, seq: 0, want: nil, ok: true},
		{
			name: "a name at the limit", features: `["` + strings.Repeat("a", maxFeatureBytes) + `"]`, seq: 1,
			want: []string{strings.Repeat("a", maxFeatureBytes)}, ok: true,
		},
		{
			name: "the most names", features: "[" + list(maxFeatures) + "]", seq: 1,
			want: slices.Repeat([]string{"a"}, maxFeatures), ok: true,
		},
		{name: "an empty name", features: `[""]`, seq: 1, want: nil, ok: false},
		{name: "a null entry", features: `["a",null]`, seq: 1, want: nil, ok: false},
		{name: "a string", features: `"taint"`, seq: 1, want: nil, ok: false},
		{name: "a number in the list", features: `["taint",1]`, seq: 1, want: nil, ok: false},
		{name: "a NUL character", features: `["a\u0000"]`, seq: 1, want: nil, ok: false},
		{name: "a long name", features: `["` + strings.Repeat("a", maxFeatureBytes+1) + `"]`, seq: 1, want: nil, ok: false},
		{name: "too many", features: "[" + list(maxFeatures+1) + "]", seq: 1, want: nil, ok: false},
	} {
		body := `{"version":4,"features":` + tc.features + `,"deployment":{}}`

		got, err := checkDeploymentShape([]byte(body), tc.seq)
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, ErrInvalidUpdate)) {
			t.Errorf("%s: err = %v, want ok %t or ErrInvalidUpdate", tc.name, err, tc.ok)
		}

		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: features = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestDeploymentShapeNamesTheWrongTypeOfTheFeatures checks the reason that the
// client reads when the list of features is another JSON value.
func TestDeploymentShapeNamesTheWrongTypeOfTheFeatures(t *testing.T) {
	t.Parallel()

	for _, value := range []string{`"taint"`, `1`, `true`, `{"taint":true}`} {
		_, err := checkDeploymentShape([]byte(`{"version":4,"features":`+value+`,"deployment":{}}`), 1)
		if err == nil || !strings.Contains(err.Error(), "the member features has the wrong type") {
			t.Errorf("features %s: err = %v, want the wrong type", value, err)
		}
	}
}

// TestParseFeaturesReadsOneList checks the empty values, and that nothing
// follows the list.
func TestParseFeaturesReadsOneList(t *testing.T) {
	t.Parallel()

	for data, want := range map[string][]string{"": nil, "null": nil, "[]": nil, ` ["a","b"] `: {"a", "b"}} {
		if got, err := ParseFeatures([]byte(data)); err != nil || !slices.Equal(got, want) {
			t.Errorf("ParseFeatures(%q) = %q, %v, want %q", data, got, err, want)
		}
	}

	for _, data := range []string{`["a"] x`, `["a"]["b"]`, `["a"`, `null null`, `{}`} {
		if got, err := ParseFeatures([]byte(data)); !errors.Is(err, ErrInvalidUpdate) || got != nil {
			t.Errorf("ParseFeatures(%q) = %q, %v, want ErrInvalidUpdate", data, got, err)
		}
	}
}
