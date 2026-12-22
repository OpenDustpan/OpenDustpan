package profile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Limits of profile attachments.
const (
	// AttachmentIDPrefix starts the ID of every profile attachment.
	AttachmentIDPrefix = "pat-"
	// MaxAttachmentsPerObject is the largest number of attachments of one
	// namespace, one collection or one unit.
	MaxAttachmentsPerObject = 20
	// MaxAttachmentPosition is the largest position of an attachment on its
	// object.
	MaxAttachmentPosition = 100
	// MaxAttachmentPage is the largest page of Attachments.ListAttachments.
	MaxAttachmentPage = 100
	// MaxAttachmentCreatorBytes is the longest subject of the principal that
	// made an attachment.
	MaxAttachmentCreatorBytes = 256
)

var (
	// ErrUnknownObject reports an attachment on a unit or a collection that
	// is not live in the namespace under the stable ID of the call.
	ErrUnknownObject = errors.New("the object of the profile attachment does not exist")
	// ErrAttachmentAuthority reports an attachment whose authority may no
	// longer open the profile. It wraps identity.ErrDenied.
	ErrAttachmentAuthority = fmt.Errorf("the authority of the profile attachment may not open the profile: %w",
		identity.ErrDenied)
)

// AttachmentID is the stable ID of a profile attachment. It starts with "pat-".
type AttachmentID string

// NewAttachmentID returns a new attachment ID.
func NewAttachmentID() AttachmentID { return AttachmentID(ident.NewID(AttachmentIDPrefix)) }

// ParseAttachmentID returns s as an attachment ID, or ErrInvalid.
func ParseAttachmentID(s string) (AttachmentID, error) {
	rest, ok := strings.CutPrefix(s, AttachmentIDPrefix)
	if !ok || rest == "" || !ident.ValidSlug("a"+rest, maxIDLength) {
		return "", fmt.Errorf("%w: an attachment ID starts with %q and holds lowercase letters, digits and \"-\"",
			ErrInvalid, AttachmentIDPrefix)
	}

	return AttachmentID(s), nil
}

// AttachmentKind says what kind of object holds an attachment.
type AttachmentKind string

// The kinds of object that hold an attachment.
const (
	AttachmentNamespace  AttachmentKind = "namespace"
	AttachmentCollection AttachmentKind = "collection"
	AttachmentUnit       AttachmentKind = "unit"
)

// AttachmentObjectKey returns the kind and the stable ID of an object that can
// hold an attachment. The ID is empty only for a namespace. It returns
// ErrInvalid for any other object, and for a unit or a collection with no
// stable ID.
func AttachmentObjectKey(o identity.Object) (AttachmentKind, string, error) {
	var (
		kind AttachmentKind
		id   string
	)

	switch {
	case o.IsUnit():
		kind, id = AttachmentUnit, o.UnitID()
	case o.IsCollection():
		kind, id = AttachmentCollection, o.CollectionID()
	case o.IsNamespace():
		kind = AttachmentNamespace
	default:
		return "", "", fmt.Errorf("%w: a profile attaches to a namespace, a collection or a unit", ErrInvalid)
	}

	if _, err := namespace.ParseName(o.Namespace().String()); err != nil {
		return "", "", fmt.Errorf("%w: the namespace of the attachment: %w", ErrInvalid, err)
	}

	if kind != AttachmentNamespace && !ident.Valid(id, maxIDLength) {
		return "", "", fmt.Errorf("%w: the %s of the attachment needs its stable ID", ErrInvalid, kind)
	}

	return kind, id, nil
}

// AttachmentParams is the content of an Attachment.
type AttachmentParams struct {
	ID AttachmentID
	// Profile is the stable ID of the attached profile.
	Profile ID
	// Object is the namespace, the collection or the unit that holds the
	// attachment. A collection and a unit carry their stable ID.
	Object identity.Object
	// Tag names the revision that a job reads. Empty means TagLatest.
	Tag TagName
	// Position is the place of the profile among the attachments of the
	// object, from 1 to MaxAttachmentPosition. A higher position merges later.
	Position int
	// Authority is the stable ID of the principal whose grants a job open
	// uses.
	Authority string
	// CreatedBy is the subject of the principal that made the attachment.
	CreatedBy string
	CreatedAt time.Time
	// Version is 1 for a new attachment. Each re-authorize adds 1.
	Version int
}

// Attachment attaches a profile to a namespace, a collection or a unit. The
// jobs of each unit that the object covers read the profile. Only
// NewAttachment makes an Attachment, and it checks the rules below, so a store
// never gets an attachment that names its object without a stable ID.
type Attachment struct {
	p        AttachmentParams
	kind     AttachmentKind
	objectID string
}

// NewAttachment checks p and returns the attachment. It returns ErrInvalid for
// an ID or a profile ID that is not valid, an object that AttachmentObjectKey
// refuses, a tag that is not a tag name, a position outside 1 to
// MaxAttachmentPosition, an authority that is not a principal ID, a creator
// that is empty, too long or has a control character, a zero time and a
// version below 1.
func NewAttachment(p AttachmentParams) (Attachment, error) {
	id, err := ParseAttachmentID(string(p.ID))
	if err != nil {
		return Attachment{}, err
	}

	if _, err = ParseID(string(p.Profile)); err != nil {
		return Attachment{}, err
	}

	kind, objectID, err := AttachmentObjectKey(p.Object)
	if err != nil {
		return Attachment{}, err
	}

	if p.Tag == "" {
		p.Tag = TagLatest
	}

	if _, err = ParseTagName(string(p.Tag)); err != nil {
		return Attachment{}, err
	}

	if p.Position < 1 || p.Position > MaxAttachmentPosition {
		return Attachment{}, fmt.Errorf("%w: the position of an attachment is 1 to %d, not %d",
			ErrInvalid, MaxAttachmentPosition, p.Position)
	}

	if recordErr := checkAttachmentRecord(p); recordErr != nil {
		return Attachment{}, recordErr
	}

	p.ID, p.CreatedAt = id, p.CreatedAt.UTC()

	return Attachment{p: p, kind: kind, objectID: objectID}, nil
}

// checkAttachmentRecord checks who may open for the attachment, who made it,
// when, and its version.
func checkAttachmentRecord(p AttachmentParams) error {
	if _, err := identity.ParsePrincipalObject(p.Authority); err != nil {
		return fmt.Errorf("%w: the authority of an attachment: %w", ErrInvalid, err)
	}

	if p.CreatedBy == "" || len(p.CreatedBy) > MaxAttachmentCreatorBytes || hasControl(p.CreatedBy) {
		return fmt.Errorf("%w: the creator of an attachment has 1 to %d bytes and no control character",
			ErrInvalid, MaxAttachmentCreatorBytes)
	}

	if p.CreatedAt.IsZero() {
		return fmt.Errorf("%w: an attachment has a creation time", ErrInvalid)
	}

	if p.Version < 1 {
		return fmt.Errorf("%w: the version of an attachment is 1 or more, not %d", ErrInvalid, p.Version)
	}

	return nil
}

// ID returns the stable ID of the attachment.
func (a Attachment) ID() AttachmentID { return a.p.ID }

// Namespace returns the namespace of the attachment.
func (a Attachment) Namespace() namespace.Name { return a.p.Object.Namespace() }

// Profile returns the stable ID of the attached profile.
func (a Attachment) Profile() ID { return a.p.Profile }

// Object returns the object that holds the attachment, with its stable ID.
func (a Attachment) Object() identity.Object { return a.p.Object }

// Params returns the values that NewAttachment took, with the tag and the time
// as it stored them.
func (a Attachment) Params() AttachmentParams { return a.p }

// ObjectKey returns the kind and the stable ID of the object that holds the
// attachment. The ID is empty only for a namespace.
func (a Attachment) ObjectKey() (AttachmentKind, string) { return a.kind, a.objectID }

// Tag returns the tag that a job reads. It is never empty.
func (a Attachment) Tag() TagName { return a.p.Tag }

// Position returns the place of the profile among the attachments of the
// object.
func (a Attachment) Position() int { return a.p.Position }

// Authority returns the stable ID of the principal whose grants a job open
// uses.
func (a Attachment) Authority() string { return a.p.Authority }

// CreatedBy returns the subject of the principal that made the attachment.
func (a Attachment) CreatedBy() string { return a.p.CreatedBy }

// CreatedAt returns the time of the attach.
func (a Attachment) CreatedAt() time.Time { return a.p.CreatedAt }

// Version returns the version of the attachment.
func (a Attachment) Version() int { return a.p.Version }

// Reauthorized returns the attachment with the authority id and the next
// version, or ErrInvalid.
func (a Attachment) Reauthorized(id string) (Attachment, error) {
	p := a.p
	p.Authority = id
	p.Version++

	return NewAttachment(p)
}

// AttachmentAnchor names an attachment and the version that the caller read. A
// write on another version returns ErrConflict.
type AttachmentAnchor struct {
	Namespace namespace.Name
	ID        AttachmentID
	Version   int
}

// AttachmentFilter selects a page of the attachments of a namespace.
type AttachmentFilter struct {
	Namespace namespace.Name
	// Profile limits the page to one profile. Empty means each profile.
	Profile ID
	// Object limits the page to the attachments that this object holds. The
	// zero value means each object.
	Object identity.Object
	// After is the last ID of the page before. Empty means the first page.
	After AttachmentID
	// Limit is 1 to MaxAttachmentPage.
	Limit int
}

// Check returns ErrInvalid for a limit outside 1 to MaxAttachmentPage, an ID
// that is not valid, and an object that cannot hold an attachment or is in
// another namespace.
func (f AttachmentFilter) Check() error {
	if f.Limit < 1 || f.Limit > MaxAttachmentPage {
		return fmt.Errorf("%w: a page has 1 to %d attachments, not %d", ErrInvalid, MaxAttachmentPage, f.Limit)
	}

	if f.Profile != "" {
		if _, err := ParseID(string(f.Profile)); err != nil {
			return err
		}
	}

	if f.After != "" {
		if _, err := ParseAttachmentID(string(f.After)); err != nil {
			return err
		}
	}

	if f.Object == (identity.Object{}) {
		return nil
	}

	if _, _, err := AttachmentObjectKey(f.Object); err != nil {
		return err
	}

	if f.Object.Namespace() != f.Namespace {
		return fmt.Errorf("%w: the object is not in namespace %q", ErrInvalid, f.Namespace)
	}

	return nil
}

// Attachments persists the profile attachments.
//
// Each method that writes takes the fence of the namespace and the audit
// entries of the write, and follows the rules of the writes of Store: the
// fence, the write, each entry and the answer of an idempotency.Completion
// commit in one transaction, or nothing does. A write returns
// namespace.ErrFenced for a stale fence, namespace.ErrNotFound for an unknown
// namespace, audit.ErrInvalidEntry for an entry that fails validation or names
// another namespace, and ErrInvalid for an empty slice of entries or a
// namespace that is not the namespace of the fence.
//
// The store keeps a unit and a collection by stable ID. A rename keeps the
// attachment, and an object that someone removes and makes again with the same
// name does not get it. A deleted unit keeps its attachments until its purge.
// The purge of a unit and the delete of a collection remove their attachments
// in the same transaction, and their audit entry lists them.
//
// Store.Delete returns ErrInUse for a profile that has an attachment.
type Attachments interface {
	// Attach stores a. ErrInvalid for the zero Attachment and for a version
	// other than 1, ErrNotFound for a profile that is not live or a tag that
	// it does not have, ErrUnknownObject, ErrConflict when the object holds
	// the profile or the position already or when the ID is in use, ErrLimit
	// above MaxAttachmentsPerObject.
	Attach(ctx context.Context, a Attachment, fence namespace.Fence, e []audit.Entry) error
	// Attachment reads one attachment. ErrNotFound, also for an ID that is
	// not an attachment ID. ErrInvalid for a stored row that fails
	// NewAttachment.
	Attachment(ctx context.Context, ns namespace.Name, id AttachmentID) (Attachment, error)
	// ListAttachments reads one page, ordered by ID. ErrInvalid for a filter
	// that Check refuses. An unknown namespace reads as an empty page.
	ListAttachments(ctx context.Context, f AttachmentFilter) ([]Attachment, error)
	// AttachmentsFor reads the attachments that cover a live unit, in merge
	// order: those of the namespace, of the collection that holds the unit
	// now, and of the unit, each by position. ErrInvalid for an object that is
	// not a unit with a stable ID, ErrUnknownObject for a unit that is not
	// live in its namespace. A stored row that fails NewAttachment is an
	// error: the store never leaves out an attachment. It does not check the
	// profile: a caller must refuse a profile that is not live, for example
	// after a restore of a backup, and a tag that does not exist any more. A
	// caller never reads latest in place of a missing tag.
	AttachmentsFor(ctx context.Context, unit identity.Object) ([]Attachment, error)
	// Reauthorize sets the authority of the attachment at, adds 1 to its
	// version and returns the attachment. ErrInvalid for an authority that is
	// not a principal ID, ErrNotFound, ErrConflict for another version.
	Reauthorize(ctx context.Context, at AttachmentAnchor, authority string, fence namespace.Fence,
		e []audit.Entry) (Attachment, error)
	// Detach removes the attachment at. ErrNotFound, ErrConflict for another
	// version. It removes a stored row that fails NewAttachment too.
	Detach(ctx context.Context, at AttachmentAnchor, fence namespace.Fence, e []audit.Entry) error
}
