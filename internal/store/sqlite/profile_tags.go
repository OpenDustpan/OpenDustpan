package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// revisionNumber answers the number of the revision that at names, of the
// live profile in row: the newest revision, or the revision of a tag.
func revisionNumber(ctx context.Context, q *db.Queries, row db.Profile, at profile.At) (int, error) {
	if err := at.Check(); err != nil {
		return 0, err
	}

	if at.Newest() {
		return int(row.Latest), nil
	}

	if at.Tag == "" {
		return at.Number, nil
	}

	tag, err := q.GetProfileTag(ctx, db.GetProfileTagParams{
		NamespaceID: row.NamespaceID, ProfileID: row.ID, Name: string(at.Tag),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: tag %s", profile.ErrNotFound, at.Tag)
	}

	if err != nil {
		return 0, fmt.Errorf("select profile tag: %w", err)
	}

	return int(tag.Number), nil
}

// Tags implements profile.Store.
func (p *Profiles) Tags(ctx context.Context, ns namespace.Name, id profile.ID) ([]profile.Tag, error) {
	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var out []profile.Tag

	err := p.store.inReadTx(ctx, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, ns)
		if err != nil {
			return err
		}

		if _, err = liveProfile(ctx, q, nsID, id); err != nil {
			return err
		}

		rows, err := q.ListProfileTags(ctx, db.ListProfileTagsParams{NamespaceID: nsID, ProfileID: string(id)})
		if err != nil {
			return fmt.Errorf("select profile tags: %w", err)
		}

		out = make([]profile.Tag, 0, len(rows))
		for _, row := range rows {
			// Defense in depth: the service and the HTTP handler check each
			// tag name before a write, and the schema checks its length. A
			// restored row comes from outside the process and skips those
			// checks, so the read checks the name again and fails closed.
			name, err := profile.ParseTagName(row.Name)
			if err != nil {
				return fmt.Errorf("stored tag of profile %s: %w", id, err)
			}

			out = append(out, profile.Tag{
				Name: name, Revision: int(row.Number), UpdatedBy: row.UpdatedBy,
				UpdatedAt: codec.FromMillis(row.UpdatedAtMs),
			})
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// SetTag implements profile.Store.
//
// Defense in depth: the service checks the tag name, latest and the revision
// too; the checks here stay so that a new caller cannot write a tag that the
// service would refuse, and do not rely on the service.
func (p *Profiles) SetTag(ctx context.Context, m profile.TagMove, fence namespace.Fence, e []audit.Entry) error {
	if err := m.Check(); err != nil {
		return err
	}

	if m.Namespace != fence.Namespace {
		return fmt.Errorf("%w: the tag move names namespace %q, the fence names %q", profile.ErrInvalid,
			m.Namespace, fence.Namespace)
	}

	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var written profile.Written

	return p.inAuditedTx(ctx, fence, e, &written, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, m.Namespace)
		if err != nil {
			return err
		}

		row, err := liveProfile(ctx, q, nsID, m.Profile)
		if err != nil {
			return err
		}

		written.Profile = codec.ProfileFromRow(m.Namespace, codec.ProfileRow(row))
		if m.To > 0 {
			written.Tag = &profile.Tag{Name: m.Name, Revision: m.To, UpdatedBy: m.By, UpdatedAt: m.At}
		}

		if m.To > 0 {
			if targetErr := checkTagTarget(ctx, q, nsID, m); targetErr != nil {
				return targetErr
			}
		}

		return writeTagMove(ctx, q, nsID, m)
	})
}

// checkTagTarget checks that the revision m.To exists and is not retracted.
func checkTagTarget(ctx context.Context, q *db.Queries, nsID string, m profile.TagMove) error {
	_, err := q.GetProfileRevision(ctx, db.GetProfileRevisionParams{
		NamespaceID: nsID, ProfileID: string(m.Profile), Number: int64(m.To),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: revision %d", profile.ErrNotFound, m.To)
	}

	if err != nil {
		return fmt.Errorf("select profile revision: %w", err)
	}

	retracted, err := profileRetraction(ctx, q, nsID, m.Profile, m.To)
	if err != nil {
		return err
	}

	if retracted != nil {
		return fmt.Errorf("%w: revision %d is retracted: a tag never names it", profile.ErrInvalid, m.To)
	}

	return nil
}

// writeTagMove inserts, moves or deletes the tag of m. It answers
// profile.ErrConflict when the tag does not name m.From.
func writeTagMove(ctx context.Context, q *db.Queries, nsID string, m profile.TagMove) error {
	if m.From == 0 {
		return insertTag(ctx, q, nsID, m)
	}

	var (
		n   int64
		err error
	)

	if m.To == 0 {
		n, err = q.DeleteProfileTag(ctx, db.DeleteProfileTagParams{
			NamespaceID: nsID, ProfileID: string(m.Profile), Name: string(m.Name), Number: int64(m.From),
		})
	} else {
		n, err = q.MoveProfileTag(ctx, db.MoveProfileTagParams{
			Next: int64(m.To), UpdatedBy: m.By, UpdatedAtMs: codec.Millis(m.At), NamespaceID: nsID,
			ProfileID: string(m.Profile), Name: string(m.Name), Base: int64(m.From),
		})
	}

	if err != nil {
		return fmt.Errorf("write profile tag: %w", err)
	}

	if n == 0 {
		return fmt.Errorf("%w: tag %s does not name revision %d", profile.ErrConflict, m.Name, m.From)
	}

	return nil
}

// insertTag adds a new tag. It checks the limit of tags.
func insertTag(ctx context.Context, q *db.Queries, nsID string, m profile.TagMove) error {
	count, err := q.CountProfileTags(ctx, db.CountProfileTagsParams{NamespaceID: nsID, ProfileID: string(m.Profile)})
	if err != nil {
		return fmt.Errorf("count profile tags: %w", err)
	}

	_, err = q.GetProfileTag(ctx, db.GetProfileTagParams{
		NamespaceID: nsID, ProfileID: string(m.Profile), Name: string(m.Name),
	})
	if err == nil {
		return fmt.Errorf("%w: tag %s exists", profile.ErrConflict, m.Name)
	}

	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("select profile tag: %w", err)
	}

	if count >= profile.MaxTags {
		return fmt.Errorf("%w: a profile has at most %d tags besides latest", profile.ErrLimit, profile.MaxTags)
	}

	err = q.InsertProfileTag(ctx, db.InsertProfileTagParams{
		NamespaceID: nsID, ProfileID: string(m.Profile), Name: string(m.Name), Number: int64(m.To),
		UpdatedBy: m.By, UpdatedAtMs: codec.Millis(m.At),
	})
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: tag %s exists", profile.ErrConflict, m.Name)
	}

	if err != nil {
		return fmt.Errorf("insert profile tag: %w", err)
	}

	return nil
}
