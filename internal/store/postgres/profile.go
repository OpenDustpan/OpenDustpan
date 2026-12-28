package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

var _ profile.Store = (*Profiles)(nil)

// Profiles is the store of profiles on the database of a Store. It
// implements profile.Store. A separate type keeps its List method apart from
// the List methods of the other ports of the Store.
type Profiles struct {
	store *Store
}

// Profiles returns the store of profiles on s.
func (s *Store) Profiles() *Profiles {
	return &Profiles{store: s}
}

// profileNamespaceID returns the stable ID of the namespace ns, or
// profile.ErrNotFound.
func profileNamespaceID(ctx context.Context, q *db.Queries, ns namespace.Name) (string, error) {
	id, err := q.GetNamespaceID(ctx, ns.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return "", profile.ErrNotFound
	}

	if err != nil {
		return "", fmt.Errorf("select namespace ID: %w", err)
	}

	return id, nil
}

// liveProfile reads the live profile id of the namespace with the stable ID
// nsID.
func liveProfile(ctx context.Context, q *db.Queries, nsID string, id profile.ID) (db.Profile, error) {
	row, err := q.GetLiveProfileByID(ctx, db.GetLiveProfileByIDParams{NamespaceID: nsID, ID: string(id)})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Profile{}, profile.ErrNotFound
	}

	if err != nil {
		return db.Profile{}, fmt.Errorf("select profile: %w", err)
	}

	return row, nil
}

func insertProfileRevision(
	ctx context.Context, q *db.Queries, nsID string, ns namespace.Name, r profile.Revision,
) error {
	err := q.InsertProfileRevision(ctx, db.InsertProfileRevisionParams{
		NamespaceID: nsID, ProfileID: string(r.Profile), Number: int64(r.Number), Document: string(r.Document),
		DocumentSha256: r.SHA256, Author: r.Author, CreatedAtMs: codec.Millis(r.CreatedAt), Reason: r.Reason,
	})
	if err != nil {
		return fmt.Errorf("insert profile revision: %w", err)
	}

	if err := insertProfileReads(ctx, q, nsID, r); err != nil {
		return err
	}

	return insertProfileUnits(ctx, q, nsID, ns, r)
}

// insertProfileReads stores the reads of r. Each read must name a live
// profile of the namespace with the stable ID nsID.
//
// Defense in depth: the service resolves each read from a name of the
// document in this namespace; this check stays so that a new caller cannot
// store a read of another namespace, of a deleted profile or of the profile
// itself, and does not rely on the service.
func insertProfileReads(ctx context.Context, q *db.Queries, nsID string, r profile.Revision) error {
	if err := profile.CheckReads(r.Profile, r.Reads); err != nil {
		return err
	}

	for _, id := range r.Reads {
		_, err := liveProfile(ctx, q, nsID, id)
		if errors.Is(err, profile.ErrNotFound) {
			return fmt.Errorf("%w: read %s names no live profile of the namespace", profile.ErrInvalid, id)
		}

		if err != nil {
			return err
		}

		err = q.InsertProfileReference(ctx, db.InsertProfileReferenceParams{
			NamespaceID: nsID, ProfileID: string(r.Profile), Number: int64(r.Number), TargetID: string(id),
		})
		if err != nil {
			return fmt.Errorf("insert profile reference: %w", err)
		}
	}

	return nil
}

// profileReads reads the reads of revision number of the profile id.
func profileReads(ctx context.Context, q *db.Queries, nsID string, id profile.ID, number int) ([]profile.ID, error) {
	rows, err := q.ListProfileReferences(ctx, db.ListProfileReferencesParams{
		NamespaceID: nsID, ProfileID: string(id), Number: int64(number),
	})
	if err != nil {
		return nil, fmt.Errorf("select profile references: %w", err)
	}

	if len(rows) == 0 {
		return nil, nil
	}

	out := make([]profile.ID, 0, len(rows))
	for _, row := range rows {
		out = append(out, profile.ID(row))
	}

	return out, nil
}

// insertProfileUnits stores the sources of the blocks of r.
func insertProfileUnits(
	ctx context.Context, q *db.Queries, nsID string, ns namespace.Name, r profile.Revision,
) error {
	if err := profile.CheckUnits(ns, r.Units); err != nil {
		return err
	}

	if err := checkUnitOwners(ctx, q, ns, r.Units); err != nil {
		return err
	}

	for i := range r.Units {
		u := &r.Units[i]

		err := q.InsertProfileRevisionUnit(ctx, db.InsertProfileRevisionUnitParams{
			NamespaceID: nsID, ProfileID: string(r.Profile), Number: int64(r.Number), Block: u.Block, UnitKey: u.Key,
			Tool: u.Unit.Tool(), UnitID: u.Unit.UnitID(), UnitName: u.Unit.UnitName(),
		})
		if err != nil {
			return fmt.Errorf("insert profile source: %w", err)
		}
	}

	return nil
}

// checkUnitOwners refuses units with the ID of a stack or a workspace of
// another namespace or of another tool. A deleted one counts, because a
// restore brings it back with its ID. An ID that no row has is allowed,
// because a rollback copies the sources of an old revision.
//
// Defense in depth: the service finds each source in this namespace; this
// check stays so that a new caller cannot store a source of another
// namespace, and does not rely on the service or on the reader of the outputs.
func checkUnitOwners(ctx context.Context, q *db.Queries, ns namespace.Name, units []profile.UnitRead) error {
	if len(units) == 0 {
		return nil
	}

	tools := make(map[string]string, len(units))
	ids := make([]string, 0, len(units))

	for i := range units {
		id, tool := units[i].Unit.UnitID(), units[i].Unit.Tool()
		if known, ok := tools[id]; ok && known != tool {
			return fmt.Errorf("%w: two sources give one ID to two tools", profile.ErrInvalid)
		}

		tools[id] = tool
		ids = append(ids, id)
	}

	rows, err := q.ListUnitOwners(ctx, ids)
	if err != nil {
		return fmt.Errorf("select owners of the sources: %w", err)
	}

	for _, row := range rows {
		if row.Namespace != ns.String() || row.Tool != tools[row.ID] {
			return fmt.Errorf("%w: a source has the ID of another stack or workspace", profile.ErrInvalid)
		}
	}

	return nil
}

// profileKey names a stored profile: its ID and its namespace, by the stable
// ID and by the name.
type profileKey struct {
	nsID string
	ns   namespace.Name
	id   profile.ID
}

// profileUnits reads the sources of the blocks of the revisions rows of the
// profile k, by revision number.
func profileUnits(
	ctx context.Context, q *db.Queries, k profileKey, rows []db.ProfileRevision,
) (map[int][]profile.UnitRead, error) {
	if len(rows) == 0 {
		return map[int][]profile.UnitRead{}, nil
	}

	first, last := rows[0].Number, rows[0].Number
	for i := range rows {
		first, last = min(first, rows[i].Number), max(last, rows[i].Number)
	}

	units, err := q.ListProfileRevisionUnits(ctx, db.ListProfileRevisionUnitsParams{
		NamespaceID: k.nsID, ProfileID: string(k.id), First: first, Last: last,
	})
	if err != nil {
		return nil, fmt.Errorf("select profile sources: %w", err)
	}

	out := make(map[int][]profile.UnitRead, len(rows))

	for i := range units {
		u := &units[i]

		obj, objErr := unitObject(u.Tool, k.ns.String(), u.UnitName)
		if objErr != nil {
			return nil, objErr
		}

		number := int(u.Number)
		out[number] = append(out[number], profile.UnitRead{
			Block: u.Block, Key: u.UnitKey, Unit: obj.WithUnitID(u.UnitID),
		})
	}

	return out, nil
}

// Referrers implements profile.Store.
func (p *Profiles) Referrers(ctx context.Context, ns namespace.Name, id profile.ID) ([]profile.Referrer, error) {
	var out []profile.Referrer

	err := p.read(ctx, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, ns)
		if errors.Is(err, profile.ErrNotFound) {
			return nil
		}

		if err != nil {
			return err
		}

		rows, err := q.ListProfileReferrers(ctx, db.ListProfileReferrersParams{NamespaceID: nsID, TargetID: string(id)})
		if err != nil {
			return fmt.Errorf("select profile referrers: %w", err)
		}

		for _, row := range rows {
			out = append(out, profile.Referrer{
				ID: profile.ID(row.ID), Name: profile.Name(row.Name), Revision: int(row.Latest),
			})
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Create implements profile.Store.
func (p *Profiles) Create(
	ctx context.Context, pr profile.Profile, r profile.Revision, fence namespace.Fence, e []audit.Entry,
) (profile.Profile, error) {
	if r.Number != 1 || r.Profile != pr.ID || pr.Latest != 1 || pr.Namespace != fence.Namespace {
		return profile.Profile{}, fmt.Errorf("%w: a new profile has revision 1 of its own", profile.ErrInvalid)
	}

	written := profile.Written{Profile: pr, Revision: &r, Tag: nil, Labels: nil}

	err := p.inAuditedTx(ctx, fence, e, &written, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, pr.Namespace)
		if err != nil {
			return err
		}

		if insertErr := insertProfile(ctx, q, nsID, pr); insertErr != nil {
			return insertErr
		}

		return insertProfileRevision(ctx, q, nsID, pr.Namespace, r)
	})
	if err != nil {
		return profile.Profile{}, err
	}

	return pr, nil
}

// insertProfile adds the live profile pr to the namespace with the stable ID
// nsID. It checks the name and the limit.
func insertProfile(ctx context.Context, q *db.Queries, nsID string, pr profile.Profile) error {
	_, err := q.GetLiveProfileByName(ctx, db.GetLiveProfileByNameParams{NamespaceID: nsID, Name: string(pr.Name)})
	if err == nil {
		return fmt.Errorf("%w: the name %q is in use", profile.ErrConflict, pr.Name)
	}

	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("select profile by name: %w", err)
	}

	count, err := q.CountLiveProfiles(ctx, nsID)
	if err != nil {
		return fmt.Errorf("count profiles: %w", err)
	}

	if count >= profile.MaxProfiles {
		return fmt.Errorf("%w: a namespace holds at most %d profiles", profile.ErrLimit, profile.MaxProfiles)
	}

	err = q.InsertProfile(ctx, db.InsertProfileParams{
		NamespaceID: nsID, ID: string(pr.ID), Name: string(pr.Name), Latest: int64(pr.Latest),
		CreatedBy: pr.CreatedBy, CreatedAtMs: codec.Millis(pr.CreatedAt), UpdatedAtMs: codec.Millis(pr.UpdatedAt),
	})
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: the name %q is in use", profile.ErrConflict, pr.Name)
	}

	if err != nil {
		return fmt.Errorf("insert profile: %w", err)
	}

	return nil
}

// Get implements profile.Store.
func (p *Profiles) Get(ctx context.Context, ns namespace.Name, ref profile.Ref) (profile.Profile, error) {
	var row db.Profile

	err := p.read(ctx, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, ns)
		if err != nil {
			return err
		}

		switch {
		case ref.ID != "":
			row, err = liveProfile(ctx, q, nsID, ref.ID)
		case ref.Name != "":
			row, err = q.GetLiveProfileByName(
				ctx,
				db.GetLiveProfileByNameParams{NamespaceID: nsID, Name: string(ref.Name)},
			)
			if errors.Is(err, pgx.ErrNoRows) {
				err = profile.ErrNotFound
			}
		default:
			err = fmt.Errorf("%w: a reference names an ID or a name", profile.ErrInvalid)
		}

		return err
	})
	if err != nil {
		return profile.Profile{}, err
	}

	return codec.ProfileFromRow(ns, codec.ProfileRow(row)), nil
}

// List implements profile.Store.
func (p *Profiles) List(ctx context.Context, f profile.Filter) (profile.Page, error) {
	if f.Limit < 1 {
		return profile.Page{}, fmt.Errorf("%w: limit must be 1 or more", profile.ErrInvalid)
	}

	var rows []db.Profile

	err := p.read(ctx, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, f.Namespace)
		if err != nil {
			return err
		}

		rows, err = q.ListLiveProfiles(ctx, db.ListLiveProfilesParams{
			NamespaceID: nsID,
			AfterName:   string(f.After),
			Folder:      f.Folder,
			PageLimit:   int32(min(f.Limit+1, math.MaxInt32)), //nolint:gosec // The min bounds the value.
		})
		if err != nil {
			return fmt.Errorf("select profiles: %w", err)
		}

		return nil
	})
	if errors.Is(err, profile.ErrNotFound) {
		return profile.Page{Profiles: []profile.Profile{}, Next: ""}, nil
	}

	if err != nil {
		return profile.Page{}, err
	}

	page := profile.Page{Profiles: make([]profile.Profile, 0, min(len(rows), f.Limit)), Next: ""}

	for n := range rows {
		if n == f.Limit {
			page.Next = page.Profiles[n-1].Name

			break
		}

		page.Profiles = append(page.Profiles, codec.ProfileFromRow(f.Namespace, codec.ProfileRow(rows[n])))
	}

	return page, nil
}

// Revision implements profile.Store.
func (p *Profiles) Revision(
	ctx context.Context,
	ns namespace.Name,
	id profile.ID,
	at profile.At,
) (profile.Revision, error) {
	if err := at.Check(); err != nil {
		return profile.Revision{}, err
	}

	var rev profile.Revision

	err := p.read(ctx, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, ns)
		if err != nil {
			return err
		}

		row, err := liveProfile(ctx, q, nsID, id)
		if err != nil {
			return err
		}

		if hook := p.store.betweenProfileReads.Swap(nil); hook != nil {
			(*hook)()
		}

		number, err := revisionNumber(ctx, q, row, at)
		if err != nil {
			return err
		}

		rev, err = readRevision(ctx, q, profileKey{nsID: nsID, ns: ns, id: id}, number)

		return err
	})
	if err != nil {
		return profile.Revision{}, err
	}

	return rev, nil
}

// Revisions implements profile.Store.
func (p *Profiles) Revisions(
	ctx context.Context, ns namespace.Name, id profile.ID, before, limit int,
) ([]profile.Revision, error) {
	if limit < 1 || before < 0 {
		return nil, fmt.Errorf("%w: limit must be 1 or more and before 0 or more", profile.ErrInvalid)
	}

	if before == 0 {
		before = math.MaxInt32
	}

	var out []profile.Revision

	err := p.read(ctx, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, ns)
		if err != nil {
			return err
		}

		if _, err = liveProfile(ctx, q, nsID, id); err != nil {
			return err
		}

		rows, err := q.ListProfileRevisions(ctx, db.ListProfileRevisionsParams{
			NamespaceID:  nsID,
			ProfileID:    string(id),
			BeforeNumber: int64(before),
			PageLimit:    int32(min(limit, math.MaxInt32)), //nolint:gosec // The min bounds the value.
		})
		if err != nil {
			return fmt.Errorf("select profile revisions: %w", err)
		}

		out, err = revisionsOf(ctx, q, profileKey{nsID: nsID, ns: ns, id: id}, rows)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Save implements profile.Store.
func (p *Profiles) Save(
	ctx context.Context, at profile.Anchor, r profile.Revision, fence namespace.Fence, e []audit.Entry,
) (profile.Profile, error) {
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

		if checkErr := checkNextRevision(row, at, r); checkErr != nil {
			return checkErr
		}

		if insertErr := insertProfileRevision(ctx, q, nsID, at.Namespace, r); insertErr != nil {
			return insertErr
		}

		n, err := q.MoveProfileLatest(ctx, db.MoveProfileLatestParams{
			Next: int64(r.Number), UpdatedAtMs: codec.Millis(r.CreatedAt), NamespaceID: nsID, ID: string(at.ID),
			Base: int64(at.Latest),
		})
		if err != nil {
			return fmt.Errorf("update profile: %w", err)
		}

		if n == 0 {
			return fmt.Errorf("%w: the profile changed", profile.ErrConflict)
		}

		row.Latest, row.UpdatedAtMs = int64(r.Number), codec.Millis(r.CreatedAt)
		updated = codec.ProfileFromRow(at.Namespace, codec.ProfileRow(row))
		written = profile.Written{Profile: updated, Revision: &r, Tag: nil, Labels: nil}

		return nil
	})
	if err != nil {
		return profile.Profile{}, err
	}

	return updated, nil
}

// checkNextRevision checks that r is the revision after at.Latest, and that
// at.Latest is the newest revision of the profile in row.
func checkNextRevision(row db.Profile, at profile.Anchor, r profile.Revision) error {
	if int(row.Latest) != at.Latest {
		return fmt.Errorf("%w: the newest revision is %d, not %d", profile.ErrConflict, row.Latest, at.Latest)
	}

	if r.Number != at.Latest+1 || r.Profile != at.ID {
		return fmt.Errorf("%w: the next revision is number %d of the same profile", profile.ErrInvalid, at.Latest+1)
	}

	return nil
}

// read runs fn in one read-only snapshot. The reads of a profile are two or
// three statements that must see one state: a restore swap between them
// would read as not found.
func (p *Profiles) read(ctx context.Context, fn func(q *db.Queries) error) error {
	return p.store.inSnapshotTx(ctx, fn)
}

// inAuditedTx runs fn and appends each entry of es in the same fenced
// transaction. It checks every entry before the transaction starts. When ctx
// carries an idempotency.Completion, the transaction also stores its answer
// for written, which fn fills before it returns.
func (p *Profiles) inAuditedTx(
	ctx context.Context, fence namespace.Fence, es []audit.Entry, written *profile.Written,
	fn func(q *db.Queries) error,
) error {
	return p.store.inAuditedWrite(ctx, fence, es, func() any { return *written }, fn)
}

// inAuditedWrite runs fn and appends each entry of es in the same fenced
// transaction of the store. It checks every entry before the transaction starts.
// When ctx carries an idempotency.Completion, the transaction also stores its
// answer for the value that result returns after fn.
func (s *Store) inAuditedWrite(
	ctx context.Context, fence namespace.Fence, es []audit.Entry, result func() any, fn func(q *db.Queries) error,
) error {
	return s.inLockedProfileWrite(ctx, fence, es, result, func(locked auditlock.Tx) error {
		return fn(locked.Queries())
	})
}

// inLockedProfileWrite also lets fn append audit entries under the same lock.
func (s *Store) inLockedProfileWrite(
	ctx context.Context, fence namespace.Fence, es []audit.Entry, result func() any, fn func(auditlock.Tx) error,
) error {
	if len(es) == 0 {
		return fmt.Errorf("%w: a write needs at least one audit entry", profile.ErrInvalid)
	}

	for n := range es {
		if err := es[n].Validate(); err != nil {
			return fmt.Errorf("audit entry: %w", err)
		}

		if es[n].Namespace != fence.Namespace {
			return fmt.Errorf("%w: entry names %q, fence names %q",
				audit.ErrInvalidEntry, es[n].Namespace, fence.Namespace)
		}
	}

	// The store appends the last entry after fn, so fn appends the others.
	last := es[len(es)-1]

	return s.inFencedAuditedTxWith(ctx, fence, &last, func(locked auditlock.Tx) error {
		if err := fn(locked); err != nil {
			return err
		}

		for n := range len(es) - 1 {
			if _, err := appendAuditEntry(ctx, locked, es[n]); err != nil {
				return fmt.Errorf("append audit entry: %w", err)
			}
		}

		return finishCompletion(ctx, locked.Queries(), result())
	})
}
