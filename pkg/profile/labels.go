package profile

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// MaxLabels is the largest number of labels of a profile.
const MaxLabels = 32

// Label is one key and value on a profile, for views, filters and search. A
// label grants nothing. A key and a value follow the rules of a label of a
// unit (inventory.ValidLabelKey and inventory.ValidLabelValue).
type Label struct {
	Key   string
	Value string
}

// LabelKey is one label key of the live profiles of a namespace, with each of
// its values, in order.
type LabelKey struct {
	Key    string
	Values []string
}

// LabelChange replaces the labels of a live profile. Before is the set that
// the caller read: the store writes only when the profile still holds it.
type LabelChange struct {
	Namespace namespace.Name
	Profile   ID
	Before    []Label
	After     []Label
}

// CheckLabels refuses a set of labels that no store may write. It returns
// ErrLimit for more than MaxLabels labels, and ErrInvalid for a key or a value
// that breaks the label rules, a key that is twice in the set, or a set that
// is not in key order.
func CheckLabels(labels []Label) error {
	if len(labels) > MaxLabels {
		return fmt.Errorf("%w: a profile has at most %d labels, not %d", ErrLimit, MaxLabels, len(labels))
	}

	for i, l := range labels {
		if !inventory.ValidLabelKey(l.Key) {
			return fmt.Errorf("%w: label key %q must have 1 to %d letters, digits and . _ : / -", ErrInvalid, l.Key,
				inventory.MaxLabelKeyLen)
		}

		if !inventory.ValidLabelValue(l.Value) {
			return fmt.Errorf("%w: the value of label %s must have 0 to %d letters, digits and . _ : / -",
				ErrInvalid, l.Key, inventory.MaxLabelValueLen)
		}

		if i > 0 && labels[i-1].Key >= l.Key {
			return fmt.Errorf("%w: the labels must be in key order, each key once", ErrInvalid)
		}
	}

	return nil
}

// Check refuses a change that no store may write: labels that CheckLabels
// refuses before or after. It returns ErrInvalid or ErrLimit.
func (c LabelChange) Check() error {
	if err := CheckLabels(c.Before); err != nil {
		return fmt.Errorf("labels before: %w", err)
	}

	return CheckLabels(c.After)
}
