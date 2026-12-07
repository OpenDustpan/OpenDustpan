package jobstore_test

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/job"
)

// storedLabels is the member of the required labels in a body.
const storedLabels = `"requiredLabels":{"region":"eu-west"}`

// TestBodyKeepsTheRequiredLabels proves that the body keeps the required
// labels of a job, and that a job with none has no member.
func TestBodyKeepsTheRequiredLabels(t *testing.T) {
	t.Parallel()

	want := map[string]string{"region": "eu-west", "gpu": "yes"}

	j := fullJob(t)

	spec, err := j.Spec.WithRequiredLabels(want)
	if err != nil {
		t.Fatalf("WithRequiredLabels = %v", err)
	}

	j.Spec = spec

	body, err := jobstore.EncodeJobBody(&j)
	if err != nil {
		t.Fatalf("EncodeBody = %v", err)
	}

	var got job.Job

	err = jobstore.DecodeJobBody(body, &got)
	if err != nil {
		t.Fatalf("DecodeBody = %v", err)
	}

	if !maps.Equal(got.Spec.RequiredLabels(), want) {
		t.Fatalf("required labels = %v, want %v", got.Spec.RequiredLabels(), want)
	}

	plain := fullJob(t)

	body, err = jobstore.EncodeJobBody(&plain)
	if err != nil {
		t.Fatalf("EncodeBody = %v", err)
	}

	if strings.Contains(body, "requiredLabels") {
		t.Fatalf("body of a job with no required labels = %s, want no requiredLabels member", body)
	}
}

// TestBodyRefusesRequiredLabelsThatAreNotValid sends a stored body with
// labels that no start allows directly to the decoder, as if the check of the
// spec failed: the row is damaged, and the reason names the kind only.
//
// Defense in depth: the spec checks the labels at the start. This check does
// not rely on it.
func TestBodyRefusesRequiredLabelsThatAreNotValid(t *testing.T) {
	t.Parallel()

	j := fullJob(t)

	spec, err := j.Spec.WithRequiredLabels(map[string]string{"region": "eu-west"})
	if err != nil {
		t.Fatalf("WithRequiredLabels = %v", err)
	}

	j.Spec = spec

	body, err := jobstore.EncodeJobBody(&j)
	if err != nil {
		t.Fatalf("EncodeBody = %v", err)
	}

	for name, member := range map[string]string{
		"an uppercase key":       `"requiredLabels":{"REGION":"eu-west"}`,
		"an empty key":           `"requiredLabels":{"":"eu-west"}`,
		"a value with a newline": `"requiredLabels":{"region":"eu\nFORGED"}`,
		"a value with U+202E":    `"requiredLabels":{"region":"eu` + string(rune(0x202e)) + `FORGED"}`,
	} {
		damaged := strings.Replace(body, storedLabels, member, 1)
		if damaged == body {
			t.Fatal("the body has no requiredLabels member to replace")
		}

		var got job.Job

		decodeErr := jobstore.DecodeJobBody(damaged, &got)
		if decodeErr == nil {
			t.Fatalf("DecodeBody with %s = nil, want an error", name)
		}

		if reason := jobstore.DamageReason(decodeErr); strings.Contains(reason, "FORGED") || reason == "" {
			t.Fatalf("DamageReason with %s = %q, want the kind only", name, reason)
		}

		if errors.Is(decodeErr, job.ErrInvalid) {
			t.Fatalf("DecodeBody with %s = %v, want a damage, not a request error", name, decodeErr)
		}
	}
}
