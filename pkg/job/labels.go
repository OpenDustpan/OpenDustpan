package job

import (
	"fmt"
	"maps"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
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
	MaxLabelValueLength = 255
)

// ValidLabelKey reports whether k is a valid label key: 1 to
// MaxLabelKeyLength bytes of lowercase ASCII letters, digits, '.', '_', '/'
// and '-', that start with a letter or a digit.
func ValidLabelKey(k string) bool {
	if k == "" || len(k) > MaxLabelKeyLength {
		return false
	}

	for i := range len(k) {
		if !lowerAlnum(k[i]) && (i == 0 || !strings.ContainsRune("._/-", rune(k[i]))) {
			return false
		}
	}

	return true
}

// lowerAlnum reports whether c is a lowercase ASCII letter or a digit.
func lowerAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

// ValidLabelValue reports whether v is a valid label value: at most
// MaxLabelValueLength bytes of UTF-8 text with no control or hidden
// character. A value can be empty.
func ValidLabelValue(v string) bool {
	return len(v) <= MaxLabelValueLength && utf8.ValidString(v) && !ident.HasHidden(v)
}

// WithRequiredLabels returns a copy of s with the required labels of the
// job. A runner claims a phase of the job only when the runner holds each
// label with the same value: the match is exact, and the runner can hold
// more labels. The store of jobs gives the labels to the durable operation of
// each phase. It returns an error that wraps ErrInvalid, and s unchanged, for
// more than MaxLabels labels, a key that ValidLabelKey refuses or a value that
// ValidLabelValue refuses. A nil or empty map requires no label.
func (s *Spec) WithRequiredLabels(labels map[string]string) (Spec, error) {
	out := *s

	if len(labels) > MaxLabels {
		return out, fmt.Errorf("%w: a job has at most %d required labels", ErrInvalid, MaxLabels)
	}

	for k, v := range labels {
		if !ValidLabelKey(k) {
			return out, fmt.Errorf("%w: a label key must be 1 to %d lowercase letters, digits, '.', '_', '/' "+
				"and '-', and start with a letter or a digit", ErrInvalid, MaxLabelKeyLength)
		}

		if !ValidLabelValue(v) {
			return out, fmt.Errorf("%w: the value of label %s must be at most %d bytes of text with no control "+
				"character", ErrInvalid, k, MaxLabelValueLength)
		}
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
