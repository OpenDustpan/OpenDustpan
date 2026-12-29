package replayertest_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/stack/replayertest"
)

// normalizeSample is an export that holds each member that the comparison
// reads in a special way.
const normalizeSample = `{"version":4,"features":["taint"],"deployment":{` +
	`"manifest":{"time":"2026-01-01T00:00:00Z"},` +
	`"secrets_providers":{"type":"service","state":{"stack":"dev"}},` +
	`"resources":[` +
	`{"urn":"urn:p","id":"11111111-1111-4111-8111-111111111111"},` +
	`{"urn":"urn:q","id":"22222222-2222-4222-8222-222222222222"},` +
	`{"urn":"urn:a","provider":"urn:p::11111111-1111-4111-8111-111111111111","outputs":{"v":"one"},` +
	`"created":"2026-01-01T00:00:00Z","propertyDependencies":{"v":["urn:p"]}},` +
	`{"urn":"urn:a","delete":true}],` +
	`"pending_operations":[{"type":"creating","resource":{"urn":"urn:b","modified":"2026-01-03T00:00:00Z"}}],` +
	`"metadata":{}}}`

// TestNormalize checks which changes of an export the comparison leaves out,
// and that each other change shows.
func TestNormalize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, from, to string
		equal          bool
	}{
		{name: "another version", from: `"version":4`, to: `"version":3`, equal: false},
		{name: "a lost version", from: `"version":4,`, to: ``, equal: false},
		{name: "another feature", from: `["taint"]`, to: `["byteString"]`, equal: false},
		{name: "one more feature", from: `["taint"]`, to: `["byteString","taint"]`, equal: false},
		{name: "a lost feature", from: `["taint"]`, to: `[]`, equal: false},
		{name: "no list of features", from: `"features":["taint"],`, to: ``, equal: false},
		{name: "another time of a resource", from: `"created":"2026-01-01`, to: `"created":"2026-01-02`, equal: true},
		{name: "another time of a pending operation", from: `2026-01-03`, to: `2026-01-04`, equal: true},
		{name: "another resource of a pending operation", from: `"urn:b"`, to: `"urn:c"`, equal: false},
		{name: "another manifest", from: `{"time":"2026-01-01`, to: `{"time":"2026-01-02`, equal: true},
		{
			name: "a property that depends on no resource", from: `"propertyDependencies":{"v":["urn:p"]}`,
			to: `"propertyDependencies":{"v":["urn:p"],"w":[]}`, equal: true,
		},
		{name: "a lost resource with a mark", from: `,{"urn":"urn:a","delete":true}],`, to: `],`, equal: false},
		{
			name: "a lost resource", equal: false,
			from: `{"urn":"urn:q","id":"22222222-2222-4222-8222-222222222222"},`, to: ``,
		},
		{name: "a lost dependency", from: `{"v":["urn:p"]}`, to: `{"v":[]}`, equal: false},
		{name: "a changed dependency", from: `{"v":["urn:p"]}`, to: `{"v":["urn:q"]}`, equal: false},
		{name: "a changed output", from: `"v":"one"`, to: `"v":"two"`, equal: false},
		{
			name: "a lost pending operation", equal: false,
			from: `{"type":"creating","resource":{"urn":"urn:b","modified":"2026-01-03T00:00:00Z"}}`, to: ``,
		},
		{name: "a lost mark", from: `,"delete":true`, to: ``, equal: false},
		{name: "a new integrity error", from: `"metadata":{}`, to: `"metadata":{"integrity_error":{}}`, equal: false},
		{name: "another state of the secrets", from: `{"stack":"dev"}`, to: `{"stack":"prod"}`, equal: false},
		{
			name: "a reference to another provider", equal: false,
			from: `urn:p::11111111-1111-4111-8111-111111111111`, to: `urn:p::22222222-2222-4222-8222-222222222222`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if strings.Count(normalizeSample, tc.from) != 1 {
				t.Fatalf("the sample does not hold %q one time", tc.from)
			}

			if got := sameForm(t, strings.Replace(normalizeSample, tc.from, tc.to, 1)); got != tc.equal {
				t.Errorf("equal = %t, want %t", got, tc.equal)
			}
		})
	}
}

// TestNormalizeOrder checks that the order of resources with other URNs is left
// out, and that the order of two resources with one URN shows.
func TestNormalizeOrder(t *testing.T) {
	t.Parallel()

	const (
		first  = `{"urn":"urn:p","id":"11111111-1111-4111-8111-111111111111"}`
		second = `{"urn":"urn:q","id":"22222222-2222-4222-8222-222222222222"}`
	)

	if !sameForm(t, swapped(normalizeSample, first, second)) {
		t.Error("the order of two URNs shows")
	}

	start := strings.Index(normalizeSample, `{"urn":"urn:a","provider"`)
	end := strings.Index(normalizeSample, `,{"urn":"urn:a","delete":true}`)

	if sameForm(t, swapped(normalizeSample, normalizeSample[start:end], `{"urn":"urn:a","delete":true}`)) {
		t.Error("the order of two resources with one URN does not show")
	}
}

// TestNormalizeEmptyResources checks that an empty list of resources is equal to
// a missing one.
func TestNormalizeEmptyResources(t *testing.T) {
	t.Parallel()

	replayertest.Equal(t, "an empty list", []byte(`{"deployment":{"resources":[]}}`), []byte(`{"deployment":{}}`))
}

// sameForm reports whether changed has the form of normalizeSample.
func sameForm(t *testing.T, changed string) bool {
	t.Helper()

	want, err := replayertest.Normalize([]byte(normalizeSample))
	if err != nil {
		t.Fatal(err)
	}

	got, err := replayertest.Normalize([]byte(changed))
	if err != nil {
		t.Fatal(err)
	}

	return got == want
}

// swapped returns text with a and b in the place of each other.
func swapped(text, a, b string) string {
	return strings.NewReplacer(a, b, b, a).Replace(text)
}
