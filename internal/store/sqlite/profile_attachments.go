package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

var _ profile.Attachments = (*ProfileAttachments)(nil)

// ProfileAttachments is the store of the profile attachments on the database
// of a Store. It implements profile.Attachments.
type ProfileAttachments struct {
	store *Store
}

// ProfileAttachments returns the store of the profile attachments on s.
func (s *Store) ProfileAttachments() *ProfileAttachments {
	return &ProfileAttachments{store: s}
}

// Attach implements profile.Attachments.
func (p *ProfileAttachments) Attach(
	ctx context.Context, a profile.Attachment, fence namespace.Fence, e []audit.Entry,
) error {
	// Defense in depth: profile.NewAttachment checks an attachment, and only
	// the zero value skips it. The service sets the version and the fence.
	// This check stays so that a new caller cannot write the zero value, a
	// later version or a row under the fence of another namespace.
	if a.Version() != 1 || a.Namespace() != fence.Namespace {
		return fmt.Errorf("%w: the attachment is not a new attachment of the namespace of the fence",
			profile.ErrInvalid)
	}

	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	return p.store.inAuditedWrite(ctx, fence, e, func() any { return a },
		func(q *db.Queries) error { return insertAttachment(ctx, q, a) })
}

// insertAttachment checks a against the rows of its namespace and writes it, in
// the transaction of the attach.
func insertAttachment(ctx context.Context, q *db.Queries, a profile.Attachment) error {
	nsID, err := profileNamespaceID(ctx, q, a.Namespace())
	if err != nil {
		return err
	}

	if checkErr := checkAttachable(ctx, q, nsID, a); checkErr != nil {
		return checkErr
	}

	kind, objectID := a.ObjectKey()

	rows, err := q.ListProfileAttachmentSlots(ctx, db.ListProfileAttachmentSlotsParams{
		NamespaceID: nsID, ObjectKind: string(kind), ObjectID: objectID,
	})
	if err != nil {
		return fmt.Errorf("select attachments of the object: %w", err)
	}

	slots := make([]codec.ProfileAttachmentSlot, len(rows))
	for i := range rows {
		slots[i] = codec.ProfileAttachmentSlot(rows[i])
	}

	if slotErr := codec.CheckProfileAttachmentSlot(a, slots); slotErr != nil {
		return slotErr
	}

	err = q.InsertProfileAttachment(ctx, db.InsertProfileAttachmentParams{
		NamespaceID: nsID, ID: string(a.ID()), ProfileID: string(a.Profile()), ObjectKind: string(kind),
		ObjectID: objectID, Tag: string(a.Tag()), Position: int64(a.Position()), AuthorityID: a.Authority(),
		CreatedBy: a.CreatedBy(), CreatedAtMs: codec.Millis(a.CreatedAt()), Version: int64(a.Version()),
	})
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: the attachment ID %q is in use", profile.ErrConflict, a.ID())
	}

	if err != nil {
		return fmt.Errorf("insert profile attachment: %w", err)
	}

	return nil
}

// checkAttachable checks that the profile of a is live and has the tag, and
// that the object of a is live under its name and its stable ID.
func checkAttachable(ctx context.Context, q *db.Queries, nsID string, a profile.Attachment) error {
	row, err := liveProfile(ctx, q, nsID, a.Profile())
	if err != nil {
		return err
	}

	if _, err = revisionNumber(ctx, q, row, profile.At{Number: 0, Tag: a.Tag()}); err != nil {
		return err
	}

	o, tx := a.Object(), ruleTx{q: q}
	id, found, want := "", true, ""

	switch {
	case o.IsUnit():
		want = o.UnitID()
		id, found, err = tx.UnitID(ctx, o.Namespace(), o.Tool(), o.UnitName())
	case o.IsCollection():
		want = o.CollectionID()
		id, found, err = tx.CollectionID(ctx, o.Namespace(), strings.ToLower(o.CollectionName()))
	default:
		// The fence names the namespace.
	}

	if err != nil {
		return err
	}

	if !found || id != want {
		return fmt.Errorf("%w: %s", profile.ErrUnknownObject, o)
	}

	return nil
}

// Attachment implements profile.Attachments.
func (p *ProfileAttachments) Attachment(
	ctx context.Context, ns namespace.Name, id profile.AttachmentID,
) (profile.Attachment, error) {
	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var out profile.Attachment

	err := p.store.inReadTx(ctx, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, ns)
		if err != nil {
			return err
		}

		out, err = profileAttachment(ctx, q, ns, nsID, id)

		return err
	})

	return out, err
}

// profileAttachment reads one attachment, or profile.ErrNotFound.
func profileAttachment(
	ctx context.Context, q *db.Queries, ns namespace.Name, nsID string, id profile.AttachmentID,
) (profile.Attachment, error) {
	// Defense in depth: the query binds each value as a parameter, and the
	// handler and the service check the ID too. This check stays so that a
	// hostile ID never reaches the database.
	if _, err := profile.ParseAttachmentID(string(id)); err != nil {
		return profile.Attachment{}, fmt.Errorf("%w: attachment", profile.ErrNotFound)
	}

	row, err := q.GetProfileAttachment(ctx, db.GetProfileAttachmentParams{NamespaceID: nsID, ID: string(id)})
	if errors.Is(err, sql.ErrNoRows) {
		return profile.Attachment{}, fmt.Errorf("%w: attachment %s", profile.ErrNotFound, id)
	}

	if err != nil {
		return profile.Attachment{}, fmt.Errorf("select profile attachment: %w", err)
	}

	return codec.ProfileAttachmentFromRow(ns, codec.ProfileAttachmentRow(row))
}

// ListAttachments implements profile.Attachments.
func (p *ProfileAttachments) ListAttachments(
	ctx context.Context, f profile.AttachmentFilter,
) ([]profile.Attachment, error) {
	if err := f.Check(); err != nil {
		return nil, err
	}

	kind, objectID := profile.AttachmentKind(""), ""

	if f.Object != (identity.Object{}) {
		var err error

		if kind, objectID, err = profile.AttachmentObjectKey(f.Object); err != nil {
			return nil, err
		}
	}

	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var out []profile.Attachment

	err := p.store.inReadTx(ctx, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, f.Namespace)
		if errors.Is(err, profile.ErrNotFound) {
			return nil
		}

		if err != nil {
			return err
		}

		rows, err := q.ListProfileAttachments(ctx, db.ListProfileAttachmentsParams{
			NamespaceID: nsID, AfterID: string(f.After), ProfileID: string(f.Profile), ObjectKind: string(kind),
			ObjectID: objectID, PageLimit: int64(f.Limit),
		})
		if err != nil {
			return fmt.Errorf("select profile attachments: %w", err)
		}

		out, err = attachmentsOf(f.Namespace, rows, func(r db.ListProfileAttachmentsRow) codec.ProfileAttachmentRow {
			return codec.ProfileAttachmentRow(r)
		})

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// attachmentsOf decodes the rows of a list. A row that fails its checks fails
// the list.
func attachmentsOf[R any](
	ns namespace.Name, rows []R, convert func(R) codec.ProfileAttachmentRow,
) ([]profile.Attachment, error) {
	out := make([]profile.Attachment, 0, len(rows))

	for i := range rows {
		a, err := codec.ProfileAttachmentFromRow(ns, convert(rows[i]))
		if err != nil {
			return nil, err
		}

		out = append(out, a)
	}

	return out, nil
}

// AttachmentsFor implements profile.Attachments.
func (p *ProfileAttachments) AttachmentsFor(
	ctx context.Context, unit identity.Object,
) ([]profile.Attachment, error) {
	unitID, err := codec.CheckProfileAttachmentUnit(unit)
	if err != nil {
		return nil, err
	}

	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var out []profile.Attachment

	err = p.store.inReadTx(ctx, func(q *db.Queries) error {
		found, findErr := ruleTx{q: q}.UnitExists(ctx, unit.Namespace(), unitID)
		if findErr != nil {
			return findErr
		}

		if !found {
			return fmt.Errorf("%w: %s", profile.ErrUnknownObject, unit)
		}

		nsID, nsErr := profileNamespaceID(ctx, q, unit.Namespace())
		if nsErr != nil {
			return nsErr
		}

		rows, listErr := q.ListProfileAttachmentsForUnit(ctx, db.ListProfileAttachmentsForUnitParams{
			NamespaceID: nsID, UnitID: unitID,
		})
		if listErr != nil {
			return fmt.Errorf("select profile attachments of the unit: %w", listErr)
		}

		out, err = attachmentsOf(unit.Namespace(), rows,
			func(r db.ListProfileAttachmentsForUnitRow) codec.ProfileAttachmentRow {
				return codec.ProfileAttachmentRow(r)
			})

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Reauthorize implements profile.Attachments.
func (p *ProfileAttachments) Reauthorize(
	ctx context.Context, at profile.AttachmentAnchor, authority string, fence namespace.Fence, e []audit.Entry,
) (profile.Attachment, error) {
	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var next profile.Attachment

	err := p.store.inAuditedWrite(ctx, fence, e, func() any { return next },
		func(q *db.Queries) error {
			nsID, a, err := attachmentAt(ctx, q, at, fence)
			if err != nil {
				return err
			}

			next, err = a.Reauthorized(authority)
			if err != nil {
				return err
			}

			n, err := q.SetProfileAttachmentAuthority(ctx, db.SetProfileAttachmentAuthorityParams{
				AuthorityID: next.Authority(), NamespaceID: nsID, ID: string(at.ID), Version: int64(at.Version),
			})
			if err != nil {
				return fmt.Errorf("update profile attachment: %w", err)
			}

			if n == 0 {
				return fmt.Errorf("%w: attachment %s changed", profile.ErrConflict, at.ID)
			}

			return nil
		})
	if err != nil {
		return profile.Attachment{}, err
	}

	return next, nil
}

// attachmentAt reads the attachment of a write in its transaction, and the
// stable ID of its namespace. ErrConflict when it has another version.
func attachmentAt(
	ctx context.Context, q *db.Queries, at profile.AttachmentAnchor, fence namespace.Fence,
) (string, profile.Attachment, error) {
	// Defense in depth: the fence check of the transaction compares the
	// namespace of the fence only. This check stays so that nobody changes an
	// attachment of one namespace under the fence of another.
	if at.Namespace != fence.Namespace {
		return "", profile.Attachment{}, fmt.Errorf("%w: the attachment is in %q, the fence names %q",
			profile.ErrInvalid, at.Namespace, fence.Namespace)
	}

	nsID, err := profileNamespaceID(ctx, q, at.Namespace)
	if err != nil {
		return "", profile.Attachment{}, err
	}

	a, err := profileAttachment(ctx, q, at.Namespace, nsID, at.ID)
	if err != nil {
		return "", profile.Attachment{}, err
	}

	if a.Version() != at.Version {
		return "", profile.Attachment{}, fmt.Errorf("%w: attachment %s has version %d, not %d",
			profile.ErrConflict, at.ID, a.Version(), at.Version)
	}

	return nsID, a, nil
}

// Detach implements profile.Attachments.
func (p *ProfileAttachments) Detach(
	ctx context.Context, at profile.AttachmentAnchor, fence namespace.Fence, e []audit.Entry,
) error {
	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	return p.store.inAuditedWrite(ctx, fence, e, func() any { return nil }, func(q *db.Queries) error {
		nsID, _, err := attachmentAt(ctx, q, at, fence)
		if err != nil {
			return err
		}

		n, err := q.DeleteProfileAttachment(ctx, db.DeleteProfileAttachmentParams{
			NamespaceID: nsID, ID: string(at.ID), Version: int64(at.Version),
		})
		if err != nil {
			return fmt.Errorf("delete profile attachment: %w", err)
		}

		if n == 0 {
			return fmt.Errorf("%w: attachment %s changed", profile.ErrConflict, at.ID)
		}

		return nil
	})
}

// attachedObjects names each object that holds an attachment of the profile
// id, for the refusal of its delete.
func attachedObjects(
	ctx context.Context, q *db.Queries, ns namespace.Name, nsID, id string,
) ([]string, error) {
	rows, err := q.ListProfileAttachmentsOfProfile(ctx, db.ListProfileAttachmentsOfProfileParams{
		NamespaceID: nsID, ProfileID: id,
	})
	if err != nil {
		return nil, fmt.Errorf("select attachments of the profile: %w", err)
	}

	out := make([]string, 0, len(rows))

	for i := range rows {
		a, err := codec.ProfileAttachmentFromRow(ns, codec.ProfileAttachmentRow(rows[i]))
		if err != nil {
			return nil, err
		}

		out = append(out, a.Object().String())
	}

	return out, nil
}

// removedObject is a unit or a collection that a write removes for good.
type removedObject struct {
	kind profile.AttachmentKind
	id   string
}

// deleteObjectAttachments removes the profile attachments that a unit or a
// collection holds, in the transaction that removes the object for good. The
// audit entry e lists the removed attachments.
func deleteObjectAttachments(
	ctx context.Context, q *db.Queries, e *audit.Entry, ns namespace.Name, o removedObject,
) error {
	ids, err := q.DeleteProfileAttachmentsOfObject(ctx, db.DeleteProfileAttachmentsOfObjectParams{
		Namespace: ns.String(), ObjectKind: string(o.kind), ObjectID: o.id,
	})
	if err != nil {
		return fmt.Errorf("delete profile attachments of the %s: %w", o.kind, err)
	}

	if c, ok := codec.RemovedProfileAttachments(ids); ok {
		e.Changes = append(e.Changes, c)
	}

	return nil
}
