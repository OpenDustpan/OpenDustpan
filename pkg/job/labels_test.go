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
		{"two labels", map[string]string{"region": "eu-west", "gpu": "yes"}, true},
		{"a key with a dot, a slash and an underscore", map[string]string{"example.org/disk_type": "ssd"}, true},
		{"an empty value", map[string]string{"gpu": ""}, true},
		{"MaxLabels labels", numberedLabels(job.MaxLabels), true},
		{"MaxLabels plus one labels", numberedLabels(job.MaxLabels + 1), false},
		{"an empty key", map[string]string{"": "v"}, false},
		{"an uppercase key", map[string]string{"Region": "eu"}, false},
		{"a key with a space", map[string]string{"re gion": "eu"}, false},
		{"a key that starts with a dash", map[string]string{"-region": "eu"}, false},
		{"a key with a hidden character", map[string]string{"region" + string(zeroWidthSpace): "eu"}, false},
		{"a key that is too long", map[string]string{strings.Repeat("k", job.MaxLabelKeyLength+1): "v"}, false},
		{"a value that is too long", map[string]string{"k": strings.Repeat("v", job.MaxLabelValueLength+1)}, false},
		{"a value with a line feed", map[string]string{"k": "a\nb"}, false},
		{"a value with a hidden character", map[string]string{"k": "a" + string(rightToLeftOverride) + "b"}, false},
		{"a value that is not UTF-8", map[string]string{"k": "a\xffb"}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var spec job.Spec

			got, err := spec.WithRequiredLabels(tc.labels)
			if tc.ok {
				checkLabelsAccepted(t, &got, err, len(tc.labels))
			} else {
				checkLabelsRefused(t, &got, err)
			}
		})
	}
}

// checkLabelsRefused checks that WithRequiredLabels returned ErrInvalid and a
// spec with no labels.
func checkLabelsRefused(t *testing.T, got *job.Spec, err error) {
	t.Helper()

	if !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("WithRequiredLabels = %v, want ErrInvalid", err)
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
