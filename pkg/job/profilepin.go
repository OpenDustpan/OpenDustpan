package job

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Limits of the profile pins of one job.
const (
	// MaxProfileRevisions is the largest number of profile revisions of one
	// job, over all its pins.
	MaxProfileRevisions = 64
	// MaxProfilePins is the largest number of pins of one job: 20 for the
	// namespace, 20 for the collection and 20 for the unit.
	MaxProfilePins = 60
	// maxPinTextBytes is the longest name or reference of a pin.
	maxPinTextBytes = 512
	// maxPinIDLength is the longest stable ID of a pin.
	maxPinIDLength = 64
	// maxPinReads is the largest number of imports of one pin: 32 imports in
	// each revision.
	maxPinReads = 32 * MaxProfileRevisions
)

// ProfileRevision is one revision of one profile. Name is the name at the start
// of the job, for people only: each read uses the ID.
type ProfileRevision struct {
	ID       string
	Name     string
	Revision int
}

// ProfilePinRead is one import of a profile. By is the ID of the profile that
// holds the import, and Reference is the import as its document names it.
type ProfilePinRead struct {
	By        string
	Reference string
	Target    ProfileRevision
}

// ProfilePinParams are the parts of a ProfilePin.
type ProfilePinParams struct {
	// Attachment is the ID of the profile attachment.
	Attachment string
	// Authority is the stable ID of the principal whose grants open the profile.
	Authority string
	// Object is the object of the attachment, with its stable ID.
	Object identity.Object
	Root   ProfileRevision
	Reads  []ProfilePinRead
}

// ProfilePin is one attached profile of a job at fixed revisions. The server
// sets it at the start of the job. Only NewProfilePin makes a valid one.
type ProfilePin struct {
	p ProfilePinParams
}

// NewProfilePin returns a pin, or ErrInvalid for one that names no attachment,
// no authority, no stable object, or a revision that no part of the pin reads.
func NewProfilePin(p ProfilePinParams) (ProfilePin, error) {
	if !validPinID(p.Attachment) || !validPinID(p.Authority) {
		return ProfilePin{}, fmt.Errorf(
			"%w: a profile pin needs the ID of its attachment and of its authority",
			ErrInvalid,
		)
	}

	if err := checkPinObject(p.Object); err != nil {
		return ProfilePin{}, err
	}

	if err := p.Root.check(); err != nil {
		return ProfilePin{}, err
	}

	if err := checkPinReads(p.Root, p.Reads); err != nil {
		return ProfilePin{}, err
	}

	p.Reads = slices.Clone(p.Reads)

	return ProfilePin{p: p}, nil
}

// Params returns the parts of the pin.
func (p ProfilePin) Params() ProfilePinParams {
	out := p.p
	out.Reads = slices.Clone(out.Reads)

	return out
}

// Revisions returns each profile revision of the pin, each once, the attached
// one first.
func (p ProfilePin) Revisions() []ProfileRevision {
	out := []ProfileRevision{p.p.Root}

	for i := range p.p.Reads {
		if t := p.p.Reads[i].Target; !slices.Contains(out, t) {
			out = append(out, t)
		}
	}

	return out
}

// CheckProfilePins refuses the pins of one job that are over a limit, that name
// one attachment two times, or in which one import of one profile names two
// revisions. It returns ErrInvalid.
func CheckProfilePins(pins []ProfilePin) error {
	if len(pins) > MaxProfilePins {
		return fmt.Errorf("%w: a job holds at most %d profile attachments", ErrInvalid, MaxProfilePins)
	}

	attachments := map[string]bool{}
	revisions := map[ProfileRevision]bool{}
	imports := map[[2]string]ProfileRevision{}

	for i := range pins {
		p := &pins[i].p
		if p.Attachment == "" || attachments[p.Attachment] {
			return fmt.Errorf("%w: a job holds each profile attachment once", ErrInvalid)
		}

		attachments[p.Attachment] = true

		for _, r := range pins[i].Revisions() {
			revisions[r] = true
		}

		for _, r := range p.Reads {
			key := [2]string{r.By, r.Reference}
			if other, found := imports[key]; found && other != r.Target {
				return fmt.Errorf("%w: one import of profile %s names two revisions", ErrInvalid, r.By)
			}

			imports[key] = r.Target
		}
	}

	if len(revisions) > MaxProfileRevisions {
		return fmt.Errorf("%w: a job holds at most %d profile revisions", ErrInvalid, MaxProfileRevisions)
	}

	return nil
}

func (r ProfileRevision) check() error {
	if !validPinID(r.ID) || !validPinText(r.Name) || r.Revision < 1 {
		return fmt.Errorf("%w: a profile pin needs the ID, the name and the revision of each profile", ErrInvalid)
	}

	return nil
}

// checkPinObject checks that o is a namespace, or a collection or a unit with
// its stable ID.
func checkPinObject(o identity.Object) error {
	switch {
	case o.IsNamespace():
		return nil
	case o.IsUnit() && validPinID(o.UnitID()), o.IsCollection() && validPinID(o.CollectionID()):
		return nil
	default:
		return fmt.Errorf(
			"%w: a profile pin needs a namespace, or a collection or a unit with its stable ID",
			ErrInvalid,
		)
	}
}

// checkPinReads checks that each read belongs to the root or to the target of
// another read, and that no import is there two times.
func checkPinReads(root ProfileRevision, reads []ProfilePinRead) error {
	if len(reads) > maxPinReads {
		return fmt.Errorf("%w: a profile pin holds at most %d imports", ErrInvalid, maxPinReads)
	}

	known := map[string]bool{root.ID: true}
	for i := range reads {
		known[reads[i].Target.ID] = true
	}

	seen := map[[2]string]bool{}

	for i := range reads {
		r := &reads[i]
		if err := r.Target.check(); err != nil {
			return err
		}

		key := [2]string{r.By, r.Reference}
		if !validPinText(r.Reference) || !known[r.By] || seen[key] {
			return fmt.Errorf("%w: a profile pin holds an import that no profile of the pin names once", ErrInvalid)
		}

		seen[key] = true
	}

	return nil
}

// validPinID reports whether s is a stable ID. The IDs come from other
// packages, so only their common form is checked.
func validPinID(s string) bool { return ident.Valid(s, maxPinIDLength) }

// validPinText reports whether s is safe to show in the API and in a log.
func validPinText(s string) bool {
	return s != "" && len(s) <= maxPinTextBytes && utf8.ValidString(s) && !ident.HasHidden(s) &&
		strings.TrimSpace(s) == s
}
