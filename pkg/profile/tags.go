package profile

import (
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// TagName is the name of a revision tag: 1 to 63 characters of a-z, 0-9,
// ".", "_" and "-" that start with a letter, so a tag is never read as a
// revision number.
type TagName string

// TagLatest names the newest revision of a profile. Nobody moves or deletes
// it, and no store keeps it: the newest revision is Profile.Latest.
const TagLatest TagName = "latest"

// MaxTags is the largest number of tags of a profile, not counting latest.
const MaxTags = 32

// maxTagLength is the longest name of a revision tag.
const maxTagLength = 63

// tagLatest is TagLatest as text, as a document names it after "@".
const tagLatest = string(TagLatest)

// ParseTagName returns s as a tag name, or ErrInvalid. It accepts latest:
// the callers that change a tag refuse it.
func ParseTagName(s string) (TagName, error) {
	if !validTag(s) {
		return "", fmt.Errorf("%w: tag %q must have 1 to %d characters of a-z, 0-9, \".\", \"_\" and \"-\" "+
			"and start with a letter", ErrInvalid, s, maxTagLength)
	}

	return TagName(s), nil
}

// validTag reports whether s is a valid tag name.
func validTag(s string) bool {
	if s == "" || len(s) > maxTagLength || s[0] < 'a' || s[0] > 'z' {
		return false
	}

	return validSegment(s)
}

// Tag is one revision tag of a profile: the revision that it names, and who
// set it last and when.
type Tag struct {
	Name      TagName
	Revision  int
	UpdatedBy string
	UpdatedAt time.Time
}

// TagMove creates, moves or deletes one tag of a live profile. From is the
// revision that the tag names before the move, 0 when the tag does not exist.
// To is the revision that the tag names after it, 0 to delete the tag.
type TagMove struct {
	Namespace namespace.Name
	Profile   ID
	Name      TagName
	From      int
	To        int
	// By and At are who moves the tag and when.
	By string
	At time.Time
}

// Check refuses a move that no store may write: a tag name that is not valid,
// latest, a negative revision, or a move that changes nothing. It returns
// ErrInvalid.
func (m TagMove) Check() error {
	if _, err := ParseTagName(string(m.Name)); err != nil {
		return err
	}

	if m.Name == TagLatest {
		return fmt.Errorf("%w: nobody moves or deletes the tag latest", ErrInvalid)
	}

	if m.From < 0 || m.To < 0 || m.From == m.To {
		return fmt.Errorf("%w: a tag move names two different revisions of 0 or more", ErrInvalid)
	}

	if m.By == "" || m.At.IsZero() {
		return fmt.Errorf("%w: a tag move names who moves it and when", ErrInvalid)
	}

	return nil
}
