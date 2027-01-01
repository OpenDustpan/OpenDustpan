package profile

import (
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Retraction is the record of a retracted revision: the revision that took
// its tags, why, who retracted it and when. Replacement is 0 when no other
// revision of the profile could be used at a restore: only a restore stores
// such a record, and Retract.Check refuses one.
type Retraction struct {
	Replacement int
	Reason      string
	By          string
	At          time.Time
}

// Retract marks the revision Number of a live profile as retracted, and moves
// each of its tags to Replacement. Latest is the newest revision that the
// caller read, and Tags the tags that name Number, in name order: the store
// writes only when both still hold.
type Retract struct {
	Namespace namespace.Name
	Profile   ID
	Number    int
	Latest    int
	Tags      []TagName
	Record    Retraction
}

// Check refuses a retract that no store may write: a number below 1, a
// replacement that is the revision itself or below 1, the newest revision,
// tags that are not valid names or not in order, a reason that is empty or
// not valid, or no author or time. It returns ErrInvalid.
func (r Retract) Check() error {
	if r.Number < 1 || r.Record.Replacement < 1 || r.Record.Replacement == r.Number {
		return fmt.Errorf("%w: a retract names a revision and another revision that replaces it", ErrInvalid)
	}

	if r.Number >= r.Latest {
		return fmt.Errorf("%w: revision %d is the newest revision: latest is never retracted, so roll back first",
			ErrInvalid, r.Number)
	}

	if r.Record.Reason == "" {
		return fmt.Errorf("%w: a retract needs a reason", ErrInvalid)
	}

	if err := audit.ValidateReason(r.Record.Reason); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if r.Record.By == "" || r.Record.At.IsZero() {
		return fmt.Errorf("%w: a retract names who retracts and when", ErrInvalid)
	}

	return checkRetractTags(r.Tags)
}

// checkRetractTags refuses tags of a retract that are not valid names, that
// hold latest, or that are not in name order.
func checkRetractTags(tags []TagName) error {
	for i, name := range tags {
		if !validTag(string(name)) || name == TagLatest {
			return fmt.Errorf("%w: tag %q cannot move", ErrInvalid, name)
		}

		if i > 0 && tags[i-1] >= name {
			return fmt.Errorf("%w: the tags must be in name order, each once", ErrInvalid)
		}
	}

	return nil
}

// tagNames returns the names of tags that name the revision number, in name
// order.
func tagNames(tags []Tag, number int) []TagName {
	var out []TagName

	for _, t := range tags {
		if t.Revision == number {
			out = append(out, t.Name)
		}
	}

	slices.Sort(out)

	return out
}
