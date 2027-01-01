// Package profilecarry holds the rule of a restore swap for the retracted
// profile revisions, and the SQL text that both dialects run for it.
//
// The profiles and their revisions come from the backup. A person retracts a
// revision to close it, for example after a secret went into a plain value. A
// revision that somebody retracted after the backup must not open again, so
// the swap brings the retraction over from the data before it.
//
// The number of a revision is not enough: after an earlier restore, the same
// number can name another document. So the swap looks for the document of the
// retracted revision, or its digest, in each revision of the profile in the
// backup, and retracts each match. A revision that has the same number and the
// same document in the data before the swap follows its own row there, so it
// stays open when it was open. When the number names another document in the
// backup, the swap does not retract that document, and the result names the
// revision.
//
// The swap moves no tag. A tag that names a revision that the swap closes is
// refused until a person moves it, because a move can change where secrets go,
// and a person needs a permission for that.
package profilecarry

import (
	"slices"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// profileKey names one profile.
type profileKey struct{ namespace, id string }

// revisionKey names one revision of a profile.
type revisionKey struct {
	profile profileKey
	number  int64
}

// Candidate is one revision that the backup holds with no retraction and that a
// retraction of the data before the swap is about.
type Candidate struct {
	// NamespaceID and ProfileID are the IDs of the namespace and the profile,
	// and Number is the number of the revision in the backup.
	NamespaceID, ProfileID string
	Number                 int64
	// Before is the number of the retracted revision before the swap. It
	// differs from Number when the backup holds the document under another
	// number.
	Before int64
	// Namespace and Profile are the names in the backup.
	Namespace, Profile string
	// Latest is the newest revision of the profile in the backup.
	Latest int64
	// Replacement is the replacement before the swap, or 0 for none.
	Replacement int64
	// SameDocument is true when both sides hold the same document.
	SameDocument bool
}

func (c Candidate) key() profileKey { return profileKey{namespace: c.NamespaceID, id: c.ProfileID} }

// Revision is one revision of the backup, of a profile with a retraction in
// the data before the swap.
type Revision struct {
	NamespaceID, ProfileID string
	Number                 int64
	// Retracted is true when the backup holds a retraction of it.
	Retracted bool
}

// Tag is one tag of the backup, of such a profile.
type Tag struct {
	NamespaceID, ProfileID string
	Name                   string
	Number                 int64
}

// Input is what the swap reads. Each list is in the order of its key, so the
// result does not depend on the store.
type Input struct {
	Candidates []Candidate
	Revisions  []Revision
	Tags       []Tag
}

// Copy is one retraction that the swap copies into the restored rows.
type Copy struct {
	NamespaceID, ProfileID string
	// Number is the number after the swap, and Before the one before it.
	Number, Before int64
	// Replacement is the replacement that the copy names, or 0 for none.
	Replacement int64
}

// Plan is what the swap writes.
type Plan struct {
	Copies []Copy
	// Changes holds one record for each candidate, for the audit log.
	Changes []Change
	// Counts holds the counts and the first records, for the result.
	Counts backup.RetractionChanges
}

// usable holds the numbers of the revisions of a profile that are not
// retracted after the swap, in order.
type usable map[profileKey][]int64

// usableOf returns the revisions of in that a person can use after the swap:
// neither the backup nor the swap retracts them.
func usableOf(in Input) usable {
	closed := make(map[revisionKey]bool, len(in.Candidates))

	for i := range in.Candidates {
		if c := &in.Candidates[i]; c.SameDocument {
			closed[revisionKey{profile: c.key(), number: c.Number}] = true
		}
	}

	out := usable{}

	for _, r := range in.Revisions {
		key := profileKey{namespace: r.NamespaceID, id: r.ProfileID}
		if !r.Retracted && !closed[revisionKey{profile: key, number: r.Number}] {
			out[key] = append(out[key], r.Number)
		}
	}

	return out
}

// replacement returns the replacement of c: the one before the swap when a
// person can use it, else the newest earlier revision that a person can use,
// else the newest one. It returns 0 when no revision is left. When the number
// of c changed, the number before the swap can name another document, so the old
// replacement does not count.
func (u usable) replacement(c Candidate) int64 {
	numbers := u[c.key()]
	if c.Number == c.Before && slices.Contains(numbers, c.Replacement) {
		return c.Replacement
	}

	var out int64

	for _, n := range numbers {
		if n < c.Number || out == 0 || out > c.Number {
			out = n
		}
	}

	return out
}

// Decide returns the plan of in.
func Decide(in Input) Plan {
	var (
		p     Plan
		left  = usableOf(in)
		found = make([]Change, 0, len(in.Candidates))
	)

	for _, c := range in.Candidates {
		change := changeOf(c)

		if !c.SameDocument {
			p.Counts.OtherDocuments++

			found = append(found, change)

			continue
		}

		change.Retracted = true
		change.Replacement = left.replacement(c)

		if change.Replacement != c.Replacement {
			change.ReplacementChanged = true
			p.Counts.ChangedReplacements++
		}

		tags := tagsOf(in.Tags, c)
		change.Tags = tags[:min(len(tags), profile.MaxTags)]
		p.Counts.Kept++
		p.Counts.RefusedTags += int64(len(tags))
		p.Copies = append(p.Copies, Copy{
			NamespaceID: c.NamespaceID, ProfileID: c.ProfileID, Number: c.Number, Before: c.Before,
			Replacement: change.Replacement,
		})

		found = append(found, change)
	}

	p.Changes = found
	p.Counts.Revisions = reported(found)

	return p
}

// changeOf returns the record of c with no decision.
func changeOf(c Candidate) Change {
	before := c.Before
	if before == c.Number {
		before = 0
	}

	return Change{
		Namespace: knownNamespace(c.Namespace), ProfileID: c.ProfileID, Profile: knownProfile(c.Profile),
		Revision: c.Number, RevisionBefore: before, Retracted: false, Newest: c.Number == c.Latest, Replacement: 0,
		ReplacementChanged: false, ReplacementBefore: c.Replacement, Tags: nil,
		NamespaceID: c.NamespaceID,
	}
}

// reported returns the first backup.MaxReportedRetractions records of found.
// The open revisions come first, because a person must act on them.
func reported(found []Change) []backup.RetractionChange {
	var out []backup.RetractionChange

	for _, retracted := range []bool{false, true} {
		for i := range found {
			if found[i].Retracted == retracted && len(out) < backup.MaxReportedRetractions {
				out = append(out, found[i].RetractionChange)
			}
		}
	}

	return out
}

// tagsOf returns the names of the tags that name the revision of c, in order. A name
// that is not valid is replaced, see knownTag.
func tagsOf(tags []Tag, c Candidate) []string {
	var out []string

	for _, t := range tags {
		if t.NamespaceID == c.NamespaceID && t.ProfileID == c.ProfileID && t.Number == c.Number {
			out = append(out, knownTag(t.Name))
		}
	}

	slices.Sort(out)

	return out
}

// unknownName stands for a name that is not valid.
const unknownName = "(name not valid)"

// knownNamespace returns name when it is a valid name of a namespace.
//
// Defense in depth: the import of a backup checks its rows too. This check and
// the two below stay so that a name with a line break or a control character
// reaches no audit entry and no terminal. They do not rely on the import, and
// they do not stop the restore: the retraction still comes over.
func knownNamespace(name string) string {
	if _, err := namespace.ParseName(name); err != nil {
		return unknownName
	}

	return name
}

func knownProfile(name string) string {
	if _, err := profile.ParseName(name); err != nil {
		return unknownName
	}

	return name
}

func knownTag(name string) string {
	if _, err := profile.ParseTagName(name); err != nil {
		return unknownName
	}

	return name
}
