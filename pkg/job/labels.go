package job

import (
	"maps"

	"opendustpan.org/opendustpan/pkg/durable"
)

// Limits of the required labels of a job.
const (
	// MaxLabels bounds the required labels of a job. It is the bound of the
	// labels of a durable operation, so that each valid set fits a claim.
	MaxLabels = durable.MaxLabels
	// MaxLabelKeyLength bounds the bytes of a label key.
	MaxLabelKeyLength = 63
	// MaxLabelValueLength bounds the bytes of a label value.
	MaxLabelValueLength = 63
)

// WithRequiredLabels returns a copy of s with the required labels of the
// job. A runner claims a phase of the job only when the runner holds each
// label with the same value: the match is exact, and the runner can hold
// more labels. The store of jobs gives the labels to the durable operation of
// each phase. It returns the error of ValidateRequiredLabels, which wraps
// ErrInvalid, and s unchanged, for a set that is not valid. A nil or empty
// map requires no label.
func (s *Spec) WithRequiredLabels(labels map[string]string) (Spec, error) {
	out := *s

	err := ValidateRequiredLabels(labels)
	if err != nil {
		return out, err
	}

	out.requiredLabels = nil
	if len(labels) > 0 {
		out.requiredLabels = maps.Clone(labels)
	}

	return out, nil
}

// RequiredLabels returns a copy of the required labels of the job, or nil
// when the job requires no label.
func (s *Spec) RequiredLabels() map[string]string {
	if len(s.requiredLabels) == 0 {
		return nil
	}

	return maps.Clone(s.requiredLabels)
}

// MissingLabels returns each required label of s that no runner of runners
// reports with the same value. runners holds the labels of each runner of
// the pool of the job. It returns nil when a runner holds each required
// label, and nil for a spec with no required labels.
func (s *Spec) MissingLabels(runners []map[string]string) map[string]string {
	var missing map[string]string

	for k, v := range s.requiredLabels {
		reported := false

		for _, r := range runners {
			if got, ok := r[k]; ok && got == v {
				reported = true

				break
			}
		}

		if !reported {
			if missing == nil {
				missing = map[string]string{}
			}

			missing[k] = v
		}
	}

	return missing
}
