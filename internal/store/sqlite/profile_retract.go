package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// retractionFromRow returns the retraction of row. A row with no replacement
// has the replacement 0.
func retractionFromRow(row db.ProfileRetraction) *profile.Retraction {
	return &profile.Retraction{
		Replacement: int(row.Replacement.Int64), Reason: row.Reason, By: row.RetractedBy,
		At: codec.FromMillis(row.RetractedAtMs),
	}
}

// profileRetractions reads the retractions of the profile id, by revision
// number. A revision that is not retracted has no entry.
func profileRetractions(
	ctx context.Context, q *db.Queries, nsID string, id profile.ID,
) (map[int]*profile.Retraction, error) {
	rows, err := q.ListProfileRetractions(ctx, db.ListProfileRetractionsParams{
		NamespaceID: nsID, ProfileID: string(id),
	})
	if err != nil {
		return nil, fmt.Errorf("select profile retractions: %w", err)
	}

	out := make(map[int]*profile.Retraction, len(rows))
	for _, row := range rows {
		out[int(row.Number)] = retractionFromRow(row)
	}

	return out, nil
}

// profileRetraction reads the retraction of revision number of the profile
// id. A revision that is not retracted reads as nil.
func profileRetraction(
	ctx context.Context, q *db.Queries, nsID string, id profile.ID, number int,
) (*profile.Retraction, error) {
	retracted, err := profileRetractions(ctx, q, nsID, id)
	if err != nil {
		return nil, err
	}

	return retracted[number], nil
}

// readRevision reads revision number of the profile k with its reads and its
// retraction. profile.ErrNotFound for a revision that does not exist.
func readRevision(
	ctx context.Context, q *db.Queries, k profileKey, number int,
) (profile.Revision, error) {
	got, err := q.GetProfileRevision(ctx, db.GetProfileRevisionParams{
		NamespaceID: k.nsID, ProfileID: string(k.id), Number: int64(number),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return profile.Revision{}, fmt.Errorf("%w: revision %d", profile.ErrNotFound, number)
	}

	if err != nil {
		return profile.Revision{}, fmt.Errorf("select profile revision: %w", err)
	}

	revs, err := revisionsOf(ctx, q, k, []db.ProfileRevision{got})
	if err != nil {
		return profile.Revision{}, err
	}

	return revs[0], nil
}

// revisionsOf decodes the revision rows of the profile k, each with its
// reads, its sources and its retraction.
func revisionsOf(
	ctx context.Context, q *db.Queries, k profileKey, rows []db.ProfileRevision,
) ([]profile.Revision, error) {
	retracted, err := profileRetractions(ctx, q, k.nsID, k.id)
	if err != nil {
		return nil, err
	}

	units, err := profileUnits(ctx, q, k, rows)
	if err != nil {
		return nil, err
	}

	out := make([]profile.Revision, 0, len(rows))

	for n := range rows {
		rev := codec.ProfileRevisionFromRow(codec.ProfileRevisionRow(rows[n]))

		if rev.Reads, err = profileReads(ctx, q, k.nsID, k.id, rev.Number); err != nil {
			return nil, err
		}

		rev.Units, rev.Retracted = units[rev.Number], retracted[rev.Number]
		out = append(out, rev)
	}

	return out, nil
}

// Retract implements profile.Store.
//
// Defense in depth: the service checks the newest revision, the reason, the
// replacement and the tags too; the checks here stay so that a new caller
// cannot retract the newest revision or move a tag to a retracted revision,
// and do not rely on the service.
func (p *Profiles) Retract(ctx context.Context, r profile.Retract, fence namespace.Fence, e []audit.Entry) error {
	if err := r.Check(); err != nil {
		return err
	}

	if r.Namespace != fence.Namespace {
		return fmt.Errorf("%w: the retract names namespace %q, the fence names %q", profile.ErrInvalid,
			r.Namespace, fence.Namespace)
	}

	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var written profile.Written

	return p.inAuditedTx(ctx, fence, e, &written, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, r.Namespace)
		if err != nil {
			return err
		}

		row, err := liveProfile(ctx, q, nsID, r.Profile)
		if err != nil {
			return err
		}

		if int(row.Latest) != r.Latest {
			return fmt.Errorf("%w: the newest revision is %d, not %d", profile.ErrConflict, row.Latest, r.Latest)
		}

		rev, err := checkRetract(ctx, q, nsID, r)
		if err != nil {
			return err
		}

		if writeErr := writeRetract(ctx, q, nsID, r); writeErr != nil {
			return writeErr
		}

		record := r.Record
		rev.Retracted = &record
		written = profile.Written{
			Profile: profileOf(r.Namespace, row), Revision: &rev, Tag: nil, Labels: nil,
		}

		return nil
	})
}

// checkRetract checks, in the transaction, the revision, the replacement and
// the tags of r, and answers the revision.
func checkRetract(ctx context.Context, q *db.Queries, nsID string, r profile.Retract) (profile.Revision, error) {
	retracted, err := profileRetractions(ctx, q, nsID, r.Profile)
	if err != nil {
		return profile.Revision{}, err
	}

	got, err := q.GetProfileRevision(ctx, db.GetProfileRevisionParams{
		NamespaceID: nsID, ProfileID: string(r.Profile), Number: int64(r.Number),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return profile.Revision{}, fmt.Errorf("%w: revision %d", profile.ErrNotFound, r.Number)
	}

	if err != nil {
		return profile.Revision{}, fmt.Errorf("select profile revision: %w", err)
	}

	if retracted[r.Number] != nil {
		return profile.Revision{}, fmt.Errorf("%w: revision %d is retracted", profile.ErrConflict, r.Number)
	}

	replacement := profile.TagMove{
		Namespace: r.Namespace, Profile: r.Profile, Name: "", From: 0, To: r.Record.Replacement, By: "",
		At: r.Record.At,
	}
	if targetErr := checkTagTarget(ctx, q, nsID, replacement); targetErr != nil {
		return profile.Revision{}, targetErr
	}

	tags, err := q.ListProfileTags(ctx, db.ListProfileTagsParams{NamespaceID: nsID, ProfileID: string(r.Profile)})
	if err != nil {
		return profile.Revision{}, fmt.Errorf("select profile tags: %w", err)
	}

	var names []profile.TagName

	for i := range tags {
		if int(tags[i].Number) == r.Number {
			names = append(names, profile.TagName(tags[i].Name))
		}
	}

	if !slices.Equal(names, r.Tags) {
		return profile.Revision{}, fmt.Errorf("%w: the tags of revision %d changed: read them again",
			profile.ErrConflict, r.Number)
	}

	return codec.ProfileRevisionFromRow(codec.ProfileRevisionRow(got)), nil
}

// writeRetract stores the retraction of r and moves each of its tags.
func writeRetract(ctx context.Context, q *db.Queries, nsID string, r profile.Retract) error {
	err := q.InsertProfileRetraction(ctx, db.InsertProfileRetractionParams{
		NamespaceID: nsID, ProfileID: string(r.Profile), Number: int64(r.Number),
		Replacement: sql.NullInt64{Int64: int64(r.Record.Replacement), Valid: true},
		Reason:      r.Record.Reason, RetractedBy: r.Record.By,
		RetractedAtMs: codec.Millis(r.Record.At),
	})
	if err != nil {
		return fmt.Errorf("insert profile retraction: %w", err)
	}

	for _, name := range r.Tags {
		n, moveErr := q.MoveProfileTag(ctx, db.MoveProfileTagParams{
			Next: int64(r.Record.Replacement), UpdatedBy: r.Record.By, UpdatedAtMs: codec.Millis(r.Record.At),
			NamespaceID: nsID, ProfileID: string(r.Profile), Name: string(name), Base: int64(r.Number),
		})
		if moveErr != nil {
			return fmt.Errorf("move profile tag: %w", moveErr)
		}

		if n == 0 {
			return fmt.Errorf("%w: tag %s does not name revision %d", profile.ErrConflict, name, r.Number)
		}
	}

	return nil
}
