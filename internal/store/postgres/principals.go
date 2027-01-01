package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

var _ principal.Store = (*Store)(nil)

// CreatePrincipal implements principal.Store.
func (s *Store) CreatePrincipal(ctx context.Context, p principal.Principal, e audit.Entry) error {
	if p.Namespace != "" {
		return fmt.Errorf("%w: a principal of a namespace goes through CreateNamespacePrincipal", principal.ErrInvalid)
	}

	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		return insertPrincipal(ctx, q, p)
	})
}

// insertPrincipal inserts p with q, and returns ErrAlreadyExists when its
// ID or its subject is taken. It returns ErrBreakGlassKind when a principal
// that is not a person is marked as a break-glass account.
func insertPrincipal(ctx context.Context, q *db.Queries, p principal.Principal) error {
	// Defense in depth: installation and namespace writes share this insert.
	// Do not rely on the service or sign-in checks. The baseline seeds its own rows.
	if p.Source == principal.SourceBuiltin || principal.IsHousekeepingSubject(p.Subject) {
		return principal.ErrReservedSubject
	}

	// Defense in depth: the service makes the subject and checks the name, and
	// the table has a constraint. This check stays so that no caller of the
	// store writes a subject with the prefix of another principal.
	if err := principal.CheckNamespaceSubject(p); err != nil {
		return err
	}

	if p.BreakGlass && p.Kind != principal.KindPerson {
		return fmt.Errorf("%w: kind %q", principal.ErrBreakGlassKind, p.Kind)
	}

	n, err := q.CreatePrincipal(ctx, db.CreatePrincipalParams{
		ID:          p.ID,
		Subject:     p.Subject,
		DisplayName: p.DisplayName,
		Kind:        string(p.Kind),
		Source:      string(p.Source),
		CreatedAtMs: codec.Millis(p.CreatedAt),
		UpdatedAtMs: codec.Millis(p.UpdatedAt),
		Namespace:   p.Namespace.String(),
		BreakGlass:  p.BreakGlass,
		Name:        p.Name(),
	})
	if err != nil {
		return fmt.Errorf("insert principal: %w", err)
	}

	if n == 0 {
		return principal.ErrAlreadyExists
	}

	return nil
}

// GetPrincipal implements principal.Store.
func (s *Store) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	row, err := s.queries.GetPrincipal(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return principal.Principal{}, principal.ErrNotFound
	}

	if err != nil {
		return principal.Principal{}, fmt.Errorf("select principal: %w", err)
	}

	return principalOf(principalRow(row)), nil
}

// GetPrincipalBySubject implements principal.Store.
func (s *Store) GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error) {
	row, err := principalRowBySubject(ctx, s.queries, subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return principal.Principal{}, principal.ErrNotFound
	}

	if err != nil {
		return principal.Principal{}, fmt.Errorf("select principal by subject: %w", err)
	}

	return principalOf(principalRow(row)), nil
}

// principalRowBySubject reads the row of the principal with the subject. It
// returns pgx.ErrNoRows for no row.
//
// Defense in depth: the unique index on the subject refuses a second
// principal. This read stays strict so that a database without the index
// never answers with one of two principals by the order of the rows.
func principalRowBySubject(
	ctx context.Context, q *db.Queries, subject string,
) (db.GetPrincipalBySubjectRow, error) {
	rows, err := q.GetPrincipalBySubject(ctx, subject)

	switch {
	case err != nil:
		return db.GetPrincipalBySubjectRow{}, err
	case len(rows) == 0:
		return db.GetPrincipalBySubjectRow{}, pgx.ErrNoRows
	case len(rows) > 1:
		return db.GetPrincipalBySubjectRow{}, principal.ErrAmbiguousSubject
	}

	return rows[0], nil
}

// ListPrincipals implements principal.Store. It reads the page and the
// total in one REPEATABLE READ snapshot.
func (s *Store) ListPrincipals(
	ctx context.Context, pq principal.Query, kind principal.Kind, source principal.Source,
) ([]principal.Principal, int64, error) {
	filter := principalFilter{kind: kind, source: source}

	return listPage(ctx, s, pq, pageReads[db.ListPrincipalsRow, principal.Principal]{
		list: func(ctx context.Context, q *db.Queries, pq principal.Query) ([]db.ListPrincipalsRow, error) {
			return listPrincipalRows(ctx, q, pq, filter)
		},
		count: func(ctx context.Context, q *db.Queries, pq principal.Query) (int64, error) {
			return countPrincipalRows(ctx, q, pq, filter)
		},
		conv: principalFromList,
	})
}

// principalFilter is the filter of the reads of the principals. An empty kind,
// source keeps every value.
type principalFilter struct {
	kind   principal.Kind
	source principal.Source
}

// listPrincipalRows reads one page of principals.
func listPrincipalRows(
	ctx context.Context, q *db.Queries, pq principal.Query, f principalFilter,
) ([]db.ListPrincipalsRow, error) {
	return q.ListPrincipals(
		ctx,
		db.ListPrincipalsParams{
			After:            pq.After,
			Low:              pq.Low,
			High:             pq.High,
			Kind:             string(f.kind),
			InstallationOnly: pq.InstallationOnly,
			RowLimit:         rowLimit(pq.Limit),
			Source:           string(f.source),
		},
	)
}

func countPrincipalRows(
	ctx context.Context, q *db.Queries, pq principal.Query, f principalFilter,
) (int64, error) {
	return q.CountPrincipals(ctx, db.CountPrincipalsParams{
		Low: pq.Low, High: pq.High, Kind: string(f.kind),
		InstallationOnly: pq.InstallationOnly,
		Source:           string(f.source),
	})
}

func principalFromList(r db.ListPrincipalsRow) principal.Principal {
	return principalOf(principalRow(r))
}

func principalFromNamespaceList(r db.ListNamespacePrincipalsRow) principal.Principal {
	return principalOf(principalRow(r))
}

// pageReads are the reads of one paged list: its rows, its total, and the
// map from a row to a domain value.
type pageReads[R, T any] struct {
	list  func(context.Context, *db.Queries, principal.Query) ([]R, error)
	count func(context.Context, *db.Queries, principal.Query) (int64, error)
	conv  func(R) T
}

// listPage reads one page and its total with r in one snapshot.
func listPage[R, T any](ctx context.Context, s *Store, pq principal.Query, r pageReads[R, T]) ([]T, int64, error) {
	var (
		out   []T
		total int64
	)

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		rows, err := r.list(ctx, q, pq)
		if err != nil {
			return fmt.Errorf("select page: %w", err)
		}

		out = mapRows(rows, r.conv)

		total, err = r.count(ctx, q, pq)
		if err != nil {
			return fmt.Errorf("count rows: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	return out, total, nil
}

// UpdatePrincipal implements principal.Store.
func (s *Store) UpdatePrincipal(ctx context.Context, p principal.Principal, e audit.Entry) error {
	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		return updatePrincipalRow(ctx, q, p, "")
	})
}

// updatePrincipalRow writes the display name and the update time of p, a
// principal of the namespace ns ("" for the installation), with q. It
// returns ErrNotFound when no such principal exists in ns.
func updatePrincipalRow(ctx context.Context, q *db.Queries, p principal.Principal, ns namespace.Name) error {
	n, err := q.UpdatePrincipal(ctx, db.UpdatePrincipalParams{
		DisplayName: p.DisplayName,
		UpdatedAtMs: codec.Millis(p.UpdatedAt),
		ID:          p.ID,
		Namespace:   ns.String(),
	})
	if err != nil {
		return fmt.Errorf("update principal: %w", err)
	}

	if n == 0 {
		return principal.ErrNotFound
	}

	return nil
}

// DeletePrincipal implements principal.Store. It ends the principal, its
// memberships and its grants, and removes its temporary administrator
// record, in the transaction of the entry.
func (s *Store) DeletePrincipal(ctx context.Context, id string, e audit.Entry) error {
	return s.endRecord(ctx, e, access.Subject{Kind: access.SubjectPrincipal, ID: id}, ending{
		record: func(q *db.Queries, at int64) (int64, error) {
			// Defense in depth: the service and the HTTP handler send a
			// break-glass account to DeleteBreakGlassWithNotice. This check
			// stays so that a caller of the store cannot delete one without
			// its notice. It does not rely on those layers.
			if err := refusePlainBreakGlassDelete(ctx, q, id); err != nil {
				return 0, err
			}

			return endInstallationPrincipal(ctx, q, id, at)
		},
		members: func(q *db.Queries, at int64) error { return endPrincipalMemberships(ctx, q, id, at) },
	})
}

// endInstallationPrincipal ends the principal id of the installation at the
// time at, and removes its temporary administrator record, so a new person
// with the same subject is not the old temporary administrator.
func endInstallationPrincipal(ctx context.Context, q *db.Queries, id string, at int64) (int64, error) {
	n, err := endPrincipal(ctx, q, id, "", at)
	if err != nil {
		return n, err
	}

	if n == 0 {
		// The write changed no row. When the principal is an enabled
		// break-glass account of the installation and the installation holds
		// no other enabled one, the conditional update kept it as the last
		// one. The read counts the scope of the principal, and a principal of
		// a namespace is not found here.
		if err := enforceBeforeEndIn(ctx, q, id, ""); err != nil {
			return 0, err
		}

		return 0, nil
	}

	if _, err := q.DeleteTempAdmin(ctx, id); err != nil {
		return 0, fmt.Errorf("delete temporary administrator record: %w", err)
	}

	return n, nil
}

// EnablePrincipal implements principal.Store.
func (s *Store) EnablePrincipal(ctx context.Context, id string, e audit.Entry) error {
	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		n, err := q.EnablePrincipal(ctx, db.EnablePrincipalParams{UpdatedAtMs: codec.Millis(e.At), ID: id})
		if err != nil {
			return fmt.Errorf("enable principal: %w", err)
		}

		if n == 1 {
			return nil
		}

		live, err := q.CountLivePrincipal(ctx, id)
		if err != nil {
			return fmt.Errorf("select principal: %w", err)
		}

		if live == 0 {
			return principal.ErrNotFound
		}

		return principal.ErrNotDisabled
	})
}

// DisablePrincipal implements principal.Store. It runs on the control path, so
// it works in maintenance mode, and the transaction journals it there.
func (s *Store) DisablePrincipal(ctx context.Context, id string, e audit.Entry) error {
	rev := revocation{kind: maintenance.RevokedPrincipal, target: id, endReason: ""}

	return s.inRevokingTx(ctx, e, rev, guardSiteAdministrator(ctx, s.facts(), func(q *db.Queries) error {
		// Defense in depth: a caller can bypass the handler and the service.
		// Check the stored flag before the generic write in this transaction.
		row, err := disableTarget(ctx, q, id)
		if err != nil {
			return err
		}
		if row.BreakGlass {
			return principal.ErrBreakGlassNeedsNotice
		}
		return disablePrincipalRow(ctx, q, id, codec.Millis(e.At))
	}))
}

func disablePrincipalRow(ctx context.Context, q *db.Queries, id string, at int64) error {
	// Defense in depth: the conditional update keeps the last enabled
	// break-glass account in its own statement, and the read after an
	// update that changed no row refuses it too. This check stays so
	// that a change of the update or of that read cannot disable the
	// last account. It does not rely on the conditional update or on the
	// read after it.
	if err := enforceBeforeEnd(ctx, q, id); err != nil {
		return err
	}

	n, err := q.DisablePrincipal(ctx, db.DisablePrincipalParams{DisabledAtMs: at, ID: id})
	if err != nil {
		return fmt.Errorf("disable principal: %w", err)
	}

	if n == 1 {
		return nil
	}

	return explainUnchangedDisable(ctx, q, id)
}

// explainUnchangedDisable runs after a disable of the principal id that
// changed no row, in the same transaction. It returns ErrNotFound when no such
// principal exists, ErrNoWorkingBreakGlass when id is an enabled break-glass
// account and its scope holds no other enabled one, and ErrDisabled when it is
// disabled already. The scope is the namespace of id: the installation or one
// namespace. A break-glass account of another scope never counts.
func explainUnchangedDisable(ctx context.Context, q *db.Queries, id string) error {
	live, err := q.CountLivePrincipal(ctx, id)
	if err != nil {
		return fmt.Errorf("select principal: %w", err)
	}

	if live == 0 {
		return principal.ErrNotFound
	}

	// The write changed no row of a principal that exists. It is either
	// disabled already, or the conditional update kept the last enabled
	// break-glass account of its scope.
	if err := principal.Enforce(ctx, principal.NewBreakGlassChange(q, id, nil)); err != nil {
		return err
	}

	return principal.ErrDisabled
}

// ending ends one record and then its memberships, at the time at.
type ending struct {
	record  func(q *db.Queries, at int64) (int64, error)
	members func(q *db.Queries, at int64) error
}

// endPrincipal ends the principal id of the namespace ns ("" for the
// installation) at the time at.
func endPrincipal(ctx context.Context, q *db.Queries, id string, ns namespace.Name, at int64) (int64, error) {
	// The check runs before the conditional write, in the same transaction.
	//
	// Defense in depth: the conditional update keeps the last enabled
	// break-glass account in its own statement, and for the installation the
	// read in endInstallationPrincipal after an update that changed no row
	// refuses it too. This check stays so that a change of the update or of
	// that read cannot end the last account. It does not rely on the
	// conditional update or on the read after it.
	if err := enforceBeforeEndIn(ctx, q, id, ns); err != nil {
		return 0, err
	}

	n, err := q.DeletePrincipal(
		ctx,
		db.DeletePrincipalParams{DeletedAtMs: nullMillis(at), ID: id, Namespace: ns.String()},
	)
	if err != nil || n == 0 {
		return n, err
	}

	// The preferences of a person go away with the person, in the same
	// transaction.
	if err := q.DeletePersonPreferences(ctx, id); err != nil {
		return 0, fmt.Errorf("delete preferences of the principal: %w", err)
	}

	// The Git host account links and the open link requests of a principal go
	// away with it too, so that an account never runs a command as an ended
	// principal.
	if err := q.DeleteForgeAccountLinksOfPrincipal(ctx, id); err != nil {
		return 0, fmt.Errorf("delete Git host account links of the principal: %w", err)
	}

	if err := q.DeleteForgeLinkRequestsOfPrincipal(ctx, id); err != nil {
		return 0, fmt.Errorf("delete link requests of the principal: %w", err)
	}

	return n, nil
}

func endPrincipalMemberships(ctx context.Context, q *db.Queries, id string, at int64) error {
	return q.EndMembershipsOfPrincipal(ctx, db.EndMembershipsOfPrincipalParams{
		RemovedAtMs: nullMillis(at), PrincipalID: id,
	})
}

func endGroup(ctx context.Context, q *db.Queries, id string, at int64) (int64, error) {
	return q.DeleteGroup(ctx, db.DeleteGroupParams{DeletedAtMs: nullMillis(at), ID: id})
}

func endGroupMemberships(ctx context.Context, q *db.Queries, id string, at int64) error {
	return q.EndMembershipsInGroup(ctx, db.EndMembershipsInGroupParams{RemovedAtMs: nullMillis(at), GroupID: id})
}

// endRecord ends one record with end.record, then its memberships with
// end.members and the grants of subject, at the time of e and in the
// transaction of e. It returns ErrNotFound when end.record ends no row.
func (s *Store) endRecord(ctx context.Context, e audit.Entry, subject access.Subject, end ending) error {
	return s.inAuditedTxOf(ctx, &e, s.endRecordTx(ctx, e, subject, end))
}

// endRecordTx returns the body of the transaction of endRecord. It locks the
// namespaces of the grants of subject before the row of the subject.
func (s *Store) endRecordTx(
	ctx context.Context, e audit.Entry, subject access.Subject, end ending,
) func(tx serverAuditTx) error {
	return func(tx serverAuditTx) error {
		locks, err := lockGrantNamespaces(ctx, tx, subject)
		if err != nil {
			return err
		}

		return s.endLockedRecord(ctx, tx.q, e, locks, end)
	}
}

// endLockedRecord ends the subject of locks as endRecord does.
func (s *Store) endLockedRecord(
	ctx context.Context, q *db.Queries, e audit.Entry, locks subjectGrantLocks, end ending,
) error {
	at := codec.Millis(e.At)

	return guardSiteAdministrator(ctx, s.facts(), func(q *db.Queries) error {
		n, err := end.record(q, at)
		if err != nil {
			return fmt.Errorf("end record: %w", err)
		}

		if n == 0 {
			return principal.ErrNotFound
		}

		if err := end.members(q, at); err != nil {
			return fmt.Errorf("end memberships: %w", err)
		}

		return revokeGrantsOf(ctx, q, locks, e)
	})(q)
}

// CreateGroup implements principal.Store.
func (s *Store) CreateGroup(ctx context.Context, g principal.Group, e audit.Entry) error {
	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		n, err := q.CreateGroup(ctx, db.CreateGroupParams{
			ID:                       g.ID,
			Name:                     g.Name,
			NameKey:                  groupNameKey(g.Name),
			Description:              g.Description,
			Source:                   string(g.Source),
			CreatedAtMs:              codec.Millis(g.CreatedAt),
			UpdatedAtMs:              codec.Millis(g.UpdatedAt),
			ClosedToIdentityProvider: g.ClosedToIdentityProvider,
		})
		if err != nil {
			return fmt.Errorf("insert group: %w", err)
		}

		if n == 0 {
			return principal.ErrAlreadyExists
		}

		return nil
	})
}

// GetGroup implements principal.Store.
func (s *Store) GetGroup(ctx context.Context, id string) (principal.Group, error) {
	row, err := s.queries.GetGroup(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return principal.Group{}, principal.ErrNotFound
	}

	if err != nil {
		return principal.Group{}, fmt.Errorf("select group: %w", err)
	}

	return groupOf(groupRow(row)), nil
}

// ListGroups implements principal.Store. It reads the page and the total
// in one REPEATABLE READ snapshot.
func (s *Store) ListGroups(ctx context.Context, pq principal.Query) ([]principal.Group, int64, error) {
	return listPage(ctx, s, pq, pageReads[db.ListGroupsRow, principal.Group]{
		list: listGroupRows, count: countGroupRows, conv: groupFromList,
	})
}

func listGroupRows(ctx context.Context, q *db.Queries, pq principal.Query) ([]db.ListGroupsRow, error) {
	return q.ListGroups(
		ctx,
		db.ListGroupsParams{After: pq.After, Low: pq.Low, High: pq.High, RowLimit: rowLimit(pq.Limit)},
	)
}

func countGroupRows(ctx context.Context, q *db.Queries, pq principal.Query) (int64, error) {
	return q.CountGroups(ctx, db.CountGroupsParams{Low: pq.Low, High: pq.High})
}

func groupFromList(r db.ListGroupsRow) principal.Group { return groupOf(groupRow(r)) }

// UpdateGroup implements principal.Store. It refuses a name that another
// group holds without regard to case, in the same transaction as the write. It
// runs check there before it opens a closed group.
func (s *Store) UpdateGroup(
	ctx context.Context, g principal.Group, e audit.Entry, check principal.MemberCheck,
) error {
	key := groupNameKey(g.Name)

	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		holder, err := q.GroupIDByNameKey(ctx, key)

		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return fmt.Errorf("select group by name: %w", err)
		case holder != g.ID:
			return principal.ErrAlreadyExists
		default:
		}

		if openErr := checkGroupOpen(ctx, q, g, check); openErr != nil {
			return openErr
		}

		n, err := q.UpdateGroup(ctx, db.UpdateGroupParams{
			Name:                     g.Name,
			NameKey:                  key,
			Description:              g.Description,
			ClosedToIdentityProvider: g.ClosedToIdentityProvider,
			UpdatedAtMs:              codec.Millis(g.UpdatedAt),
			ID:                       g.ID,
		})
		if isUniqueViolation(err) {
			return principal.ErrAlreadyExists
		}

		if err != nil {
			return fmt.Errorf("update group: %w", err)
		}

		if n == 0 {
			return principal.ErrNotFound
		}

		return nil
	})
}

// checkGroupOpen runs check when the write of g opens a group that is closed to
// the identity provider now. It refuses such a write that has no check.
func checkGroupOpen(ctx context.Context, q *db.Queries, g principal.Group, check principal.MemberCheck) error {
	if g.ClosedToIdentityProvider {
		return nil
	}

	row, err := q.GetGroupClaimState(ctx, g.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return principal.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("select the switch of the group: %w", err)
	}

	if !row.ClosedToIdentityProvider {
		return nil
	}

	if check == nil {
		return fmt.Errorf("%w: the group is closed to the identity provider, and the change does not open it",
			principal.ErrInvalid)
	}

	return check(ctx, grantReads{q: q})
}

// DeleteGroup implements principal.Store. It ends the group, its
// memberships and its grants in the transaction of the entry.
func (s *Store) DeleteGroup(ctx context.Context, id string, e audit.Entry) error {
	subject := access.Subject{Kind: access.SubjectGroup, ID: id}
	end := ending{
		record:  func(q *db.Queries, at int64) (int64, error) { return endGroup(ctx, q, id, at) },
		members: func(q *db.Queries, at int64) error { return endGroupMemberships(ctx, q, id, at) },
	}

	return s.inBreakGlassGroupTx(ctx, e, s.guardBreakGlassGroup(ctx, id, s.endRecordTx(ctx, e, subject, end)))
}

// AddMember implements principal.Store. It checks the group and the
// principal, runs the cover check, and runs more, in the same transaction as the insert. An empty source or state
// defaults to local and active. A nil check returns ErrInvalid and writes nothing.
func (s *Store) AddMember(
	ctx context.Context, m principal.Membership, e audit.Entry, check principal.MemberCheck, more principal.MemberAudit,
) error {
	if err := validServerEntry(e); err != nil {
		return err
	}

	if check == nil {
		return principal.ErrInvalid
	}

	return runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		if err := groupAndPrincipalExist(ctx, tx.q, m.GroupID, m.PrincipalID); err != nil {
			return err
		}

		if err := check(ctx, grantReads{q: tx.q}); err != nil {
			return err
		}

		entry, merr := memberChanges(ctx, tx.q, e, more)
		if merr != nil {
			return merr
		}

		m = m.WithDefaults()

		if verr := m.Validate(); verr != nil {
			return verr
		}

		n, ierr := tx.q.AddGroupMember(ctx, db.AddGroupMemberParams{
			GroupID:       m.GroupID,
			PrincipalID:   m.PrincipalID,
			AddedAtMs:     codec.Millis(m.AddedAt),
			Source:        string(m.Source),
			SourceID:      m.SourceID,
			State:         string(m.State),
			SuspendedAtMs: codec.OptionalMillis(m.SuspendedAt),
			Pinned:        m.Pinned,
		})
		if ierr != nil {
			return fmt.Errorf("insert group member: %w", ierr)
		}

		if n == 0 {
			return principal.ErrAlreadyExists
		}

		return appendMemberAudit(ctx, tx, entry)
	})
}

// memberChanges returns e with the changes of more appended to a copy, so
// the caller entry keeps its changes. It runs more only when more is not
// nil.
func memberChanges(
	ctx context.Context, q *db.Queries, e audit.Entry, more principal.MemberAudit,
) (audit.Entry, error) {
	changes := append([]audit.Change(nil), e.Changes...)
	if more != nil {
		extra, err := more(ctx, grantReads{q: q})
		if err != nil {
			return audit.Entry{}, err
		}

		changes = append(changes, extra...)
	}

	entry := e
	entry.Changes = changes

	return entry, nil
}

// appendMemberAudit validates the entry of the insert and appends it in the
// locked transaction tx.
func appendMemberAudit(ctx context.Context, tx serverAuditTx, entry audit.Entry) error {
	if _, err := appendServerEntry(ctx, tx, entry); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	return nil
}

// groupAndPrincipalExist returns ErrNotFound when the group or the principal
// does not exist, and ErrManagedByDirectory when a directory keeps the
// group.
func groupAndPrincipalExist(ctx context.Context, q *db.Queries, groupID, principalID string) error {
	if err := localGroup(ctx, q, groupID); err != nil {
		return err
	}

	row, err := q.GetPrincipal(ctx, principalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("principal: %w", principal.ErrNotFound)
	}

	if err != nil {
		return fmt.Errorf("select principal: %w", err)
	}

	if row.Namespace != "" {
		return fmt.Errorf("%w: a principal of a namespace cannot be a member of a group", principal.ErrInvalid)
	}

	// Defense in depth: the HTTP handler and the principal service refuse a
	// housekeeping principal too. This check stays in the transaction of the
	// write so that a caller that skips both cannot give it the grants of a
	// group. The store writes no entry for the refusal: the transaction rolls
	// back, and the service writes the denied entry.
	return principal.RefuseHousekeepingMember(row.ID, row.Subject)
}

// localGroup returns ErrNotFound when the group groupID does not exist, and
// ErrManagedByDirectory, with the name of the directory, when its source is
// not local.
func localGroup(ctx context.Context, q *db.Queries, groupID string) error {
	source, err := q.GroupSource(ctx, groupID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("group: %w", principal.ErrNotFound)
	}

	if err != nil {
		return fmt.Errorf("select group source: %w", err)
	}

	if principal.Source(source) != principal.SourceLocal {
		return fmt.Errorf("%w: the %s directory keeps the members of group %s. Change them in %s",
			principal.ErrManagedByDirectory, source, groupID, source)
	}

	return nil
}

// RemoveMember implements principal.Store. It ends the membership in the
// transaction of the entry.
func (s *Store) RemoveMember(ctx context.Context, groupID, principalID string, e audit.Entry) error {
	return s.inBreakGlassGroupTx(
		ctx,
		e,
		s.guardBreakGlassGroup(
			ctx,
			groupID,
			onQueries(guardSiteAdministrator(ctx, s.facts(), func(q *db.Queries) error {
				if err := localGroup(ctx, q, groupID); err != nil {
					return err
				}

				n, err := q.RemoveGroupMember(ctx, db.RemoveGroupMemberParams{
					RemovedAtMs: nullMillis(codec.Millis(e.At)),
					GroupID:     groupID,
					PrincipalID: principalID,
				})
				if err != nil {
					return fmt.Errorf("end group member: %w", err)
				}

				if n == 0 {
					return principal.ErrNotFound
				}

				return nil
			})),
		),
	)
}

// ListMembers implements principal.Store. It reads the group, the page and
// the total in one REPEATABLE READ snapshot.
func (s *Store) ListMembers(
	ctx context.Context,
	groupID string,
	pq principal.Query,
) ([]principal.Member, int64, error) {
	var (
		out   []principal.Member
		total int64
	)

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		_, err := q.GroupSource(ctx, groupID)
		if errors.Is(err, pgx.ErrNoRows) {
			return principal.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("select group: %w", err)
		}

		rows, err := q.ListGroupMembers(ctx, db.ListGroupMembersParams{
			GroupID: groupID, After: pq.After, Low: pq.Low, High: pq.High, RowLimit: rowLimit(pq.Limit),
		})
		if err != nil {
			return fmt.Errorf("select group members: %w", err)
		}

		out = mapRows(rows, func(r db.ListGroupMembersRow) principal.Member {
			return principal.Member{
				AddedAt:     codec.FromMillis(r.AddedAtMs),
				SuspendedAt: codec.FromOptionalMillis(r.MemberSuspendedAtMs),
				GroupID:     groupID,
				PrincipalID: r.ID,
				Source:      principal.MembershipSource(r.MemberSource),
				SourceID:    r.MemberSourceID,
				State:       principal.MembershipState(r.MemberState),
				Pinned:      r.MemberPinned,
				Principal: principalOf(principalFields{
					id: r.ID, subject: r.Subject, displayName: r.DisplayName, kind: r.Kind, source: r.Source,
					createdAtMs: r.CreatedAtMs, updatedAtMs: r.UpdatedAtMs, groupCount: r.GroupCount,
					disabledAtMs: r.DisabledAtMs.Int64, namespace: r.Namespace, breakGlass: r.BreakGlass, name: r.Name,
				}),
			}
		})

		total, err = q.CountGroupMembers(ctx, db.CountGroupMembersParams{GroupID: groupID, Low: pq.Low, High: pq.High})
		if err != nil {
			return fmt.Errorf("count group members: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	return out, total, nil
}

// ListGroupsOf implements principal.Store. It reads the principal, the
// page and the total in one REPEATABLE READ snapshot.
func (s *Store) ListGroupsOf(
	ctx context.Context,
	principalID string,
	pq principal.Query,
) ([]principal.Group, int64, error) {
	var (
		out   []principal.Group
		total int64
	)

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		principals, err := q.PrincipalExists(ctx, principalID)
		if err != nil {
			return fmt.Errorf("count principals: %w", err)
		}

		if principals == 0 {
			return principal.ErrNotFound
		}

		rows, err := q.ListGroupsOfPrincipal(ctx, db.ListGroupsOfPrincipalParams{
			PrincipalID: principalID, After: pq.After, Low: pq.Low, High: pq.High, RowLimit: rowLimit(pq.Limit),
		})
		if err != nil {
			return fmt.Errorf("select groups of principal: %w", err)
		}

		out = mapRows(rows, func(r db.ListGroupsOfPrincipalRow) principal.Group { return groupOf(groupRow(r)) })

		total, err = q.CountGroupsOfPrincipal(ctx, db.CountGroupsOfPrincipalParams{
			PrincipalID: principalID, Low: pq.Low, High: pq.High,
		})
		if err != nil {
			return fmt.Errorf("count groups of principal: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	return out, total, nil
}

// IsActiveMemberOfAny implements principal.Store. It counts the memberships in
// effect (not ended, state active, group not deleted) in one query.
func (s *Store) IsActiveMemberOfAny(ctx context.Context, principalID string, groupIDs []string) (bool, error) {
	if len(groupIDs) > principal.MaxMembershipGroupIDs {
		return false, fmt.Errorf("%w: %d group IDs, at most %d", principal.ErrInvalid, len(groupIDs),
			principal.MaxMembershipGroupIDs)
	}

	if len(groupIDs) == 0 {
		return false, nil
	}

	var count int64

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		var err error

		count, err = q.CountActiveMembershipsInGroups(ctx, db.CountActiveMembershipsInGroupsParams{
			PrincipalID: principalID, GroupIds: groupIDs,
		})
		if err != nil {
			return fmt.Errorf("count active memberships: %w", err)
		}

		return nil
	})
	if err != nil {
		return false, err
	}

	return count > 0, nil
}

// ListActiveGroupIDsOf implements principal.Store. It reads the principal
// and the names in one REPEATABLE READ snapshot.
func (s *Store) ListActiveGroupIDsOf(ctx context.Context, principalID string) ([]string, error) {
	var out []string

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		principals, err := q.PrincipalExists(ctx, principalID)
		if err != nil {
			return fmt.Errorf("count principals: %w", err)
		}

		if principals == 0 {
			return principal.ErrNotFound
		}

		out, err = q.ListActiveGroupIDsOfPrincipal(ctx, principalID)
		if err != nil {
			return fmt.Errorf("select active group IDs of principal: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// principalFields are the columns of a principal that every read selects.
type principalFields struct {
	id, subject, displayName, kind, source string
	createdAtMs, updatedAtMs, groupCount   int64
	// disabledAtMs is 0 when the column is NULL.
	disabledAtMs int64
	namespace    string
	breakGlass   bool
	name         string
}

// principalRow maps any generated principal row to its fields. The reads
// select the same columns, so sqlc generates one type for each of them.
func principalRow[T db.GetPrincipalRow | db.GetPrincipalBySubjectRow | db.ListNamespacePrincipalsRow | db.ListPrincipalsRow](
	row T,
) principalFields {
	r := db.GetPrincipalRow(row)

	return principalFields{
		id: r.ID, subject: r.Subject, displayName: r.DisplayName, kind: r.Kind, source: r.Source,
		createdAtMs: r.CreatedAtMs, updatedAtMs: r.UpdatedAtMs, groupCount: r.GroupCount,
		disabledAtMs: r.DisabledAtMs.Int64, namespace: r.Namespace, breakGlass: r.BreakGlass, name: r.Name,
	}
}

// principalOf maps the columns of a principal to a principal.
func principalOf(f principalFields) principal.Principal {
	p := principal.Principal{
		CreatedAt:   codec.FromMillis(f.createdAtMs),
		UpdatedAt:   codec.FromMillis(f.updatedAtMs),
		DisabledAt:  codec.FromOptionalMillis(f.disabledAtMs),
		ID:          f.id,
		Subject:     f.subject,
		DisplayName: f.displayName,
		Kind:        principal.Kind(f.kind),
		Source:      principal.Source(f.source),
		Namespace:   namespace.Name(f.namespace),
		GroupCount:  f.groupCount,
		BreakGlass:  f.breakGlass,
	}

	return p.WithStoredName(f.name)
}

// groupRow maps any generated group row to the row of GetGroup.
func groupRow[T db.GetGroupRow | db.ListGroupsRow | db.ListGroupsOfPrincipalRow](row T) db.GetGroupRow {
	return db.GetGroupRow(row)
}

// groupOf maps the columns of a group to a group.
func groupOf(row db.GetGroupRow) principal.Group {
	return principal.Group{
		CreatedAt:                codec.FromMillis(row.CreatedAtMs),
		UpdatedAt:                codec.FromMillis(row.UpdatedAtMs),
		ID:                       row.ID,
		Name:                     row.Name,
		Description:              row.Description,
		Source:                   principal.Source(row.Source),
		MemberCount:              row.MemberCount,
		ClosedToIdentityProvider: row.ClosedToIdentityProvider,
	}
}

// mapRows maps each generated row to a domain value.
func mapRows[R, T any](rows []R, f func(R) T) []T {
	out := make([]T, 0, len(rows))
	for i := range rows {
		out = append(out, f(rows[i]))
	}

	return out
}

// nullMillis maps a time in Unix milliseconds to a nullable column.
func nullMillis(ms int64) pgtype.Int8 {
	return pgtype.Int8{Int64: ms, Valid: true}
}

// rowLimit maps the row limit of a page query to the LIMIT parameter. A
// page holds at most principal.MaxLimit+1 rows, so the cap never applies.
func rowLimit(limit int) int32 {
	if limit > math.MaxInt32 {
		return math.MaxInt32
	}

	return int32(limit) //nolint:gosec // The branch above bounds the value.
}

// groupNameKey returns the key that makes group names unique without regard
// to case. Group names hold ASCII only (principal.ValidateGroupName).
func groupNameKey(name string) string {
	return strings.ToLower(name)
}

// uniqueViolation is the SQLSTATE of a PostgreSQL unique violation.
const uniqueViolation = "23505"

// checkViolation is the SQLSTATE of a PostgreSQL check violation.
const checkViolation = "23514"

// isUniqueViolation reports whether err is a unique violation of the
// driver.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError

	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolation
}

// isCheckViolation reports whether err is a check violation of the driver.
func isCheckViolation(err error) bool {
	var pgErr *pgconn.PgError

	return errors.As(err, &pgErr) && pgErr.Code == checkViolation
}

// guardSiteAdministrator returns the body of a transaction that runs change,
// which ends a principal, a membership, a grant or a way to sign in, and
// returns access.ErrLastSiteAdministrator when the change takes the last site
// administrator, or the last one that can sign in and whose role has no end.
// The count runs in the transaction of the change, so a change that commits
// first is in the count. An installation with no site administrator before the
// change refuses nothing. With holders of the role and no lasting one before
// the change, only the end of the last holder is refused.
//
// The guard is correct only because its callers take the lock of the server
// audit scope (LockServerAuditScope, a transaction-level advisory lock) before
// they run change, and so before the first count. That lock serializes two
// removals of two administrators, and under READ COMMITTED the second count
// reads a new snapshot after the lock, so it sees the commit of the first. A
// new caller in a transaction that does not take this lock would make the guard
// race: take the lock first.
func guardSiteAdministrator(
	ctx context.Context, facts signinpath.Facts, change func(q *db.Queries) error,
) func(q *db.Queries) error {
	return guardSiteAdministratorExcept(ctx, facts, change, func(*db.Queries) error {
		return access.ErrLastSiteAdministrator
	})
}

// guardSiteAdministratorExcept is guardSiteAdministrator for a change with an
// exception. When the change takes the last site administrator that can sign
// in, noneLasting decides: nil lets the change pass. The end of the last holder
// of the role has no exception.
func guardSiteAdministratorExcept(
	ctx context.Context, facts signinpath.Facts, change, noneLasting func(q *db.Queries) error,
) func(q *db.Queries) error {
	return func(q *db.Queries) error {
		before, err := countSiteAdministrators(ctx, facts, q)
		if err != nil {
			return err
		}

		if changeErr := change(q); changeErr != nil {
			return changeErr
		}

		if before.Holders == 0 {
			return nil
		}

		after, err := countSiteAdministrators(ctx, facts, q)
		if err != nil {
			return err
		}

		if after.Holders == 0 {
			return access.ErrLastSiteAdministrator
		}

		if before.Lasting > 0 && after.Lasting == 0 {
			return noneLasting(q)
		}

		return nil
	}
}

// inGuardedServerAuditTx is inServerAuditTx for a write that can take the
// sign-in of a site administrator: it refuses the write with
// access.ErrLastSiteAdministrator, as guardSiteAdministrator does. The lock of
// the server audit scope comes before the first count.
func (s *Store) inGuardedServerAuditTx(ctx context.Context, fn func(tx serverAuditTx) error) error {
	return s.inServerAuditTx(ctx, func(tx serverAuditTx) error {
		return guardSiteAdministrator(ctx, s.facts(), func(*db.Queries) error { return fn(tx) })(tx.q)
	})
}

// countSiteAdministrators counts the holders of the role site-administrator,
// and those of them that can sign in and whose role has no end.
func countSiteAdministrators(
	ctx context.Context, facts signinpath.Facts, q *db.Queries,
) (db.CountSiteAdministratorsRow, error) {
	able, err := signInAdministrators(ctx, facts, q)
	if err != nil {
		return db.CountSiteAdministratorsRow{}, err
	}

	n, err := q.CountSiteAdministrators(ctx, db.CountSiteAdministratorsParams{
		Role: access.RoleSiteAdministrator, CanSignIn: able,
	})
	if err != nil {
		return db.CountSiteAdministratorsRow{}, fmt.Errorf("count site administrators: %w", err)
	}

	return n, nil
}

// signInAdministrators returns the IDs of the site administrators that can sign
// in, in the form of signinpath.JoinIDs. It reads the providers and the setting
// of the password sign-in in the transaction of q. The count of the last site
// administrator and the warning before it expires both use it.
func signInAdministrators(ctx context.Context, facts signinpath.Facts, q *db.Queries) (string, error) {
	rd := signInPathReader{q: q}

	providers, err := rd.providers(ctx)
	if err != nil {
		return "", err
	}

	stored, _, err := rd.PasswordSignInStored(ctx)
	if err != nil {
		return "", err
	}

	in := facts.SignIn(providers, stored)

	ids, err := q.ListSiteAdministratorsWithSignIn(ctx, db.ListSiteAdministratorsWithSignInParams{
		Role: access.RoleSiteAdministrator, PasswordSignIn: in.Password, Providers: in.Providers,
	})
	if err != nil {
		return "", fmt.Errorf("list the site administrators that can sign in: %w", err)
	}

	return signinpath.JoinIDs(ids), nil
}

// SetSignInFacts sets the values of the configuration that decide who can sign
// in. The server sets them before it serves a request. With no facts, a person
// of a provider of the configuration does not count as a site administrator that
// can sign in. More than one server can use the store in one process, so the
// call is safe beside each other method. The last value wins.
func (s *Store) SetSignInFacts(facts signinpath.Facts) { s.signInFacts.Store(&facts) }

// facts returns the values that SetSignInFacts set last. A write
// reads them one time, so the counts before and after its change use the same
// values.
func (s *Store) facts() signinpath.Facts {
	if set := s.signInFacts.Load(); set != nil {
		return *set
	}

	return signinpath.NewFacts(nil, nil)
}
