package job_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// Hidden characters of the hostile cases: a zero width space and a right to
// left override.
const (
	zeroWidthSpace      = rune(0x200b)
	rightToLeftOverride = rune(0x202e)
)

// numberedLabels returns n labels with the keys key-0 to key-(n-1).
func numberedLabels(n int) map[string]string {
	out := make(map[string]string, n)
	for i := range n {
		out[fmt.Sprintf("key-%d", i)] = "v"
	}

	return out
}

// TestSpecRequiredLabels is the hostile table of the required labels of a job
// spec: the constructor refuses each set that is not valid and keeps the
// spec as it was.
//
// Defense in depth: the store refuses a stored body with such labels, and the
// durable store refuses more than its maximum. This check does not rely on
// them.
func TestSpecRequiredLabels(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		labels map[string]string
		ok     bool
	}{
		{"no labels", nil, true},
		{"an empty set", map[string]string{}, true},
		{"two labels", map[string]string{"region": "eu-west", "gpu": "yes"}, true},
		{"a key with a dot, a dash and an underscore", map[string]string{"disk_type.v-2": "ssd"}, true},
		{"a value with uppercase letters, a dot and an underscore", map[string]string{"gpu": "A100_80.GB"}, true},
		{"a value that starts with a dash", map[string]string{"gpu": "-a100"}, true},
		{"a key and a value of the maximum length", map[string]string{
			strings.Repeat("k", job.MaxLabelKeyLength): strings.Repeat("v", job.MaxLabelValueLength),
		}, true},
		{"MaxLabels labels", numberedLabels(job.MaxLabels), true},
		{"MaxLabels plus one labels", numberedLabels(job.MaxLabels + 1), false},
		{"an empty key", map[string]string{"": "v"}, false},
		{"an uppercase key", map[string]string{"Region": "eu"}, false},
		{"a key with a mark", map[string]string{"GPU!": "yes"}, false},
		{"a key with a space", map[string]string{"re gion": "eu"}, false},
		{"a key with a slash", map[string]string{"example.org/disk": "ssd"}, false},
		{"a key that starts with a dash", map[string]string{"-gpu": "eu"}, false},
		{"a key that ends with a dash", map[string]string{"gpu-": "eu"}, false},
		{"a key that ends with a dot", map[string]string{"gpu.": "eu"}, false},
		{"a key with a hidden character", map[string]string{"region" + string(zeroWidthSpace): "eu"}, false},
		{"a key that is too long", map[string]string{strings.Repeat("k", job.MaxLabelKeyLength+1): "v"}, false},
		{"an empty value", map[string]string{"gpu": ""}, false},
		{"a value that is too long", map[string]string{"zone": strings.Repeat("v", job.MaxLabelValueLength+1)}, false},
		{"a value with a space", map[string]string{"zone": "eu west"}, false},
		{"a value with a slash", map[string]string{"zone": "eu/west"}, false},
		{"a value with a line feed", map[string]string{"zone": "eu\nwest"}, false},
		{"a value with a control character", map[string]string{"zone": "eu\x01west"}, false},
		{
			"a value with a hidden character",
			map[string]string{"zone": "eu" + string(rightToLeftOverride) + "west"},
			false,
		},
		{"a value that is not UTF-8", map[string]string{"zone": "eu\xffwest"}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var spec job.Spec

			got, err := spec.WithRequiredLabels(tc.labels)
			if tc.ok {
				checkLabelsAccepted(t, &got, err, len(tc.labels))
			} else {
				checkLabelsRefused(t, &got, err, tc.labels)
			}

			if verr := job.ValidateRequiredLabels(tc.labels); (verr == nil) != tc.ok {
				t.Fatalf("ValidateRequiredLabels = %v, want ok %v", verr, tc.ok)
			}
		})
	}
}

// checkLabelsRefused checks that WithRequiredLabels returned ErrInvalid, an
// error text that repeats no key and no value of labels, and a spec with no
// labels.
func checkLabelsRefused(t *testing.T, got *job.Spec, err error, labels map[string]string) {
	t.Helper()

	if !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("WithRequiredLabels = %v, want ErrInvalid", err)
	}

	// A short key or value can be a word of the text, so only a key or a
	// value of four bytes or more is checked.
	const minEcho = 4

	for k, v := range labels {
		if len(k) >= minEcho && strings.Contains(err.Error(), k) ||
			len(v) >= minEcho && strings.Contains(err.Error(), v) {
			t.Fatalf("WithRequiredLabels = %q, want a text that does not repeat the key or the value", err)
		}
	}

	if len(got.RequiredLabels()) != 0 {
		t.Fatalf("spec after a refusal has labels %v, want none", got.RequiredLabels())
	}
}

// checkLabelsAccepted checks that WithRequiredLabels returned no error and a
// spec with n labels.
func checkLabelsAccepted(t *testing.T, got *job.Spec, err error, n int) {
	t.Helper()

	if err != nil {
		t.Fatalf("WithRequiredLabels = %v, want no error", err)
	}

	if l := len(got.RequiredLabels()); l != n {
		t.Fatalf("spec has %d labels, want %d", l, n)
	}
}

// TestSpecRequiredLabelsCopy checks that a spec keeps its own copy of the
// labels: a later change of the map of the caller, or of the map that
// RequiredLabels returns, does not change the spec.
func TestSpecRequiredLabelsCopy(t *testing.T) {
	t.Parallel()

	in := map[string]string{"region": "eu-west"}

	var spec job.Spec

	spec, err := spec.WithRequiredLabels(in)
	if err != nil {
		t.Fatalf("WithRequiredLabels = %v", err)
	}

	in["region"] = "us-east"
	out := spec.RequiredLabels()
	if out == nil {
		t.Fatal("RequiredLabels = nil, want a copy of the labels")
	}

	out["gpu"] = "yes"

	if got := spec.RequiredLabels(); len(got) != 1 || got["region"] != "eu-west" {
		t.Fatalf("labels after changes of the maps = %v, want region=eu-west only", got)
	}
}

// TestMissingLabels checks the labels of a spec that no runner of a list
// holds: a label is missing when no runner has its key with the same value.
func TestMissingLabels(t *testing.T) {
	t.Parallel()

	var spec job.Spec

	spec, err := spec.WithRequiredLabels(map[string]string{"region": "eu-west", "gpu": "yes", "disk": "ssd"})
	if err != nil {
		t.Fatalf("WithRequiredLabels = %v", err)
	}

	tests := []struct {
		name    string
		runners []map[string]string
		want    []string
	}{
		{"no runner", nil, []string{"disk=ssd", "gpu=yes", "region=eu-west"}},
		{
			"each label on some runner, none with all",
			[]map[string]string{{"region": "eu-west"}, {"gpu": "yes", "disk": "ssd"}},
			nil,
		},
		{
			"another value",
			[]map[string]string{{"region": "us-east", "gpu": "yes"}},
			[]string{"disk=ssd", "region=eu-west"},
		},
		{
			"a runner with each label and more",
			[]map[string]string{{"region": "eu-west", "gpu": "yes", "disk": "ssd", "z": "1"}},
			nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			missing := spec.MissingLabels(tc.runners)

			got := make([]string, 0, len(missing))
			for k, v := range missing {
				got = append(got, k+"="+v)
			}

			slices.Sort(got)

			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("MissingLabels = %v, want %v", got, tc.want)
			}
		})
	}
}
