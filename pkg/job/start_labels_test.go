package job_test

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// hostileLabelSets returns the sets of required labels that a start refuses.
// Each set holds a key or a value of four bytes or more that breaks the
// syntax, so that a test can check that the error does not repeat it.
func hostileLabelSets() []struct {
	name   string
	labels map[string]string
} {
	return []struct {
		name   string
		labels map[string]string
	}{
		{"33 labels", numberedLabels(job.MaxLabels + 1)},
		{"the key GPU!", map[string]string{"GPU!": "a100"}},
		{"the key -gpu", map[string]string{"-gpu": "a100"}},
		{"a key of 64 bytes", map[string]string{strings.Repeat("k", job.MaxLabelKeyLength+1): "a100"}},
		{"a value of 64 bytes", map[string]string{"gpu": strings.Repeat("v", job.MaxLabelValueLength+1)}},
		{"an empty value", map[string]string{"gpu": ""}},
		{"a value with a control character", map[string]string{"gpu": "a100\x07FORGED"}},
	}
}

// TestStartRequiredLabelsService sends the required labels of a start
// directly to the service, with no HTTP layer, as if the decode of the
// handler failed.
//
// Defense in depth: the HTTP handler refuses the same sets. This test does not
// rely on it.
func TestStartRequiredLabelsService(t *testing.T) {
	t.Parallel()

	for _, tc := range hostileLabelSets() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkHostileLabels(t, tc.labels)
		})
	}
}

// checkHostileLabels sends the set labels to the service, with the actor ada
// and then with the actor bob. Each start gets ErrInvalid, with a text that
// does not repeat the key or the value, and no job is stored.
func checkHostileLabels(t *testing.T, labels map[string]string) {
	t.Helper()

	r := newRig(t)
	req := r.plan("k")
	req.RequiredLabels = labels

	_, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("Start = %v, want ErrInvalid", err)
	}

	for k, v := range labels {
		if len(k) >= 4 && strings.Contains(err.Error(), k) || len(v) >= 4 && strings.Contains(err.Error(), v) {
			t.Fatalf("Start = %q, want a text that does not repeat the key or the value", err)
		}
	}

	if len(r.store.creates) != 0 {
		t.Fatalf("Create calls = %d, want none", len(r.store.creates))
	}

	// The start checks refuse the labels before the unit and the
	// actions are read: bob holds no start action, and still gets
	// ErrInvalid, not a denial.
	_, err = r.svc.Start(t.Context(), actorOf("bob"), req)
	if !errors.Is(err, job.ErrInvalid) || errors.Is(err, identity.ErrDenied) {
		t.Fatalf("Start by bob = %v, want ErrInvalid before the actions are checked", err)
	}
}

// TestStartRequiredLabelsServiceAudit checks the audit change of a start with labels and of a start with none.
func TestStartRequiredLabelsServiceAudit(t *testing.T) {
	t.Parallel()

	t.Run("a valid start writes the change required-labels", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		req := r.plan("k")
		labels := map[string]string{"zone": "b", "gpu": "a100"}
		req.RequiredLabels = labels

		j, err := r.svc.Start(t.Context(), actorOf("ada"), req)
		if err != nil {
			t.Fatalf("Start = %v", err)
		}

		if !maps.Equal(j.Spec.RequiredLabels(), labels) {
			t.Fatalf("job labels = %v, want %v", j.Spec.RequiredLabels(), labels)
		}

		if got := startChange(t, r, "required-labels"); got != "gpu=a100,zone=b" {
			t.Fatalf("change required-labels = %q, want gpu=a100,zone=b", got)
		}
	})

	t.Run("a start with no labels writes no change required-labels", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)

		if _, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("k")); err != nil {
			t.Fatalf("Start = %v", err)
		}

		if got := startChange(t, r, "required-labels"); got != "" {
			t.Fatalf("change required-labels = %q, want none", got)
		}
	})
}

// TestStartRequiredLabelsServiceHash checks that two requests that differ only in labels have two request hashes.
func TestStartRequiredLabelsServiceHash(t *testing.T) {
	t.Parallel()

	t.Run("two requests that differ only in labels have two hashes", func(t *testing.T) {
		t.Parallel()

		hashes := map[string]string{}

		for name, labels := range map[string]map[string]string{
			"none":        nil,
			"one":         {"gpu": "a100"},
			"other value": {"gpu": "h100"},
			"two":         {"gpu": "a100", "zone": "b"},
			"other split": {"gpua": "100"},
			"other key":   {"zone": "a100"},
		} {
			r := newRig(t)
			req := r.plan("k")
			req.RequiredLabels = labels

			j, err := r.svc.Start(t.Context(), actorOf("ada"), req)
			if err != nil {
				t.Fatalf("Start with %s = %v", name, err)
			}

			if other, ok := hashes[j.RequestHash]; ok && other != name {
				t.Fatalf("labels %s and %s give one hash %q", name, other, j.RequestHash)
			}

			hashes[j.RequestHash] = name
		}
	})
}

// startChange returns the value of the change key in the audit entry of the
// one start of r, or "" when the entry has no such change.
func startChange(t *testing.T, r *rig, key string) string {
	t.Helper()

	if len(r.store.creates) != 1 || len(r.store.creates[0].entries) != 1 {
		t.Fatalf("Create calls = %d, want one call with one audit entry", len(r.store.creates))
	}

	for _, ch := range r.store.creates[0].entries[0].Changes {
		if ch.Key == key {
			return ch.New
		}
	}

	return ""
}
