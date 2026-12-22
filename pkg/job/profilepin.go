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
	// MaxProfileImports is the largest number of imports of one job, over all
	// its pins. An import that two pins share counts two times, because the row of
	// the job stores it two times.
	MaxProfileImports = 32 * MaxProfileRevisions
	// The prefixes of the stable IDs of a pin.
	pinAttachmentPrefix = "pat-"
	pinProfilePrefix    = "prf-"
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
// no authority, no stable object, or an import that the attached profile does
// not reach.
func NewProfilePin(p ProfilePinParams) (ProfilePin, error) {
	if !hasPinID(p.Attachment, pinAttachmentPrefix) || !hasPinID(p.Authority, ident.PrincipalPrefix) {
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

// CheckProfilePins refuses the pins of one job of unit that are over a limit,
// that name one attachment two times, or in which one import of one profile
// names two revisions. It refuses a pin whose object cannot cover the unit, and
// pins that are not in merge order: the namespace, then the collection, then
// the unit. It returns ErrInvalid.
//
// A pin of a collection is checked for its namespace only: a job does not hold
// the collection of its unit.
func CheckProfilePins(unit identity.Object, pins []ProfilePin) error {
	if err := checkPinCount(pins); err != nil {
		return err
	}

	if err := checkPinObjects(unit, pins); err != nil {
		return err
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

// checkPinCount checks the number of pins and of imports, before a check that
// reads each of them.
func checkPinCount(pins []ProfilePin) error {
	if len(pins) > MaxProfilePins {
		return fmt.Errorf("%w: a job holds at most %d profile attachments", ErrInvalid, MaxProfilePins)
	}

	imports := 0
	for i := range pins {
		imports += len(pins[i].p.Reads)
	}

	if imports > MaxProfileImports {
		return fmt.Errorf("%w: a job holds at most %d profile imports", ErrInvalid, MaxProfileImports)
	}

	return nil
}

// checkPinObjects checks that each pin can cover unit, and the merge order.
func checkPinObjects(unit identity.Object, pins []ProfilePin) error {
	last := rankNamespace

	for i := range pins {
		o := pins[i].p.Object
		if o.Namespace() != unit.Namespace() {
			return fmt.Errorf("%w: a profile pin is of another namespace than the job", ErrInvalid)
		}

		// The ID decides: a unit can have a new name since the attachment.
		if o.IsUnit() && (o.Tool() != unit.Tool() || o.UnitID() != unit.UnitID()) {
			return fmt.Errorf("%w: a profile pin is of another unit than the job", ErrInvalid)
		}

		rank := pinRank(o)
		if rank < last {
			return fmt.Errorf("%w: the profile pins are not in merge order", ErrInvalid)
		}

		last = rank
	}

	return nil
}

// The places of the kinds of object in the merge order.
const (
	rankNamespace = iota
	rankCollection
	rankUnit
)

// pinRank returns the place of the kind of o in the merge order.
func pinRank(o identity.Object) int {
	switch {
	case o.IsUnit():
		return rankUnit
	case o.IsCollection():
		return rankCollection
	default:
		return rankNamespace
	}
}

func (r ProfileRevision) check() error {
	if !hasPinID(r.ID, pinProfilePrefix) || !validPinText(r.Name) || r.Revision < 1 {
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

// checkPinReads checks that the root reaches each read, that no import is there
// two times, and that no profile imports itself through others.
func checkPinReads(root ProfileRevision, reads []ProfilePinRead) error {
	if len(reads) > MaxProfileImports {
		return fmt.Errorf("%w: a profile pin holds at most %d imports", ErrInvalid, MaxProfileImports)
	}

	seen := map[[2]string]bool{}
	targets := map[string][]string{}

	for i := range reads {
		r := &reads[i]
		if err := r.Target.check(); err != nil {
			return err
		}

		key := [2]string{r.By, r.Reference}
		if !validPinText(r.Reference) || seen[key] {
			return fmt.Errorf("%w: a profile pin holds each import once, with its reference", ErrInvalid)
		}

		seen[key] = true
		targets[r.By] = append(targets[r.By], r.Target.ID)
	}

	walk := pinWalk{targets: targets, open: map[string]bool{}, done: map[string]bool{}}
	if !walk.visit(root.ID) {
		return fmt.Errorf("%w: the imports of a profile pin make a cycle", ErrInvalid)
	}

	for by := range targets {
		if !walk.done[by] {
			return fmt.Errorf("%w: a profile pin holds an import that its profile does not reach", ErrInvalid)
		}
	}

	return nil
}

// pinWalk follows the imports of a pin. The depth is at most the number of its
// imports, which has a limit.
type pinWalk struct {
	targets map[string][]string
	open    map[string]bool
	done    map[string]bool
}

// visit marks each profile that id reaches, and reports whether it met no cycle.
func (w *pinWalk) visit(id string) bool {
	if w.done[id] {
		return true
	}

	if w.open[id] {
		return false
	}

	w.open[id] = true

	for _, target := range w.targets[id] {
		if !w.visit(target) {
			return false
		}
	}

	w.done[id] = true

	return true
}

// validPinID reports whether s is a stable ID. The IDs come from other
// packages, so only their common form is checked.
func validPinID(s string) bool { return ident.Valid(s, maxPinIDLength) }

// hasPinID reports whether s is a stable ID that starts with prefix. A name of a
// principal or of a profile is not one.
func hasPinID(s, prefix string) bool {
	return len(s) > len(prefix) && strings.HasPrefix(s, prefix) && validPinID(s)
}

// validPinText reports whether s is safe to show in the API and in a log.
func validPinText(s string) bool {
	return s != "" && len(s) <= maxPinTextBytes && utf8.ValidString(s) && !ident.HasHidden(s) &&
		strings.TrimSpace(s) == s
}
