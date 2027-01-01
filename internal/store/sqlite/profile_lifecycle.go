package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// profileRowOf copies a stored profile row into its codec form. SQLite holds
// the deletion protection as 0 or 1.
func profileRowOf(r db.Profile) codec.ProfileRow {
	return codec.ProfileRow{
		NamespaceID: r.NamespaceID, ID: r.ID, Name: r.Name, Latest: r.Latest, CreatedBy: r.CreatedBy,
		CreatedAtMs: r.CreatedAtMs, UpdatedAtMs: r.UpdatedAtMs, DeletedAtMs: r.DeletedAtMs,
		PurgeAfterMs: r.PurgeAfterMs, DeletionProtection: r.DeletionProtection == 1,
	}
}

// profileOf decodes a stored profile row of the namespace ns.
func profileOf(ns namespace.Name, r db.Profile) profile.Profile {
	return codec.ProfileFromRow(ns, profileRowOf(r))
}

// Delete implements profile.Store.
func (p *Profiles) Delete(ctx context.Context, d profile.Deletion, fence namespace.Fence, e []audit.Entry) error {
	if len(e) > 0 && !d.PurgeAfter.After(e[0].At) {
		return fmt.Errorf("%w: the end of the recovery window must be after the delete", profile.ErrInvalid)
	}

	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var written profile.Written

	return p.inAuditedTx(ctx, fence, e, &written, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, d.Namespace)
		if err != nil {
			return err
		}

		row, err := liveProfile(ctx, q, nsID, d.ID)
		if err != nil {
			return err
		}

		if d.Latest > 0 && int(row.Latest) != d.Latest {
			return fmt.Errorf("%w: the newest revision is %d, not %d", profile.ErrConflict, row.Latest, d.Latest)
		}

		if checkErr := checkProfileDeletable(ctx, q, d.Namespace, nsID, row); checkErr != nil {
			return checkErr
		}

		n, err := q.MarkProfileDeleted(ctx, db.MarkProfileDeletedParams{
			DeletedAtMs:  e[0].At.UnixMilli(),
			PurgeAfterMs: d.PurgeAfter.UnixMilli(),
			NamespaceID:  nsID,
			ID:           string(d.ID),
			IfLatest:     int64(d.Latest),
		})
		if err != nil {
			return fmt.Errorf("delete profile: %w", err)
		}

		if n == 0 {
			return fmt.Errorf("%w: the profile changed", profile.ErrConflict)
		}

		return nil
	})
}

// checkProfileDeletable refuses the delete of the live profile row: its deletion
// protection is on, the newest revision of a live profile reads it, or it has an
// attachment, or a job that is not terminal reads it.
//
// Defense in depth: the service checks both before it asks the store. These
// checks stay in the transaction of the delete, so a save that adds a read at
// the same time cannot pass, and they do not rely on the service.
func checkProfileDeletable(
	ctx context.Context, q *db.Queries, ns namespace.Name, nsID string, row db.Profile,
) error {
	if row.DeletionProtection != 0 {
		return fmt.Errorf("%w: %s", profile.ErrDeletionProtected, row.Name)
	}

	refs, err := q.ListProfileReferrers(ctx, db.ListProfileReferrersParams{NamespaceID: nsID, TargetID: row.ID})
	if err != nil {
		return fmt.Errorf("select profile referrers: %w", err)
	}

	attached, count, err := attachedObjects(ctx, q, ns, nsID, row.ID)
	if err != nil {
		return err
	}

	jobs, err := jobsOfProfile(ctx, q, nsID, profile.ID(row.ID))
	if err != nil {
		return err
	}

	if len(refs) == 0 && count == 0 && !jobs.Any() {
		return nil
	}

	inUse := &profile.InUseError{
		Profile: profile.Name(row.Name), Referrers: make([]profile.Referrer, 0, len(refs)), Attached: attached,
		AttachedCount: count, Jobs: jobs.Jobs, JobsCount: jobs.Count, JobsUnchecked: jobs.Unchecked,
	}
	for _, r := range refs {
		inUse.Referrers = append(inUse.Referrers,
			profile.Referrer{ID: profile.ID(r.ID), Name: profile.Name(r.Name), Revision: int(r.Latest)})
	}

	return inUse
}

// jobsOfProfile returns the jobs of the namespace that are not terminal and that
// read the profile id. It runs in the transaction of the delete, which holds the
// fence of the namespace, so no job can start between this read and the delete.
func jobsOfProfile(
	ctx context.Context, q *db.Queries, nsID string, id profile.ID,
) (jobstore.ProfileReaders, error) {
	var none jobstore.ProfileReaders

	rows, err := q.ListOpenJobsWithText(ctx, db.ListOpenJobsWithTextParams{NamespaceID: nsID, Text: string(id)})
	if err != nil {
		return none, fmt.Errorf("select jobs of the profile: %w", err)
	}

	found := make([]jobstore.OpenJob, 0, len(rows))
	for _, r := range rows {
		found = append(found, jobstore.OpenJob{ID: job.ID(r.ID), Bytes: r.BodyBytes})
	}

	readers, err := jobstore.ProfileUsers(id, found, func(jobID job.ID) (jobstore.Row, error) {
		row, getErr := q.GetJob(ctx, string(jobID))
		if getErr != nil {
			return jobstore.Row{}, fmt.Errorf("select job %s: %w", jobID, getErr)
		}

		return jobRow(row), nil
	})
	if err != nil {
		return none, fmt.Errorf("read the jobs of the profile: %w", err)
	}

	return readers, nil
}

// deletedProfileRow reads the deleted profile id of the namespace with the
// stable ID nsID, or profile.ErrNotFound.
func deletedProfileRow(ctx context.Context, q *db.Queries, nsID string, id profile.ID) (db.Profile, error) {
	row, err := q.GetDeletedProfileByID(ctx, db.GetDeletedProfileByIDParams{NamespaceID: nsID, ID: string(id)})
	if errors.Is(err, sql.ErrNoRows) {
		return db.Profile{}, profile.ErrNotFound
	}

	if err != nil {
		return db.Profile{}, fmt.Errorf("select deleted profile: %w", err)
	}

	return row, nil
}

// DeletedNewest implements profile.Store.
func (p *Profiles) DeletedNewest(
	ctx context.Context, ns namespace.Name, id profile.ID, at time.Time,
) (profile.Profile, profile.Revision, error) {
	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var (
		deleted profile.Profile
		newest  profile.Revision
	)

	err := p.store.inReadTx(ctx, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, ns)
		if err != nil {
			return err
		}

		row, err := deletedProfileRow(ctx, q, nsID, id)
		if err != nil {
			return err
		}

		if row.PurgeAfterMs <= at.UnixMilli() {
			return fmt.Errorf("%w: the recovery window of %s ended", profile.ErrNotFound, id)
		}

		deleted = profileOf(ns, row)
		newest, err = readRevision(ctx, q, profileKey{nsID: nsID, ns: ns, id: id}, int(row.Latest))

		return err
	})
	if err != nil {
		return profile.Profile{}, profile.Revision{}, err
	}

	return deleted, newest, nil
}

// Restore implements profile.Store.
func (p *Profiles) Restore(
	ctx context.Context, at profile.Anchor, fence namespace.Fence, e []audit.Entry,
) (profile.Profile, error) {
	if at.Latest < 1 {
		return profile.Profile{}, fmt.Errorf("%w: a restore names the newest revision", profile.ErrInvalid)
	}

	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var restored profile.Profile

	var written profile.Written

	err := p.inAuditedTx(ctx, fence, e, &written, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, at.Namespace)
		if err != nil {
			return err
		}

		now := e[0].At.UnixMilli()

		row, err := restorableProfile(ctx, q, nsID, at, now)
		if err != nil {
			return err
		}

		n, err := q.RestoreProfile(ctx, db.RestoreProfileParams{NamespaceID: nsID, ID: string(at.ID), NowMs: now})
		if err != nil {
			return fmt.Errorf("restore profile: %w", err)
		}

		if n == 0 {
			return profile.ErrNotFound
		}

		row.DeletedAtMs, row.PurgeAfterMs = 0, 0
		restored = profileOf(at.Namespace, row)
		written = profile.Written{Profile: restored, Revision: nil, Tag: nil, Labels: nil}

		return nil
	})
	if err != nil {
		return profile.Profile{}, err
	}

	return restored, nil
}

// restorableProfile reads the deleted profile at.ID, and refuses it when its
// recovery window ended at nowMs, when its newest revision is not at.Latest, or
// for a reason of checkProfileRestorable.
func restorableProfile(
	ctx context.Context, q *db.Queries, nsID string, at profile.Anchor, nowMs int64,
) (db.Profile, error) {
	row, err := deletedProfileRow(ctx, q, nsID, at.ID)
	if err != nil {
		return db.Profile{}, err
	}

	if row.PurgeAfterMs <= nowMs {
		return db.Profile{}, fmt.Errorf("%w: the recovery window of %s ended", profile.ErrNotFound, at.ID)
	}

	if int(row.Latest) != at.Latest {
		return db.Profile{}, fmt.Errorf("%w: the newest revision is %d, not %d", profile.ErrConflict, row.Latest,
			at.Latest)
	}

	return row, checkProfileRestorable(ctx, q, nsID, row)
}

// checkProfileRestorable refuses the restore of the deleted profile row: a live
// profile holds its name, the namespace holds the limit of live profiles, or
// its newest revision reads a profile that is not live.
func checkProfileRestorable(ctx context.Context, q *db.Queries, nsID string, row db.Profile) error {
	live, err := q.GetLiveProfileByName(ctx, db.GetLiveProfileByNameParams{NamespaceID: nsID, Name: row.Name})
	if err == nil {
		return fmt.Errorf("%w: the name %q is in use by profile %s: delete or rename it first",
			profile.ErrConflict, row.Name, live.ID)
	}

	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("select profile by name: %w", err)
	}

	count, err := q.CountLiveProfiles(ctx, nsID)
	if err != nil {
		return fmt.Errorf("count profiles: %w", err)
	}

	if count >= profile.MaxProfiles {
		return fmt.Errorf("%w: a namespace holds at most %d profiles", profile.ErrLimit, profile.MaxProfiles)
	}

	reads, err := profileReads(ctx, q, nsID, profile.ID(row.ID), int(row.Latest))
	if err != nil {
		return err
	}

	for _, id := range reads {
		_, err = liveProfile(ctx, q, nsID, id)
		if errors.Is(err, profile.ErrNotFound) {
			return fmt.Errorf("%w: the profile reads %s, which is not live: restore it first",
				profile.ErrConflict, id)
		}

		if err != nil {
			return err
		}
	}

	// Defense in depth: the stored reads lose the read of a purged profile,
	// so the loop above cannot see it. This check reads the document of the
	// newest revision too, and does not rely on the stored reads alone.
	return checkRestoreDocument(ctx, q, nsID, row, reads)
}

// checkRestoreDocument runs profile.CheckRestoreReads on the newest revision
// of the deleted profile row, with the stored reads of that revision.
func checkRestoreDocument(ctx context.Context, q *db.Queries, nsID string, row db.Profile, reads []profile.ID) error {
	rev, err := q.GetProfileRevision(ctx, db.GetProfileRevisionParams{
		NamespaceID: nsID, ProfileID: row.ID, Number: row.Latest,
	})
	if err != nil {
		return fmt.Errorf("select newest revision of profile %s: %w", row.ID, err)
	}

	return profile.CheckRestoreReads([]byte(rev.Document), reads, func(name profile.Name) (profile.ID, error) {
		got, getErr := q.GetLiveProfileByName(ctx, db.GetLiveProfileByNameParams{NamespaceID: nsID, Name: string(name)})
		if errors.Is(getErr, sql.ErrNoRows) {
			return "", profile.ErrNotFound
		}

		if getErr != nil {
			return "", fmt.Errorf("select profile by name: %w", getErr)
		}

		return profile.ID(got.ID), nil
	})
}

// ListDeleted implements profile.Store.
func (p *Profiles) ListDeleted(ctx context.Context, f profile.DeletedFilter) (profile.DeletedPage, error) {
	if f.Limit < 1 {
		return profile.DeletedPage{}, fmt.Errorf("%w: limit must be 1 or more", profile.ErrInvalid)
	}

	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	page := profile.DeletedPage{Next: nil, Profiles: []profile.Deleted{}}

	nsID, err := profileNamespaceID(ctx, p.store.queries, f.Namespace)
	if errors.Is(err, profile.ErrNotFound) {
		return page, nil
	}

	if err != nil {
		return profile.DeletedPage{}, err
	}

	rows, err := p.store.queries.ListDeletedProfiles(ctx, db.ListDeletedProfilesParams{
		NamespaceID: nsID, AfterName: string(f.After.Name), AfterID: string(f.After.ID), PageLimit: int64(f.Limit) + 1,
	})
	if err != nil {
		return profile.DeletedPage{}, fmt.Errorf("select deleted profiles: %w", err)
	}

	for n := range rows {
		if n == f.Limit {
			last := page.Profiles[n-1]
			page.Next = &profile.DeletedCursor{Name: last.Name, ID: last.ID}

			break
		}

		page.Profiles = append(page.Profiles, codec.DeletedProfileFromRow(f.Namespace, profileRowOf(rows[n])))
	}

	return page, nil
}

// Expired implements profile.Store.
func (p *Profiles) Expired(
	ctx context.Context, now time.Time, after *profile.ExpiredCursor, limit int,
) ([]profile.Deleted, error) {
	if limit < 1 || limit > profile.MaxPurgePage {
		return nil, fmt.Errorf("%w: limit must be 1 to %d", profile.ErrInvalid, profile.MaxPurgePage)
	}

	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	rows, err := p.store.queries.ListExpiredProfiles(ctx, expiredParams(now, after, int64(limit)))
	if err != nil {
		return nil, fmt.Errorf("select expired profiles: %w", err)
	}

	out := make([]profile.Deleted, 0, len(rows))

	for i := range rows {
		r := &rows[i]

		// Defense in depth: the namespaces table holds valid names only. This
		// check stays so that a row of another version never names a scope.
		ns, parseErr := namespace.ParseName(r.NamespaceName)
		if parseErr != nil {
			return nil, fmt.Errorf("%w: stored namespace of profile %s: %w", profile.ErrInvalid, r.ID, parseErr)
		}

		out = append(out, codec.DeletedProfileFromRow(ns, profileRowOf(db.Profile{
			NamespaceID: r.NamespaceID, ID: r.ID, Name: r.Name, Latest: r.Latest, CreatedBy: r.CreatedBy,
			CreatedAtMs: r.CreatedAtMs, UpdatedAtMs: r.UpdatedAtMs, DeletedAtMs: r.DeletedAtMs,
			PurgeAfterMs: r.PurgeAfterMs, DeletionProtection: r.DeletionProtection,
		})))
	}

	return out, nil
}

// Purge implements profile.Store.
func (p *Profiles) Purge(
	ctx context.Context, at profile.Anchor, dueBy time.Time, fence namespace.Fence, e []audit.Entry,
) error {
	if at.Latest != 0 {
		return fmt.Errorf("%w: a purge names no revision", profile.ErrInvalid)
	}

	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var written profile.Written

	return p.inAuditedTx(ctx, fence, e, &written, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, at.Namespace)
		if err != nil {
			return err
		}

		row, err := deletedProfileRow(ctx, q, nsID, at.ID)
		if err != nil {
			return err
		}

		if row.PurgeAfterMs > dueBy.UnixMilli() {
			return fmt.Errorf("%w: the recovery window of %s has not ended", profile.ErrNotFound, at.ID)
		}

		// inAuditedTx refused an empty list of entries.
		if err := deleteProfileAttachments(ctx, q, nsID, at.ID, e[len(e)-1]); err != nil {
			return err
		}

		return purgeProfileRows(ctx, q, profilePurge{nsID: nsID, ns: at.Namespace, id: at.ID, dueBy: dueBy})
	})
}

// profilePurge is the deleted profile that a purge removes.
type profilePurge struct {
	nsID  string
	ns    namespace.Name
	id    profile.ID
	dueBy time.Time
}

// purgeProfileRows deletes the rows of the deleted profile t in foreign-key
// order: the reads that name it, its own reads, its sources, its open
// sessions, its labels, its tags, its retractions, its revisions, its data key and the
// profile row.
func purgeProfileRows(ctx context.Context, q *db.Queries, t profilePurge) error {
	id := string(t.id)

	err := q.DeleteProfileReferencesOfTarget(ctx, db.DeleteProfileReferencesOfTargetParams{
		NamespaceID: t.nsID, TargetID: id,
	})
	if err != nil {
		return fmt.Errorf("delete reads of profile %s: %w", id, err)
	}

	err = q.DeleteProfileReferencesOfProfile(ctx, db.DeleteProfileReferencesOfProfileParams{
		NamespaceID: t.nsID, ProfileID: id,
	})
	if err != nil {
		return fmt.Errorf("delete reads by profile %s: %w", id, err)
	}

	err = q.DeleteProfileRevisionUnits(ctx, db.DeleteProfileRevisionUnitsParams{NamespaceID: t.nsID, ProfileID: id})
	if err != nil {
		return fmt.Errorf("delete sources of profile %s: %w", id, err)
	}

	err = q.DeleteProfileOpenSessionsOfProfile(ctx, db.DeleteProfileOpenSessionsOfProfileParams{
		NamespaceID: t.nsID, RootProfileID: id,
	})
	if err != nil {
		return fmt.Errorf("delete open sessions of profile %s: %w", id, err)
	}

	err = q.DeleteProfileLabels(ctx, db.DeleteProfileLabelsParams{NamespaceID: t.nsID, ProfileID: id})
	if err != nil {
		return fmt.Errorf("delete labels of profile %s: %w", id, err)
	}

	err = q.DeleteProfileTagsOfProfile(ctx, db.DeleteProfileTagsOfProfileParams{NamespaceID: t.nsID, ProfileID: id})
	if err != nil {
		return fmt.Errorf("delete tags of profile %s: %w", id, err)
	}

	err = q.DeleteProfileRetractionsOfProfile(ctx, db.DeleteProfileRetractionsOfProfileParams{
		NamespaceID: t.nsID, ProfileID: id,
	})
	if err != nil {
		return fmt.Errorf("delete retractions of profile %s: %w", id, err)
	}

	err = q.DeleteProfileRevisions(ctx, db.DeleteProfileRevisionsParams{NamespaceID: t.nsID, ProfileID: id})
	if err != nil {
		return fmt.Errorf("delete revisions of profile %s: %w", id, err)
	}

	err = q.DeleteSecretKeyOfScope(ctx, db.DeleteSecretKeyOfScopeParams{Namespace: t.ns.String(), StackID: id})
	if err != nil {
		return fmt.Errorf("delete data key of profile %s: %w", id, err)
	}

	n, err := q.PurgeProfile(ctx, db.PurgeProfileParams{NamespaceID: t.nsID, ID: id, DueByMs: t.dueBy.UnixMilli()})
	if err != nil {
		return fmt.Errorf("purge profile %s: %w", id, err)
	}

	if n == 0 {
		return profile.ErrNotFound
	}

	return nil
}

// SetSettings implements profile.Store.
func (p *Profiles) SetSettings(
	ctx context.Context, at profile.Anchor, set profile.Settings, fence namespace.Fence, e []audit.Entry,
) (profile.Profile, error) {
	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var updated profile.Profile

	var written profile.Written

	err := p.inAuditedTx(ctx, fence, e, &written, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, at.Namespace)
		if err != nil {
			return err
		}

		row, err := liveProfile(ctx, q, nsID, at.ID)
		if err != nil {
			return err
		}

		if at.Latest > 0 && int(row.Latest) != at.Latest {
			return fmt.Errorf("%w: the newest revision is %d, not %d", profile.ErrConflict, row.Latest, at.Latest)
		}

		n, err := q.SetProfileSettings(ctx, db.SetProfileSettingsParams{
			DeletionProtection: codec.Flag(set.DeletionProtection), NamespaceID: nsID, ID: string(at.ID),
			IfLatest: int64(at.Latest),
		})
		if err != nil {
			return fmt.Errorf("update profile settings: %w", err)
		}

		if n == 0 {
			return fmt.Errorf("%w: the profile changed", profile.ErrConflict)
		}

		row.DeletionProtection = codec.Flag(set.DeletionProtection)
		updated = profileOf(at.Namespace, row)
		written = profile.Written{Profile: updated, Revision: nil, Tag: nil, Labels: nil}

		return nil
	})
	if err != nil {
		return profile.Profile{}, err
	}

	return updated, nil
}

// expiredParams is the query of a page of Expired: from the start for a nil
// after, else after its position.
func expiredParams(now time.Time, after *profile.ExpiredCursor, limit int64) db.ListExpiredProfilesParams {
	q := db.ListExpiredProfilesParams{
		NowMs: now.UnixMilli(), AfterMs: -1, AfterNamespace: "", AfterID: "", PageLimit: limit,
	}

	if after != nil {
		q.AfterMs, q.AfterNamespace, q.AfterID = after.PurgeAfter.UnixMilli(), after.Namespace.String(), string(
			after.ID,
		)
	}

	return q
}
