package codec

import (
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// ProfileAttachmentRow is the column representation of a profile attachment,
// with the names that the stable ID of its object has now. Both dialects
// generate the same fields, so a row converts with ProfileAttachmentRow(row).
type ProfileAttachmentRow struct {
	ID             string
	ProfileID      string
	ObjectKind     string
	ObjectID       string
	Tag            string
	Position       int64
	AuthorityID    string
	CreatedBy      string
	CreatedAtMs    int64
	Version        int64
	UnitTool       string
	UnitName       string
	CollectionName string
}

// ProfileAttachmentFromRow decodes an attachment row of the namespace ns. A
// row that fails the rules of profile.NewAttachment, or whose object has no
// name, is an error that wraps profile.ErrInvalid. A caller returns the error
// and never leaves out the row: a job must not run without a profile that its
// unit names.
func ProfileAttachmentFromRow(ns namespace.Name, r ProfileAttachmentRow) (profile.Attachment, error) {
	object, err := attachmentObject(ns, r)
	if err != nil {
		return profile.Attachment{}, fmt.Errorf("stored attachment %q, version %d: %w", r.ID, r.Version, err)
	}

	// Defense in depth: the CHECK constraints of the table refuse a row of the
	// wrong shape, and each write takes a checked Attachment. This check stays
	// so that a row of another version or a restored backup fails closed.
	a, err := profile.NewAttachment(profile.AttachmentParams{
		ID: profile.AttachmentID(r.ID), Profile: profile.ID(r.ProfileID), Object: object,
		Tag: profile.TagName(r.Tag), Position: int(r.Position), Authority: r.AuthorityID, CreatedBy: r.CreatedBy,
		CreatedAt: FromMillis(r.CreatedAtMs), Version: int(r.Version),
	})
	if err != nil {
		return profile.Attachment{}, fmt.Errorf("stored attachment %q, version %d: %w", r.ID, r.Version, err)
	}

	return a, nil
}

// ProfileAttachmentsOfUnit decodes the rows of the read of one unit. convert returns
// the row, and false for the one row of a unit that has no attachment. No row means
// that there is no such unit, which is profile.ErrUnknownObject.
func ProfileAttachmentsOfUnit[R any](
	unit identity.Object, rows []R, convert func(R) (ProfileAttachmentRow, bool),
) ([]profile.Attachment, error) {
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: %s", profile.ErrUnknownObject, unit)
	}

	found := make([]ProfileAttachmentRow, 0, len(rows))

	for i := range rows {
		if row, attached := convert(rows[i]); attached {
			found = append(found, row)
		}
	}

	return ProfileAttachmentsFromRows(unit.Namespace(), found,
		func(r ProfileAttachmentRow) ProfileAttachmentRow { return r })
}

// ProfileAttachmentsFromRows decodes the rows of a list with convert. A row that
// fails its checks fails the list.
func ProfileAttachmentsFromRows[R any](
	ns namespace.Name, rows []R, convert func(R) ProfileAttachmentRow,
) ([]profile.Attachment, error) {
	out := make([]profile.Attachment, 0, len(rows))
	seen := make(map[profile.AttachmentID]bool, len(rows))

	for i := range rows {
		a, err := ProfileAttachmentFromRow(ns, convert(rows[i]))
		if err != nil {
			return nil, err
		}

		// Defense in depth: a stable ID names one unit, so the joins of the
		// query give one row for each attachment. This check stays so that two
		// units with one ID, for example from a restored backup, fail closed.
		if seen[a.ID()] {
			return nil, fmt.Errorf("%w: stored attachment %q names more than one object", profile.ErrInvalid, a.ID())
		}

		seen[a.ID()] = true

		out = append(out, a)
	}

	return out, nil
}

// ProfileAttachmentPage decodes the first limit rows of a page with convert. The
// caller reads one row more than limit, because two rows of one attachment can
// be on both sides of the end of the page.
func ProfileAttachmentPage[R any](
	ns namespace.Name, rows []R, limit int, convert func(R) ProfileAttachmentRow,
) ([]profile.Attachment, error) {
	if limit > 0 && len(rows) > limit {
		last, next := convert(rows[limit-1]).ID, convert(rows[limit]).ID
		if last == next {
			return nil, fmt.Errorf("%w: stored attachment %q names more than one object", profile.ErrInvalid, last)
		}

		rows = rows[:limit]
	}

	return ProfileAttachmentsFromRows(ns, rows, convert)
}

// AttachedObjects returns the objects of the rows that decode. A delete of the
// profile is refused for a damaged row too, so the caller counts each row.
func AttachedObjects[R any](
	ns namespace.Name, rows []R, convert func(R) ProfileAttachmentRow,
) []identity.Object {
	out := make([]identity.Object, 0, len(rows))

	for i := range rows {
		a, err := ProfileAttachmentFromRow(ns, convert(rows[i]))
		if err == nil && !slices.Contains(out, a.Object()) {
			out = append(out, a.Object())
		}
	}

	return out
}

func attachmentObject(ns namespace.Name, r ProfileAttachmentRow) (identity.Object, error) {
	switch profile.AttachmentKind(r.ObjectKind) {
	case profile.AttachmentNamespace:
		return identity.NamespaceObject(ns), nil
	case profile.AttachmentCollection:
		if r.CollectionName == "" {
			return identity.Object{}, fmt.Errorf("%w: collection %q does not exist", profile.ErrInvalid, r.ObjectID)
		}

		return identity.CollectionObject(ns, r.CollectionName).WithCollectionID(r.ObjectID), nil
	case profile.AttachmentUnit:
		if r.UnitName == "" {
			return identity.Object{}, fmt.Errorf("%w: unit %q does not exist", profile.ErrInvalid, r.ObjectID)
		}

		o, err := identity.UnitObject(r.UnitTool, ns, r.UnitName)
		if err != nil {
			return identity.Object{}, fmt.Errorf("%w: unit %q: %w", profile.ErrInvalid, r.ObjectID, err)
		}

		return o.WithUnitID(r.ObjectID), nil
	default:
		return identity.Object{}, fmt.Errorf("%w: object kind %q", profile.ErrInvalid, r.ObjectKind)
	}
}

// ProfileAttachmentSlot is the profile and the position of an attachment that
// an object holds.
type ProfileAttachmentSlot struct {
	ProfileID string
	Position  int64
}

// CheckProfileAttachmentSlot refuses an attach of a on an object that holds
// slots: ErrConflict for a profile or a position that is in use, ErrLimit
// above the limit of an object.
func CheckProfileAttachmentSlot(a profile.Attachment, slots []ProfileAttachmentSlot) error {
	for _, s := range slots {
		if s.ProfileID == string(a.Profile()) {
			return fmt.Errorf("%w: %s holds profile %s already, at position %d",
				profile.ErrConflict, a.Object(), a.Profile(), s.Position)
		}

		if s.Position == int64(a.Position()) {
			return fmt.Errorf("%w: position %d of %s is in use", profile.ErrConflict, a.Position(), a.Object())
		}
	}

	if len(slots) >= profile.MaxAttachmentsPerObject {
		return fmt.Errorf("%w: %s has %d attachments", profile.ErrLimit, a.Object(), len(slots))
	}

	return nil
}

// CheckProfileAttachmentUnit returns the stable ID of a unit, or
// profile.ErrInvalid for another object and for a unit with no stable ID.
func CheckProfileAttachmentUnit(unit identity.Object) (string, error) {
	kind, id, err := profile.AttachmentObjectKey(unit)
	if err != nil {
		return "", err
	}

	if kind != profile.AttachmentUnit {
		return "", fmt.Errorf("%w: %s is not a unit", profile.ErrInvalid, unit)
	}

	return id, nil
}

// removedAttachmentsKey is the key of the audit change that lists the profile
// attachments that the purge of a unit or the delete of a collection removed.
const removedAttachmentsKey = "profile-attachments"

// maxRemovedAttachments is the largest number of IDs in the audit change of
// RemovedProfileAttachments.
const maxRemovedAttachments = 100

// badAttachmentID stands in an audit change for a stored ID that is not valid.
const badAttachmentID = "(an ID that is not valid)"

// RemovedProfileAttachments returns the audit change that lists the IDs of the
// removed attachments, one on each line in ID order, and false when there is
// none. The removal is an automatic action, and this change is its record. The
// change lists at most 100 IDs and counts the others.
func RemovedProfileAttachments(ids []string) (audit.Change, bool) {
	if len(ids) == 0 {
		return audit.Change{Key: "", Old: nil, New: "", Layer: "", TakesEffect: ""}, false
	}

	sorted := slices.Sorted(slices.Values(ids))
	lines := make([]string, 0, min(len(sorted), maxRemovedAttachments)+1)

	for _, id := range sorted[:min(len(sorted), maxRemovedAttachments)] {
		// Defense in depth: a CHECK constraint refuses such an ID, and Attach
		// takes a checked Attachment. This check stays so that a stored ID with
		// a line break never forges a line of the audit log.
		if _, err := profile.ParseAttachmentID(id); err != nil {
			id = badAttachmentID
		}

		lines = append(lines, id)
	}

	if more := len(sorted) - maxRemovedAttachments; more > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", more))
	}

	text := strings.Join(lines, "\n")

	return audit.Change{Key: removedAttachmentsKey, Old: &text, New: "", Layer: "", TakesEffect: ""}, true
}
