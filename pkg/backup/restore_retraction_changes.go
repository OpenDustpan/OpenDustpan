package backup

import (
	"slices"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/profile"
)

// The actions of the audit entries that a restore writes for the profile
// revisions that somebody retracted after the backup. The server acts on its
// own here. Each entry names one revision, never its document.
const (
	// ActionKeptRevisionRetracted is the action of the entry of a revision that
	// the backup holds with no retraction and that the restore leaves retracted.
	ActionKeptRevisionRetracted = "restore:keep-revision-retracted"
	// ActionLeftRevisionOpen is the action of the entry of a revision that was
	// retracted before the restore and that is not retracted after it, because
	// the backup holds another document with the same number.
	ActionLeftRevisionOpen = "restore:leave-revision-open"
)

// MaxReportedRetractions bounds the revisions that RetractionChanges names. The
// counts cover all of them, and each one has an audit entry.
const MaxReportedRetractions = 100

// RetractionChanges is what a swap did with the profile revisions that somebody
// retracted after the backup, for the answer of the restore. The data before
// the swap only takes access away: it never opens a revision.
type RetractionChanges struct {
	// Kept is the count of the revisions that the swap left retracted.
	Kept int64 `json:"kept"`
	// ChangedReplacements is the count of the revisions of Kept that have
	// another replacement than before the swap, or none.
	ChangedReplacements int64 `json:"changedReplacements"`
	// RefusedTags is the count of the tags that name a revision of Kept. The
	// server refuses each one until a person moves it.
	RefusedTags int64 `json:"refusedTags"`
	// OtherDocuments is the count of the revisions that the swap did not
	// retract, because the backup holds another document with the same number.
	OtherDocuments int64 `json:"otherDocuments"`
	// Revisions names the first MaxReportedRetractions revisions. The ones of
	// OtherDocuments come first.
	Revisions []RetractionChange `json:"revisions,omitempty"`
}

// RetractionChange is what a swap did with one retracted profile revision.
type RetractionChange struct {
	// Namespace and Profile are the names in the backup, and ProfileID is the
	// ID of the profile.
	Namespace string `json:"namespace"`
	ProfileID string `json:"profile"`
	Profile   string `json:"profileName"`
	Revision  int64  `json:"revision"`
	// RevisionBefore is the number that the same document had before the swap,
	// or 0 when the number is the same.
	RevisionBefore int64 `json:"revisionBefore,omitempty"`
	// Retracted is false for a revision of OtherDocuments.
	Retracted bool `json:"retracted"`
	// Newest is true when the revision is the newest one of the profile, so
	// each open of the profile reads it.
	Newest bool `json:"newest"`
	// Replacement is the replacement after the swap, or 0 when no revision of
	// the profile is left that is not retracted.
	Replacement int64 `json:"replacement,omitempty"`
	// ReplacementChanged is true when Replacement differs from
	// ReplacementBefore, the replacement before the swap, or 0 for none.
	ReplacementChanged bool  `json:"replacementChanged"`
	ReplacementBefore  int64 `json:"replacementBefore,omitempty"`
	// Tags holds the first profile.MaxTags tags that name the revision. The
	// server refuses each one.
	Tags []string `json:"tags,omitempty"`
}

// Empty reports whether the swap found no such revision.
func (c RetractionChanges) Empty() bool { return c.Kept == 0 && c.OtherDocuments == 0 }

// maxRetractionText bounds a name and an ID of a RetractionChange.
const maxRetractionText = 256

// valid reports whether a stored record can be shown: no count is negative, no
// list is over its bound, and no text is too long or holds a hidden
// character.
func (c RetractionChanges) valid() bool {
	return min(c.Kept, c.ChangedReplacements, c.RefusedTags, c.OtherDocuments) >= 0 &&
		len(c.Revisions) <= MaxReportedRetractions &&
		!slices.ContainsFunc(c.Revisions, func(r RetractionChange) bool { return !r.valid() })
}

func (r RetractionChange) valid() bool {
	texts := append([]string{r.Namespace, r.ProfileID, r.Profile}, r.Tags...)

	return min(r.Revision, r.RevisionBefore, r.Replacement, r.ReplacementBefore) >= 0 &&
		len(r.Tags) <= profile.MaxTags &&
		!slices.ContainsFunc(texts, func(s string) bool { return len(s) > maxRetractionText || ident.HasHidden(s) })
}
