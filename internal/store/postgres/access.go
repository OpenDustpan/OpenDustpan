package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

var (
	_ access.Store            = (*Store)(nil)
	_ access.Callers          = (*Store)(nil)
	_ access.RecordingCreator = (*Store)(nil)
)

// CreateGrant implements access.GrantStore. It runs check in the
// transaction of the write, after the grant lock and the fence check.
func (s *Store) CreateGrant(
	ctx context.Context, g access.Grant, fence namespace.Fence, e audit.Entry, check access.GrantCheck,
) error {
	return s.inGrantTx(ctx, g.Object.Namespace(), fence, e, func(q *db.Queries) error {
		if err := runCheck(ctx, q, check); err != nil {
			return err
		}

		return insertGrant(ctx, q, g)
	})
}

// CreateGrantWithTrust implements access.GrantStore.
func (s *Store) CreateGrantWithTrust(
	ctx context.Context, g access.Grant, d access.TrustDecision, e audit.Entry, check access.GrantCheck,
) error {
	// Defense in depth: the service always gives a check, and it gives a trust
	// only for a group and an object of the installation. This guard stays so
	// that a new caller cannot write a trust that no check approved.
	if check == nil || g.Subject.Kind != access.SubjectGroup || g.Object.Namespace() != "" {
		return fmt.Errorf("%w: a grant with a trust needs a check, a group and the installation", access.ErrInvalid)
	}

	first := e

	return s.inAuditedTxOf(ctx, &first, func(tx serverAuditTx) error {
		q := tx.q

		if err := runCheck(ctx, q, check); err != nil {
			return err
		}

		if err := insertGrant(ctx, q, g); err != nil {
			return err
		}

		changed, err := decideGroupTrust(ctx, q, g.Subject.ID, d.Trust, d.Entry.At)
		if err != nil {
			return err
		}

		second := d.Entry
		second.Changes = append(slices.Clone(d.Entry.Changes), changed)

		if _, err := appendServerEntry(ctx, tx, second); err != nil {
			return fmt.Errorf("append the entry of the trust: %w", err)
		}

		return nil
	})
}

// runCheck runs check, when it is not nil, with reads in the transaction of
// q. The caller holds the grant lock and, inside a namespace, the fence.
func runCheck(ctx context.Context, q *db.Queries, check access.GrantCheck) error {
	if check == nil {
		return nil
	}

	return check(ctx, grantReads{q: q})
}

// grantReads implements access.GrantReads with the queries of one
// transaction, or of the pool.
type grantReads struct {
	q *db.Queries
}

var (
	_ access.GrantReads    = grantReads{q: nil}
	_ access.ReachReads    = grantReads{q: nil}
	_ principal.GroupReads = grantReads{q: nil}
)

// ActsAs implements principal.GroupReads with the rule of access.ActsAs.
func (r grantReads) ActsAs(ctx context.Context, groupID string) ([]string, error) {
	ids, err := access.ActsAs(ctx, r, access.Subject{Kind: access.SubjectGroup, ID: groupID}, time.Now())
	if err != nil {
		return nil, fmt.Errorf("read what group %q acts as: %w", groupID, err)
	}

	return ids, nil
}

// UnitCollectionID implements access.GrantReads.
func (r grantReads) UnitCollectionID(ctx context.Context, unitID string) (string, bool, error) {
	id, err := r.q.UnitCollectionID(ctx, unitID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("select collection of unit: %w", err)
	}

	return id, true, nil
}

// GetPrincipal reads the principal with the ID id in the transaction of a
// write: a grant check reads the namespace of a subject there.
func (r grantReads) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	row, err := r.q.GetPrincipal(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return principal.Principal{}, principal.ErrNotFound
	}

	if err != nil {
		return principal.Principal{}, fmt.Errorf("select principal: %w", err)
	}

	return principalOf(principalRow(row)), nil
}

// GetPrincipalBySubject implements access.ReachReads.
func (r grantReads) GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error) {
	row, err := principalRowBySubject(ctx, r.q, subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return principal.Principal{}, principal.ErrNotFound
	}

	if err != nil {
		return principal.Principal{}, fmt.Errorf("select principal by subject: %w", err)
	}

	return principalOf(principalRow(row)), nil
}

// ListNamespacePrincipals implements access.ReachReads. It reads the page and
// the total with the queries of the transaction, without a new transaction.
func (r grantReads) ListNamespacePrincipals(
	ctx context.Context, ns namespace.Name, pq principal.Query,
) ([]principal.Principal, int64, error) {
	if ns == "" {
		return nil, 0, fmt.Errorf("%w: no namespace", principal.ErrInvalid)
	}

	rows, err := listNamespacePrincipalRows(ctx, r.q, ns, pq)
	if err != nil {
		return nil, 0, fmt.Errorf("select page: %w", err)
	}

	total, err := countNamespacePrincipalRows(ctx, r.q, ns, pq)
	if err != nil {
		return nil, 0, fmt.Errorf("count rows: %w", err)
	}

	return mapRows(rows, principalFromNamespaceList), total, nil
}

// UnitObjects implements access.ReachReads.
func (r grantReads) UnitObjects(ctx context.Context, ids []string) (map[string]identity.Object, error) {
	split := splitUnitIDs(ids)
	out := make(map[string]identity.Object, len(ids))
	if len(split.stacks) == 0 && len(split.workspaces) == 0 {
		return out, nil
	}
	if err := unitStacksWith(ctx, r.q, split.stacks, out); err != nil {
		return nil, err
	}
	if err := unitWorkspacesWith(ctx, r.q, split.workspaces, out); err != nil {
		return nil, err
	}
	return out, nil
}

// UnitID implements access.ReachReads.
func (r grantReads) UnitID(ctx context.Context, obj identity.Object) (string, bool, error) {
	if !obj.IsUnit() {
		return "", false, nil
	}
	return unitIDWith(ctx, r.q, obj)
}

// CollectionID implements access.ReachReads.
func (r grantReads) CollectionID(ctx context.Context, coll identity.Object) (string, bool, error) {
	if !coll.IsCollection() {
		return "", false, fmt.Errorf("collection id of %s: %w", coll, identity.ErrInvalidObject)
	}
	name, err := collection.ParseName(coll.CollectionName())
	if err != nil {
		return "", false, fmt.Errorf("collection id of %s: %w", coll, err)
	}
	row, err := r.q.GetCollection(ctx, db.GetCollectionParams{
		Namespace: coll.Namespace().String(),
		NameKey:   name.Key(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("collection id of %s: %w", coll, err)
	}
	return row.ID, true, nil
}

// CollectionOf implements access.ReachReads.
func (r grantReads) CollectionOf(ctx context.Context, unit identity.Object) (string, bool, error) {
	if !unit.IsUnit() {
		return "", false, fmt.Errorf("collection of %s: %w", unit, identity.ErrInvalidObject)
	}

	id := unit.UnitID()
	if id != "" {
		ref, err := unitCollection(ctx, r.q, collection.UnitRef{
			Namespace: unit.Namespace(),
			Tool:      unit.Tool(),
			Name:      unit.UnitName(),
		}, id)
		if errors.Is(err, collection.ErrNoCollection) {
			return "", false, nil
		}
		if err != nil {
			return "", false, fmt.Errorf("collection of %s: %w", unit, err)
		}

		return ref.Name.String(), true, nil
	}

	unitID, found, err := unitIDWith(ctx, r.q, unit)
	if err != nil {
		return "", false, fmt.Errorf("collection of %s: %w", unit, err)
	}
	if !found {
		return "", false, nil
	}

	name, err := r.q.GetUnitCollection(ctx, unitID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("collection of %s: %w", unit, err)
	}

	return name, true, nil
}

// insertGrant inserts g with q.
func insertGrant(ctx context.Context, q *db.Queries, g access.Grant) error {
	// Defense in depth: the service mints the ID and the CHECK constraint of
	// the grants table refuses a bad one too. This check stays so that an ID
	// from a bad generator answers a domain error and never a driver error.
	// It does not rely on the service or on the constraint. The text holds no
	// part of the ID.
	if !access.ValidGrantID(g.ID) {
		return fmt.Errorf("%w: the grant ID is not a grant ID", access.ErrInvalid)
	}

	kind, ok := access.KindOf(g.Object)
	if !ok {
		return fmt.Errorf("%w: object %q takes no grant", access.ErrInvalid, g.Object.String())
	}

	target, err := targetOf(g.Object)
	if err != nil {
		return err
	}

	ended, err := q.CountEndedGrantRecords(ctx, db.CountEndedGrantRecordsParams{
		SubjectKind: string(g.Subject.Kind), SubjectID: g.Subject.ID, Role: g.Role,
	})
	if err != nil {
		return fmt.Errorf("read records of grant: %w", err)
	}

	if ended > 0 {
		return fmt.Errorf(
			"%w: the subject %s or the role %q was deleted",
			access.ErrNotFound,
			g.Subject.String(),
			g.Role,
		)
	}

	if fitErr := subjectFitsObject(ctx, q, g); fitErr != nil {
		return fitErr
	}

	expiresAtMs, hasExpiry, err := codec.ExpiryToMs(g.ExpiresAt)
	if err != nil {
		return err
	}
	n, err := createGrantRow(ctx, q, db.CreateGrantParams{
		ID:          g.ID,
		Subject:     g.Subject.String(),
		SubjectKind: string(g.Subject.Kind),
		SubjectID:   g.Subject.ID,
		Role:        g.Role,
		Object:      g.Object.String(),
		Target:      target,
		ObjectKind:  string(kind),
		Namespace:   g.Object.Namespace().String(),
		Condition:   toNullText(g.Condition),
		CreatedAtMs: codec.Millis(g.CreatedAt),
		CreatedBy:   g.CreatedBy,
		ExpiresAtMs: pgtype.Int8{Int64: expiresAtMs, Valid: hasExpiry},
	})
	if err != nil {
		return err
	}

	if n == 0 {
		return access.ErrAlreadyExists
	}

	return nil
}

// createGrantRow inserts the grant row of params and returns the number of
// rows it wrote. A row that breaks a CHECK of the grants table, for example
// an ID that is not of the grant ID shape, returns access.ErrInvalid. The
// text names no driver message and no part of the row. Defense in depth: the
// service and insertGrant check the shape of the ID too; this translation
// stays so that a caller that skips them never sees a driver error.
func createGrantRow(ctx context.Context, q *db.Queries, params db.CreateGrantParams) (int64, error) {
	n, err := q.CreateGrant(ctx, params)
	if isCheckViolation(err) {
		return 0, fmt.Errorf("%w: the grant row breaks a check of the grants table", access.ErrInvalid)
	}

	if err != nil {
		return 0, fmt.Errorf("insert grant: %w", err)
	}

	return n, nil
}

// subjectFitsObject returns ErrInvalid when the subject of g is a principal
// of a namespace and the object of g is not that namespace or an object
// inside it. It reads the namespace of the principal in the transaction of
// the grant, so a grant cannot race the record it checks.
func subjectFitsObject(ctx context.Context, q *db.Queries, g access.Grant) error {
	if g.Subject.Kind != access.SubjectPrincipal {
		return nil
	}

	ns, err := q.GetPrincipalNamespace(ctx, g.Subject.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		// The Service checks that the subject exists.
		return nil
	}

	if err != nil {
		return fmt.Errorf("select namespace of principal: %w", err)
	}

	if ns != "" && ns != g.Object.Namespace().String() {
		return fmt.Errorf("%w: %s is a principal of the namespace %q, and can only hold grants inside it",
			access.ErrInvalid, g.Subject.String(), ns)
	}

	return nil
}

// GetGrant implements access.GrantStore.
func (s *Store) GetGrant(ctx context.Context, id string) (access.Grant, error) {
	// Defense in depth: the service and the HTTP handler check the shape of the
	// ID too. This check stays so that a new caller of the store cannot read
	// or end a grant by a text that is not a grant ID. It does not rely on the
	// service, the handler or the CHECK constraint of the grants table.
	if !access.ValidGrantID(id) {
		return access.Grant{}, fmt.Errorf("get grant: %w", access.ErrInvalid)
	}

	row, err := s.queries.GetGrant(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return access.Grant{}, access.ErrNotFound
	}

	if err != nil {
		return access.Grant{}, fmt.Errorf("select grant: %w", err)
	}

	return fromGrantRow(grantRow(row))
}

// RevokeGrant implements access.GrantStore. It runs check, then ends the grant in the
// transaction of the entry, after it checks that the grant is in the
// namespace of fence.
//
// It runs on the control path, so it works in maintenance mode: a grant only
// allows, and a limit is a ceiling, so ending a grant never widens access.
// The check, the fence and the entry stay. The transaction journals the
// revocation in maintenance mode, and a restore applies it again.
func (s *Store) RevokeGrant(
	ctx context.Context, id string, fence namespace.Fence, e audit.Entry, check access.GrantCheck,
) error {
	// Defense in depth: the service and the HTTP handler check the shape of the
	// ID too. This check stays so that a new caller of the store cannot read
	// or end a grant by a text that is not a grant ID. It does not rely on the
	// service, the handler or the CHECK constraint of the grants table.
	if !access.ValidGrantID(id) {
		return fmt.Errorf("revoke grant: %w", access.ErrInvalid)
	}

	rev := revocation{kind: maintenance.RevokedGrant, target: id, endReason: ""}

	return s.inRevokingGrantTx(
		ctx,
		fence,
		e,
		rev,
		guardSiteAdministrator(ctx, s.facts(), s.guardBreakGlassGrant(ctx, id, func(q *db.Queries) error {
			if err := runCheck(ctx, q, check); err != nil {
				return err
			}

			if err := grantInNamespace(ctx, q, id, fence.Namespace); err != nil {
				return err
			}

			n, err := q.RevokeGrant(ctx, db.RevokeGrantParams{
				RevokedAtMs: nullMillis(codec.Millis(e.At)), RevokedBy: e.Subject, ID: id,
			})
			if err != nil {
				return fmt.Errorf("revoke grant: %w", err)
			}

			if n == 0 {
				return access.ErrNotFound
			}

			return nil
		})),
	)
}

// ListGrantsOn implements access.GrantStore. It reads the page and the
// total in one transaction.
func (s *Store) ListGrantsOn(
	ctx context.Context, obj identity.Object, gq access.GrantQuery,
) ([]access.ListedGrant, int64, error) {
	var (
		out   []access.ListedGrant
		total int64
	)

	target, targetErr := targetOf(obj)
	if targetErr != nil {
		return nil, 0, targetErr
	}

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		rows, err := q.ListGrantsOn(ctx, db.ListGrantsOnParams{
			Target: target, Subject: gq.Subject, Role: gq.Role, AfterSubject: gq.AfterSubject, AfterRole: gq.AfterRole,
			RowLimit: rowLimit(gq.Limit),
		})
		if err != nil {
			return fmt.Errorf("select grants on object: %w", err)
		}

		if out, err = listedGrants(rows); err != nil {
			return err
		}

		total, err = q.CountGrantsOn(ctx, db.CountGrantsOnParams{Target: target, Subject: gq.Subject, Role: gq.Role})
		if err != nil {
			return fmt.Errorf("count grants on object: %w", err)
		}

		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	return out, total, nil
}

// GrantsOn implements access.GrantStore.
func (s *Store) GrantsOn(
	ctx context.Context, subjects []access.Subject, objects []identity.Object,
) ([]access.Grant, error) {
	return grantReads{q: s.queries}.GrantsOn(ctx, subjects, objects)
}

// GrantsOn implements access.GrantReads.
func (r grantReads) GrantsOn(
	ctx context.Context, subjects []access.Subject, objects []identity.Object,
) ([]access.Grant, error) {
	if len(subjects) == 0 || len(objects) == 0 {
		return nil, nil
	}

	rows, err := r.q.GrantsOn(ctx, db.GrantsOnParams{
		Subjects: subjectStrings(subjects),
		Targets:  targetStrings(objects),
	})
	if err != nil {
		return nil, fmt.Errorf("select grants on objects: %w", err)
	}

	return fromGrantRows(rows)
}

// GrantsOf implements access.GrantStore.
func (s *Store) GrantsOf(ctx context.Context, subject access.Subject) ([]access.Grant, error) {
	return grantReads{q: s.queries}.GrantsOf(ctx, subject)
}

// GrantsOf implements access.GrantReads.
func (r grantReads) GrantsOf(ctx context.Context, subject access.Subject) ([]access.Grant, error) {
	rows, err := r.q.GrantsOfSubject(ctx, db.GrantsOfSubjectParams{
		SubjectKind: string(subject.Kind), SubjectID: subject.ID,
	})
	if err != nil {
		return nil, fmt.Errorf("select grants of subject: %w", err)
	}

	return fromGrantRows(rows)
}

// GrantsOfSubjects implements access.GrantLookups. It reads the grants of
// every subject of subjects with one query.
func (s *Store) GrantsOfSubjects(ctx context.Context, subjects []access.Subject) ([]access.Grant, error) {
	if len(subjects) == 0 {
		return nil, nil
	}

	// Defense in depth: ProtectedGroups and the list routes refuse more than
	// one page of IDs. This check stays so that a new caller cannot send an
	// unbounded list, which would also pass the variable limit of SQLite.
	if len(subjects) > principal.MaxLimit {
		return nil, fmt.Errorf("%w: %d subjects, at most %d", access.ErrInvalid, len(subjects), principal.MaxLimit)
	}

	rows, err := s.queries.GrantsOfSubjects(ctx, subjectStrings(subjects))
	if err != nil {
		return nil, fmt.Errorf("select grants of subjects: %w", err)
	}

	return fromGrantRows(rows)
}

// RoleGrantedBelowInstallation implements access.GrantStore.
func (s *Store) RoleGrantedBelowInstallation(ctx context.Context, role string) (bool, error) {
	return grantReads{q: s.queries}.RoleGrantedBelowInstallation(ctx, role)
}

// RoleGrantedBelowInstallation implements access.GrantReads.
func (r grantReads) RoleGrantedBelowInstallation(ctx context.Context, role string) (bool, error) {
	n, err := r.q.CountRoleGrantsBelowInstallation(ctx, role)
	if err != nil {
		return false, fmt.Errorf("count grants of role: %w", err)
	}

	return n > 0, nil
}

// RoleGrantedOnPrincipal implements access.GrantStore.
func (s *Store) RoleGrantedOnPrincipal(ctx context.Context, role string) (bool, error) {
	return grantReads{q: s.queries}.RoleGrantedOnPrincipal(ctx, role)
}

// RoleGrantedOnPrincipal implements access.GrantReads.
func (r grantReads) RoleGrantedOnPrincipal(ctx context.Context, role string) (bool, error) {
	n, err := r.q.CountRoleGrantsOnPrincipal(ctx, role)
	if err != nil {
		return false, fmt.Errorf("count grants of role: %w", err)
	}

	return n > 0, nil
}

// GrantsWithRoles implements access.GrantStore.
func (s *Store) GrantsWithRoles(
	ctx context.Context,
	subjects []access.Subject,
	roles []string,
) ([]access.Grant, error) {
	if len(subjects) == 0 || len(roles) == 0 {
		return nil, nil
	}

	rows, err := s.queries.GrantsWithRoles(ctx, db.GrantsWithRolesParams{
		Subjects: subjectStrings(subjects),
		Roles:    roles,
	})
	if err != nil {
		return nil, fmt.Errorf("select grants with roles: %w", err)
	}

	return fromGrantRows(rows)
}

// CreateNamespaceWithGrants implements access.GrantStore: the namespace, its
// grants, its default placement and the entries commit together. A nil
// default stores the namespace, the grants and the entry alone. With a
// default it stores the collection default and the catch-all rules of the
// namespace in the same transaction, each with its audit entry. With grants
// it stores the entry e in the scope @server and builds the entry of each
// grant in the chain of the new namespace, so the chain starts with the
// grants. The namespace did not exist before, so no fence check runs.
func (s *Store) CreateNamespaceWithGrants(
	ctx context.Context, ns namespace.Namespace, grants []access.Grant, d *access.NamespaceDefault, e audit.Entry,
) error {
	return s.insertNamespaceWithGrants(ctx, ns, access.NamespaceGrants{Grants: grants, Default: d}, e, nil)
}

// CreateNamespaceWithGrantsRecording appends rec in the same transaction.
func (s *Store) CreateNamespaceWithGrantsRecording(
	ctx context.Context,
	ns namespace.Namespace,
	initial access.NamespaceGrants,
	e audit.Entry,
	rec audit.Conditional,
) error {
	if err := checkFencedEntry(ns.Fence(), rec.Entry); err != nil {
		return err
	}
	return s.insertNamespaceWithGrants(ctx, ns, initial, e, &rec)
}

func (s *Store) insertNamespaceWithGrants(
	ctx context.Context,
	ns namespace.Namespace,
	initial access.NamespaceGrants,
	e audit.Entry,
	rec *audit.Conditional,
) error {
	grants, d := initial.Grants, initial.Default
	row := codec.ToNamespaceRow(ns)

	entries, err := namespaceGrantEntries(ns, grants, e)
	if err != nil {
		return err
	}

	defaultEntries, err := namespaceDefaultEntries(ns, d, e)
	if err != nil {
		return err
	}

	return runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		if err := insertNamespaceRow(ctx, tx.q, row); err != nil {
			return err
		}

		reads := grantReads{q: tx.q}
		if err := access.CheckNamespaceHousekeeping(ctx, grants, reads.lockHousekeepingPrincipal); err != nil {
			return err
		}

		if err := insertNamespaceGrants(ctx, tx, grants, e); err != nil {
			return err
		}

		return appendNewNamespaceEntries(ctx, tx, ns, newNamespaceEntries{
			def: d, rec: rec, grants: entries, defaults: defaultEntries,
		})
	})
}

// newNamespaceEntries is what the create of a namespace writes in the chain of
// the new namespace: the entries of its grants, its default with the entries of
// the default, and rec, or nil.
type newNamespaceEntries struct {
	def      *access.NamespaceDefault
	rec      *audit.Conditional
	grants   []audit.Entry
	defaults []audit.Entry
}

// appendNewNamespaceEntries takes the audit lock of the namespace ns, whose row
// the transaction of tx inserted, and writes w.
func appendNewNamespaceEntries(
	ctx context.Context, tx serverAuditTx, ns namespace.Namespace, w newNamespaceEntries,
) error {
	locked, err := auditlock.Fence(ctx, tx.open, ns.Fence())
	if err != nil {
		return err
	}

	for i := range w.grants {
		if _, appendErr := appendAuditEntry(ctx, locked, w.grants[i]); appendErr != nil {
			return fmt.Errorf("append audit entry: %w", appendErr)
		}
	}

	if defaultErr := insertNamespaceDefault(ctx, locked, ns.Name, w.def, w.defaults); defaultErr != nil {
		return defaultErr
	}

	if w.rec == nil {
		return nil
	}

	if _, _, err = appendConditionalAuditEntry(ctx, locked, *w.rec); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	return nil
}

// namespaceDefaultEntries builds the entries of the default collection and of
// each catch-all rule of the namespace default d, from the entry e of the
// creator and the template of d. A nil default has no entries.
func namespaceDefaultEntries(
	ns namespace.Namespace, d *access.NamespaceDefault, e audit.Entry,
) ([]audit.Entry, error) {
	if d == nil {
		return nil, nil
	}

	if err := validServerEntry(e); err != nil {
		return nil, err
	}

	// The default must belong to the new namespace. The insert checks this
	// again, and the service builds the default for ns.
	if err := d.CheckOwner(ns.Name); err != nil {
		return nil, err
	}

	entries := make([]audit.Entry, 0, 1+len(d.Rules))

	// Defense in depth: the service builds a valid collection too, and the
	// insert refuses an invalid one. This check keeps an unusable default
	// out of the store, so no namespace is made with a default that no read
	// can name again.
	if err := collection.ValidateCollectionID(d.Collection.ID); err != nil {
		return nil, fmt.Errorf("default collection: %w", err)
	}

	for i := range d.Rules {
		// Defense in depth: the store refuses an invalid rule too, and the
		// insert refuses a rule that names no collection of the namespace.
		// This check keeps an unusable default out of the store before any
		// row is written.
		if err := d.Rules[i].Validate(); err != nil {
			return nil, fmt.Errorf("default placement rule: %w", err)
		}
	}

	collectionEntry := e
	collectionEntry.Namespace = ns.Name
	collectionEntry.At = d.Collection.CreatedAt
	collectionEntry.Action = string(identity.ActionCollectionCreate)
	collectionEntry.Object = identity.CollectionObject(ns.Name, d.Collection.Ref.Name.String()).String()
	collectionEntry.Reason = d.Entry.Reason

	if err := collectionEntry.Validate(); err != nil {
		return nil, fmt.Errorf("audit entry: %w", err)
	}

	entries = append(entries, collectionEntry)

	for i := range d.Rules {
		ruleEntry := e
		ruleEntry.Namespace = ns.Name
		ruleEntry.At = d.Rules[i].CreatedAt
		ruleEntry.Action = string(identity.ActionNamespaceManagePlacementRules)
		ruleEntry.Object = identity.NamespaceObject(ns.Name).String()
		ruleEntry.Version = d.Rules[i].Text()
		ruleEntry.Reason = d.Entry.Reason

		if err := ruleEntry.Validate(); err != nil {
			return nil, fmt.Errorf("audit entry: %w", err)
		}

		entries = append(entries, ruleEntry)
	}

	return entries, nil
}

// insertNamespaceDefault stores the collection default and the catch-all
// rules of d, and appends the entry of each, in the transaction of the
// namespace create.
func insertNamespaceDefault(
	ctx context.Context,
	locked auditlock.Tx,
	ns namespace.Name,
	d *access.NamespaceDefault,
	entries []audit.Entry,
) error {
	q := locked.Queries()

	if d == nil {
		return nil
	}

	// Defense in depth: namespaceDefaultEntries checks the owner before the
	// transaction starts. This check stays so that a new caller of the insert
	// cannot write a default into a namespace that does not own it.
	if err := d.CheckOwner(ns); err != nil {
		return err
	}

	if err := insertDefaultCollection(ctx, q, d); err != nil {
		return err
	}

	if err := insertDefaultRules(ctx, q, d); err != nil {
		return err
	}

	for i := range entries {
		if _, err := appendAuditEntry(ctx, locked, entries[i]); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// insertDefaultCollection stores the collection of the namespace default.
func insertDefaultCollection(ctx context.Context, q *db.Queries, d *access.NamespaceDefault) error {
	row := db.CreateCollectionParams{
		ID:          d.Collection.ID,
		Namespace:   d.Collection.Ref.Namespace.String(),
		NameKey:     d.Collection.Ref.Name.Key(),
		Name:        d.Collection.Ref.Name.String(),
		CreatedAtMs: codec.Millis(d.Collection.CreatedAt),
	}

	if _, err := q.CreateCollection(ctx, row); err != nil {
		return fmt.Errorf("insert default collection: %w", err)
	}

	return nil
}

// insertDefaultRules stores the catch-all rules of the namespace default.
func insertDefaultRules(ctx context.Context, q *db.Queries, d *access.NamespaceDefault) error {
	for i := range d.Rules {
		// Defense in depth: the service builds the positions 1 and 2. This
		// bound keeps the conversion below safe for any caller.
		if d.Rules[i].Position < 1 || d.Rules[i].Position > math.MaxInt32 {
			return fmt.Errorf("insert default placement rule %d: %w", i, collection.ErrInvalidPosition)
		}

		row := db.CreatePlacementRuleParams{
			ID:           d.Rules[i].ID,
			Namespace:    d.Rules[i].Namespace.String(),
			Position:     int32(d.Rules[i].Position),
			Tool:         d.Rules[i].Tool,
			Project:      d.Rules[i].Project.String(),
			Stack:        d.Rules[i].Stack.String(),
			CollectionID: d.Rules[i].CollectionID,
			CreatedBy:    d.Rules[i].CreatedBy,
			CreatedAtMs:  codec.Millis(d.Rules[i].CreatedAt),
		}

		if err := q.CreatePlacementRule(ctx, row); err != nil {
			return fmt.Errorf("insert default placement rule: %w", err)
		}
	}

	return nil
}

// namespaceGrantEntries builds the entries of CreateNamespaceWithGrants: e
// lives in the scope @server, each grant has an ID, and the entry of each
// grant is e in the chain of the new namespace, with the object of the grant,
// and its time. The entry of a grant of a housekeeping principal has the
// reason access.NamespaceGrantsReason, and the entry of any other grant keeps
// the reason of e. It checks that each entry is valid.
func namespaceGrantEntries(ns namespace.Namespace, grants []access.Grant, e audit.Entry) ([]audit.Entry, error) {
	if err := validServerEntry(e); err != nil {
		return nil, err
	}

	entries := make([]audit.Entry, len(grants))

	for i := range grants {
		// Defense in depth: insertGrant refuses an ID that is not a grant ID,
		// an empty one too. This check stays so that no entry is built for a
		// grant with no ID. It does not rely on insertGrant.
		if grants[i].ID == "" {
			return nil, fmt.Errorf("%w: grant %d has no ID", access.ErrInvalid, i)
		}

		entries[i] = e
		entries[i].Namespace = ns.Name
		entries[i].Object = access.GrantRef(grants[i])
		entries[i].At = grants[i].CreatedAt

		if access.HousekeepingSubject(grants[i].Subject) {
			entries[i].Reason = access.NamespaceGrantsReason
		}

		if err := entries[i].Validate(); err != nil {
			return nil, fmt.Errorf("audit entry: %w", err)
		}
	}

	return entries, nil
}

// insertNamespaceRow inserts the namespace row. The namespace did not exist
// before, so no fence check runs. A row without a valid ID is
// namespace.ErrInvalidID, and a taken name or ID is
// namespace.ErrAlreadyExists. A failover version below the highest one that
// the installation used is a namespace.VersionTooLowError. The insert reads
// that version in its own statement, so no restore can change it in between.
func insertNamespaceRow(ctx context.Context, q *db.Queries, row codec.NamespaceRow) error {
	if _, err := namespace.ParseID(row.ID); err != nil {
		return err
	}

	n, err := q.CreateNamespace(ctx, db.CreateNamespaceParams{
		Name:                row.Name,
		PrimaryInstallation: row.PrimaryInstallation,
		FailoverVersion:     row.FailoverVersion,
		CreatedAtMs:         row.CreatedAtMs,
		ID:                  row.ID,
	})
	if err != nil {
		return fmt.Errorf("insert namespace: %w", err)
	}

	if n > 0 {
		return nil
	}

	floor, err := q.GetFailoverVersionFloor(ctx)
	if err != nil {
		return fmt.Errorf("read the lowest failover version: %w", err)
	}

	if row.FailoverVersion < floor {
		return &namespace.VersionTooLowError{Version: row.FailoverVersion, Least: floor}
	}

	return namespace.ErrAlreadyExists
}

// insertNamespaceGrants inserts the grants of CreateNamespaceWithGrants and
// appends the entry e of the create in @server.
func insertNamespaceGrants(ctx context.Context, tx serverAuditTx, grants []access.Grant, e audit.Entry) error {
	for i := range grants {
		if err := insertGrant(ctx, tx.q, grants[i]); err != nil {
			return err
		}
	}

	if _, err := appendServerEntry(ctx, tx, e); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	return nil
}

// SubjectsOf implements access.Callers: the principal with the subject and
// its current groups, in one query.
func (s *Store) SubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	rows, err := s.queries.SubjectsOfCaller(ctx, subject)
	if err != nil {
		return nil, fmt.Errorf("select subjects of caller: %w", err)
	}

	return callerSubjects(rows)
}

// EnabledSubjectsOf is SubjectsOf for a principal that is enabled. The check
// before a value leaves the server reads it.
func (s *Store) EnabledSubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	return grantReads{q: s.queries}.SubjectsOf(ctx, subject)
}

// GrantTargetSubjects reads active memberships even for a disabled grant
// target. SubjectsOf still requires an enabled caller.
func (r grantReads) GrantTargetSubjects(ctx context.Context, subject string) ([]access.Subject, error) {
	rows, err := r.q.SubjectsOfCaller(ctx, subject)
	if err != nil {
		return nil, fmt.Errorf("select grant target subjects: %w", err)
	}

	return callerSubjects(rows)
}

// SubjectsOf implements access.GrantReads. A disabled principal has no
// subjects, so a disable that commits before the check refuses the write.
func (r grantReads) SubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	rows, err := r.q.SubjectsOfEnabledCaller(ctx, subject)
	if err != nil {
		return nil, fmt.Errorf("select subjects of caller: %w", err)
	}

	return callerSubjects(mapRows(rows, func(r db.SubjectsOfEnabledCallerRow) db.SubjectsOfCallerRow {
		return db.SubjectsOfCallerRow(r)
	}))
}

// callerSubjects maps the rows of SubjectsOfCaller to subjects: the
// principal once, then each group. It returns principal.ErrAmbiguousSubject
// for the rows of two principals.
func callerSubjects(rows []db.SubjectsOfCallerRow) ([]access.Subject, error) {
	if len(rows) == 0 {
		return nil, nil
	}

	out := make([]access.Subject, 0, len(rows)+1)
	out = append(out, access.Subject{Kind: access.SubjectPrincipal, ID: rows[0].PrincipalID})

	for i := range rows {
		// Defense in depth: the unique index on the subject refuses the second
		// principal. This check stays so that a caller never gets the grants
		// of one of two principals by the order of the rows.
		if rows[i].PrincipalID != rows[0].PrincipalID {
			return nil, principal.ErrAmbiguousSubject
		}

		if rows[i].GroupID != "" {
			out = append(out, access.Subject{Kind: access.SubjectGroup, ID: rows[i].GroupID})
		}
	}

	return out, nil
}

// CreateRole implements access.RoleStore.
func (s *Store) CreateRole(ctx context.Context, r access.Role, e audit.Entry) error {
	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		n, err := q.CreateRole(ctx, db.CreateRoleParams{
			ID:          r.ID,
			Name:        r.Name,
			NameKey:     strings.ToLower(r.Name),
			Description: r.Description,
			Actions:     encodeActions(r.Actions),
			CreatedAtMs: codec.Millis(r.CreatedAt),
			UpdatedAtMs: codec.Millis(r.UpdatedAt),
		})
		if err != nil {
			return fmt.Errorf("insert role: %w", err)
		}

		if n == 0 {
			return access.ErrAlreadyExists
		}

		return nil
	})
}

// GetRole implements access.RoleStore.
func (s *Store) GetRole(ctx context.Context, id string) (access.Role, error) {
	row, err := s.queries.GetRole(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return access.Role{}, access.ErrNotFound
	}

	if err != nil {
		return access.Role{}, fmt.Errorf("select role: %w", err)
	}

	return fromRoleRow(roleRow(row)), nil
}

// GetRoles implements access.RoleStore.
func (s *Store) GetRoles(ctx context.Context, ids []string) ([]access.Role, error) {
	return grantReads{q: s.queries}.GetRoles(ctx, ids)
}

// GetRoles implements access.GrantReads.
func (r grantReads) GetRoles(ctx context.Context, ids []string) ([]access.Role, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	rows, err := r.q.RolesByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("select roles by ID: %w", err)
	}

	return mapRows(rows, func(r db.RolesByIDsRow) access.Role { return fromRoleRow(roleRow(r)) }), nil
}

// ListRoles implements access.RoleStore.
func (s *Store) ListRoles(ctx context.Context) ([]access.Role, error) {
	rows, err := s.queries.ListRoles(ctx)
	if err != nil {
		return nil, fmt.Errorf("select roles: %w", err)
	}

	return mapRows(rows, func(r db.ListRolesRow) access.Role { return fromRoleRow(roleRow(r)) }), nil
}

// UpdateRole implements access.RoleStore. It runs check, then refuses a
// name that another role holds without regard to case, in the transaction
// of the write, after the transaction takes the grant lock.
func (s *Store) UpdateRole(ctx context.Context, r access.Role, e audit.Entry, check access.GrantCheck) error {
	key := strings.ToLower(r.Name)

	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		if err := runCheck(ctx, q, check); err != nil {
			return err
		}

		holder, err := q.RoleIDByNameKey(ctx, key)

		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return fmt.Errorf("select role by name: %w", err)
		case holder != r.ID:
			return access.ErrAlreadyExists
		default:
		}

		n, err := q.UpdateRole(ctx, db.UpdateRoleParams{
			Name:        r.Name,
			NameKey:     key,
			Description: r.Description,
			Actions:     encodeActions(r.Actions),
			UpdatedAtMs: codec.Millis(r.UpdatedAt),
			ID:          r.ID,
		})
		if isUniqueViolation(err) {
			return access.ErrAlreadyExists
		}

		if err != nil {
			return fmt.Errorf("update role: %w", err)
		}

		if n == 0 {
			return access.ErrNotFound
		}

		return nil
	})
}

// DeleteRole implements access.RoleStore. It refuses a role that a current
// grant holds, and ends the role, in the transaction of the entry.
func (s *Store) DeleteRole(ctx context.Context, id string, e audit.Entry) error {
	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		held, err := q.CountGrantsWithRole(ctx, id)
		if err != nil {
			return fmt.Errorf("count grants with role: %w", err)
		}

		if held > 0 {
			return fmt.Errorf("%w: %d grants hold it", access.ErrInUse, held)
		}

		n, err := q.DeleteRole(ctx, db.DeleteRoleParams{DeletedAtMs: nullMillis(codec.Millis(e.At)), ID: id})
		if err != nil {
			return fmt.Errorf("end role: %w", err)
		}

		if n == 0 {
			return access.ErrNotFound
		}

		return nil
	})
}

// subjectGrantLocks proves that a transaction that ends subject holds the audit
// lock of each namespace that holds a grant of it.
type subjectGrantLocks struct {
	byNamespace map[namespace.Name]auditlock.Tx
	subject     access.Subject
}

// ownNamespaceLocks returns the locks of a delete of subject in a namespace scope: none.
// Such a delete writes no entry in another namespace, and its transaction holds the
// lock of its own namespace already.
func ownNamespaceLocks(subject access.Subject) subjectGrantLocks {
	return subjectGrantLocks{byNamespace: map[namespace.Name]auditlock.Tx{}, subject: subject}
}

// lockGrantNamespaces locks each namespace that holds a current grant of subject,
// in the order of the names. A transaction that ends subject calls it before it
// locks any other row.
//
// A writer that locks these rows takes the scope @server first, then the namespaces,
// then the principals, the groups and the grants. The end of expired grants and a
// token exchange lock a namespace and then such a row. A delete that locks its rows
// first can deadlock with them. The connect of an agent inserts its principal before
// it locks the namespaces. No other transaction sees that row yet, so none waits for
// it. The bump of all failover versions after a restore takes no lock of @server and
// has no order.
//
// The caller holds the advisory lock of @server, as each write of a new grant does.
// So no grant in another namespace appears after this read. A delete in a namespace
// scope uses ownNamespaceLocks instead.
func lockGrantNamespaces(
	ctx context.Context, tx serverAuditTx, subject access.Subject,
) (subjectGrantLocks, error) {
	locks := ownNamespaceLocks(subject)

	rows, err := grantsOfSubject(ctx, tx.q, subject)
	if err != nil {
		return locks, err
	}

	grants, err := subjectNamespaceGrants(rows)
	if err != nil {
		return locks, err
	}

	for i := range grants {
		ns := grants[i].Object.Namespace()
		if _, held := locks.byNamespace[ns]; held {
			continue
		}

		locked, err := auditlock.Existing(ctx, tx.open, ns)
		if err != nil {
			return locks, fmt.Errorf("lock the namespace of grant %s: %w", grants[i].ID, err)
		}

		locks.byNamespace[ns] = locked
	}

	return locks, nil
}

// grantsOfSubject returns the current grants of subject.
func grantsOfSubject(ctx context.Context, q *db.Queries, subject access.Subject) ([]db.GrantsOfSubjectRow, error) {
	rows, err := q.GrantsOfSubject(ctx, db.GrantsOfSubjectParams{
		SubjectKind: string(subject.Kind), SubjectID: subject.ID,
	})
	if err != nil {
		return nil, fmt.Errorf("select grants of %s: %w", subject.String(), err)
	}

	return rows, nil
}

// revokeGrantsOf ends every current grant of the subject of locks with q, at the
// time of e and by its author, in the transaction that ends the subject. For a
// delete in the scope @server it also writes one audit entry in each
// namespace that holds an ended grant, so a namespace auditor sees that the
// access ended. A delete in a namespace scope writes no such entry: its own
// entry is already in that namespace.
func revokeGrantsOf(ctx context.Context, q *db.Queries, locks subjectGrantLocks, e audit.Entry) error {
	subject := locks.subject

	// This read comes after the locks. A grant that the end of expired grants
	// ended before them is not in it, so it gets no second entry.
	rows, err := grantsOfSubject(ctx, q, subject)
	if err != nil {
		return err
	}

	err = q.RevokeGrantsOfSubject(ctx, db.RevokeGrantsOfSubjectParams{
		RevokedAtMs: nullMillis(codec.Millis(e.At)),
		RevokedBy:   e.Subject,
		SubjectKind: string(subject.Kind),
		SubjectID:   subject.ID,
	})
	if err != nil {
		return fmt.Errorf("revoke grants of %s: %w", subject.String(), err)
	}

	if subject.Kind != access.SubjectPrincipal {
		return auditSubjectRevokes(ctx, locks, rows, e)
	}

	// A grant on the principal, such as the right to make its tokens, ends
	// with it too.
	_, err = q.RevokeGrantsOnTarget(ctx, db.RevokeGrantsOnTargetParams{
		RevokedAtMs: nullMillis(codec.Millis(e.At)),
		RevokedBy:   e.Subject,
		Target:      identity.PrincipalObject(subject.ID).String(),
	})
	if err != nil {
		return fmt.Errorf("revoke grants on %s: %w", subject.String(), err)
	}

	return auditSubjectRevokes(ctx, locks, rows, e)
}

// Change keys of the audit entry that the delete of a subject writes for
// each grant it ends in a namespace: the grant, and the delete that ended
// it.
const (
	revokeGrantKey   = "grant"
	revokeSubjectKey = "subject"
	revokeRoleKey    = "role"
	revokeObjectKey  = "object"
	revokeEndedByKey = "endedBy"
)

// grantRevokeAction returns the manage-access action that a manual revoke of
// a grant on an object of kind k writes in its audit entry. A grant on the
// installation or on a principal takes no namespace entry.
func grantRevokeAction(k access.ObjectKind) (identity.Action, bool) {
	if k == access.ObjectNamespace {
		return identity.ActionNamespaceManageAccess, true
	}

	if k == access.ObjectCollection {
		return identity.ActionCollectionManageAccess, true
	}

	if k == access.ObjectUnit {
		return identity.ActionUnitManageAccess, true
	}

	return "", false
}

// subjectNamespaceGrants decodes rows and keeps the grants in a namespace,
// ordered by namespace then ID, so the audit entries follow one order.
func subjectNamespaceGrants(rows []db.GrantsOfSubjectRow) ([]access.Grant, error) {
	grants := make([]access.Grant, 0, len(rows))

	for i := range rows {
		g, err := fromGrantRow(grantRow(rows[i]))
		if err != nil {
			return nil, fmt.Errorf("decode grant %s: %w", rows[i].ID, err)
		}

		if g.Object.Namespace() == "" {
			continue
		}

		grants = append(grants, g)
	}

	slices.SortFunc(grants, func(a, b access.Grant) int {
		if a.Object.Namespace() != b.Object.Namespace() {
			return strings.Compare(a.Object.Namespace().String(), b.Object.Namespace().String())
		}

		return strings.Compare(a.ID, b.ID)
	})

	return grants, nil
}

// auditSubjectRevokes writes one audit entry in each namespace that holds a
// grant of rows, the grants that the delete of the subject of locks ended. Each
// entry reuses the action and the record of a manual grant revoke, and names the
// delete that ended the grant. Grants on the installation take no entry. A grant in
// a namespace with no lock in locks fails the delete.
func auditSubjectRevokes(
	ctx context.Context, locks subjectGrantLocks, rows []db.GrantsOfSubjectRow, e audit.Entry,
) error {
	if e.Namespace != audit.ServerScope {
		return nil
	}

	grants, err := subjectNamespaceGrants(rows)
	if err != nil {
		return err
	}

	endedBy := string(locks.subject.Kind) + " delete " + locks.subject.ID

	for i := range grants {
		locked := locks.byNamespace[grants[i].Object.Namespace()]
		if _, err := appendAuditEntry(ctx, locked, subjectRevokeEntry(e, grants[i], endedBy)); err != nil {
			return fmt.Errorf("audit revoke of grant %s: %w", grants[i].ID, err)
		}
	}

	return nil
}

// subjectRevokeEntry returns the audit entry of the grant g that the delete
// endedBy ended. It reuses the action and the record of a manual grant
// revoke, and its changes name the grant and the delete.
func subjectRevokeEntry(e audit.Entry, g access.Grant, endedBy string) audit.Entry {
	kind, _ := access.KindOf(g.Object)
	action, _ := grantRevokeAction(kind)

	return audit.Entry{
		At:         e.At,
		Namespace:  g.Object.Namespace(),
		Subject:    e.Subject,
		IDPSubject: e.IDPSubject,
		TokenID:    e.TokenID,
		Action:     string(action),
		Object:     access.GrantRef(g),
		Version:    "",
		ValuePath:  "",
		ValueCount: nil,
		Changes: []audit.Change{
			{Key: revokeEndedByKey, Old: nil, New: endedBy, Layer: "", TakesEffect: ""},
			{Key: revokeGrantKey, Old: nil, New: g.ID, Layer: "", TakesEffect: ""},
			{Key: revokeObjectKey, Old: nil, New: g.Object.String(), Layer: "", TakesEffect: ""},
			{Key: revokeRoleKey, Old: nil, New: g.Role, Layer: "", TakesEffect: ""},
			{Key: revokeSubjectKey, Old: nil, New: g.Subject.String(), Layer: "", TakesEffect: ""},
		},
		SourceIP:      e.SourceIP,
		UserAgent:     e.UserAgent,
		Channel:       e.Channel,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     e.RequestID,
		ObjectID:      g.ID,
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: e.PrincipalKind,
		JobID:         e.JobID,
		Origin:        e.Origin,
	}
}

// grantReadRow is each generated grant row. The grant reads select the same
// columns, so sqlc generates one type for each of them.
type grantReadRow interface {
	db.GetGrantRow | db.GrantsOnRow | db.GrantsWithRolesRow | db.GrantsOfSubjectRow | db.GrantsOfSubjectsRow
}

// listedGrants maps the rows of a grant list, with their holders.
func listedGrants(rows []db.ListGrantsOnRow) ([]access.ListedGrant, error) {
	out := make([]access.ListedGrant, 0, len(rows))

	for i := range rows {
		r := &rows[i]

		g, err := fromGrantRow(db.GetGrantRow{
			ID:          r.ID,
			Subject:     r.Subject,
			SubjectKind: r.SubjectKind,
			SubjectID:   r.SubjectID,
			Role:        r.Role,
			Object:      r.Object,
			Target:      r.Target,
			ObjectKind:  r.ObjectKind,
			Namespace:   r.Namespace,
			Condition:   r.Condition,
			CreatedAtMs: r.CreatedAtMs,
			CreatedBy:   r.CreatedBy,
			ExpiresAtMs: r.ExpiresAtMs,
		})
		if err != nil {
			return nil, err
		}

		out = append(out, access.ListedGrant{Holder: access.Holder{Name: r.HolderName, Kind: r.HolderKind}, Grant: g})
	}

	return out, nil
}

// grantRow maps any generated grant row to the row of GetGrant.
func grantRow[T grantReadRow](row T) db.GetGrantRow {
	return db.GetGrantRow(row)
}

// fromGrantRows maps grant rows to grants.
func fromGrantRows[T grantReadRow](rows []T) ([]access.Grant, error) {
	out := make([]access.Grant, 0, len(rows))

	for i := range rows {
		g, err := fromGrantRow(grantRow(rows[i]))
		if err != nil {
			return nil, err
		}

		out = append(out, g)
	}

	return out, nil
}

// fromGrantRow maps one grant row to a grant.
func fromGrantRow(row db.GetGrantRow) (access.Grant, error) {
	obj, err := identity.ParseObject(row.Object)
	if err != nil {
		return access.Grant{}, fmt.Errorf("decode grant object: %w", err)
	}

	if id, isUnit := strings.CutPrefix(row.Target, unitTargetPrefix); isUnit {
		obj = obj.WithUnitID(id)
	}

	if id, isCollection := strings.CutPrefix(row.Target, collectionTargetPrefix); isCollection {
		obj = obj.WithCollectionID(id)
	}

	var condition *string
	if row.Condition.Valid {
		c := row.Condition.String
		condition = &c
	}
	expiresAt, hasExpiry, err := codec.ExpiryFromMs(nullInt8Ptr(row.ExpiresAtMs))
	if err != nil {
		return access.Grant{}, fmt.Errorf("decode grant expiry: %w", err)
	}

	var expiresAtPtr *time.Time
	if hasExpiry {
		expiresAtPtr = &expiresAt
	}

	return access.Grant{
		ExpiresAt: expiresAtPtr,
		CreatedAt: codec.FromMillis(row.CreatedAtMs),
		Condition: condition,
		Object:    obj,
		ID:        row.ID,
		Role:      row.Role,
		CreatedBy: row.CreatedBy,
		Subject:   access.Subject{Kind: access.SubjectKind(row.SubjectKind), ID: row.SubjectID},
	}, nil
}

// roleRow maps any generated role row to the row of GetRole.
func roleRow[T db.GetRoleRow | db.RolesByIDsRow | db.ListRolesRow](row T) db.GetRoleRow {
	return db.GetRoleRow(row)
}

// fromRoleRow maps one roles row to a custom role.
func fromRoleRow(row db.GetRoleRow) access.Role {
	return access.Role{
		CreatedAt:   codec.FromMillis(row.CreatedAtMs),
		UpdatedAt:   codec.FromMillis(row.UpdatedAtMs),
		ID:          row.ID,
		Name:        row.Name,
		Description: row.Description,
		Actions:     decodeActions(row.Actions),
		BuiltIn:     false,
	}
}

// encodeActions stores actions as one space-separated text.
func encodeActions(actions []identity.Action) string {
	parts := make([]string, 0, len(actions))
	for _, a := range actions {
		parts = append(parts, string(a))
	}

	return strings.Join(parts, " ")
}

// decodeActions reads the text of encodeActions.
func decodeActions(text string) []identity.Action {
	fields := strings.Fields(text)

	out := make([]identity.Action, 0, len(fields))
	for _, f := range fields {
		out = append(out, identity.Action(f))
	}

	return out
}

func subjectStrings(subjects []access.Subject) []string {
	out := make([]string, 0, len(subjects))
	for _, s := range subjects {
		out = append(out, s.String())
	}

	return out
}

// targetStrings returns the targets of objects. A unit with no stable ID
// has no target and is left out: it matches no grant.
func targetStrings(objects []identity.Object) []string {
	out := make([]string, 0, len(objects))

	for i := range objects {
		o := objects[i]
		if t, err := targetOf(o); err == nil {
			out = append(out, t)
		}
	}

	return out
}

// unitTargetPrefix starts the target of a unit grant: the stable ID of the
// unit follows it.
const unitTargetPrefix = "unit:"

// collectionTargetPrefix starts the target of a collection grant: the stable ID
// of the collection follows it (ADR 52).
const collectionTargetPrefix = "collection:"

// targetOf returns what a grant on obj matches: unit:<stable ID> for a unit,
// and the wire form for every other object. A unit with no stable ID
// returns access.ErrInvalid.
func targetOf(obj identity.Object) (string, error) {
	if obj.IsCollection() {
		if obj.CollectionID() == "" {
			return "", fmt.Errorf("%w: collection %q has no stable ID", access.ErrInvalid, obj.String())
		}

		return collectionTargetPrefix + obj.CollectionID(), nil
	}

	if !obj.IsUnit() {
		return obj.String(), nil
	}

	if obj.UnitID() == "" {
		return "", fmt.Errorf("%w: unit %q has no stable ID", access.ErrInvalid, obj.String())
	}

	return unitTargetPrefix + obj.UnitID(), nil
}

// toNullText maps an optional string to a nullable column.
func toNullText(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{String: "", Valid: false}
	}

	return pgtype.Text{String: *s, Valid: true}
}

func nullInt8Ptr(v pgtype.Int8) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

// inGrantTx runs fn, a grant write on an object in the namespace ns, with
// its entry e. A write on the installation (ns "") takes the zero fence and
// appends e in the scope @server. Any other write takes the fence of ns, and
// appends e to the chain of ns in the same fenced transaction. Each grant
// write takes the advisory lock of @server first, as the revokes, the role
// writes, the membership writes and the deletes of principals and groups of
// the installation do. A write in a namespace then holds the namespace row,
// as the writes of the principals of that namespace do. So a change that
// commits first is visible to the write and to its check.
func (s *Store) inGrantTx(
	ctx context.Context, ns namespace.Name, fence namespace.Fence, e audit.Entry, fn func(q *db.Queries) error,
) error {
	if err := grantFence(ns, fence); err != nil {
		return err
	}

	if ns == "" {
		return s.inAuditedTx(ctx, e, fn)
	}

	return s.inLockedFencedAuditedTx(ctx, fence, e, fn)
}

// inRevokingGrantTx is inGrantTx on the control path, for the revocation of a
// grant: a write on the installation (ns "") takes the zero fence and appends
// e in the scope @server, and any other write takes the fence of ns and
// appends e to the chain of ns. Neither checks the installation state, and
// both journal rev in maintenance mode.
func (s *Store) inRevokingGrantTx(
	ctx context.Context, fence namespace.Fence, e audit.Entry, rev revocation, fn func(q *db.Queries) error,
) error {
	ns := fence.Namespace

	if err := grantFence(ns, fence); err != nil {
		return err
	}

	if ns == "" {
		return s.inRevokingTx(ctx, e, rev, fn)
	}

	return s.inRevokingFencedTx(ctx, fence, e, rev, fn)
}

// ExpireGrants implements access.GrantExpirer. It writes one audit entry for
// each grant that it ends, in the transaction of the end. The zero fence ends
// the grants on the installation, with the entries in the scope @server.
func (s *Store) ExpireGrants(
	ctx context.Context, fence namespace.Fence, now time.Time, limit int, e audit.Entry,
) ([]string, error) {
	if limit < 1 {
		return nil, nil
	}

	if fence.Namespace == "" {
		return s.expireInstallationGrants(ctx, fence, now, limit, e)
	}

	if err := checkFencedEntry(fence, e); err != nil {
		return nil, err
	}

	var ids []string

	call := expireCall{fence: fence, now: now, limit: limit, entry: e}

	err := s.inSharedAppendTx(ctx, fence, func(locked auditlock.Tx) error {
		var err error

		ids, err = endExpiredGrants(ctx, locked.Queries(), call, func(entry audit.Entry) error {
			_, appendErr := appendAuditEntry(ctx, locked, entry)

			return appendErr
		})

		return err
	})
	if err != nil {
		return nil, err
	}

	return ids, nil
}

// expireInstallationGrants is ExpireGrants for the zero fence: the grants on
// the installation, with the entries in @server.
func (s *Store) expireInstallationGrants(
	ctx context.Context, fence namespace.Fence, now time.Time, limit int, e audit.Entry,
) ([]string, error) {
	if err := grantFence("", fence); err != nil {
		return nil, err
	}

	if err := validServerEntry(e); err != nil {
		return nil, err
	}

	var ids []string

	call := expireCall{fence: fence, now: now, limit: limit, entry: e}

	err := s.inServerAuditTx(ctx, func(tx serverAuditTx) error {
		var err error

		ids, err = endExpiredGrants(ctx, tx.q, call, func(entry audit.Entry) error {
			_, appendErr := appendServerEntry(ctx, tx, entry)

			return appendErr
		})

		return err
	})
	if err != nil {
		return nil, err
	}

	return ids, nil
}

// expireCall holds the arguments of one ExpireGrants call.
type expireCall struct {
	fence namespace.Fence
	now   time.Time
	entry audit.Entry
	limit int
}

// endExpiredGrants ends the expired grants in the transaction of q and calls
// appendEntry with the entry of each ended grant. A call that ends no grant
// writes no entry.
func endExpiredGrants(
	ctx context.Context, q *db.Queries, call expireCall, appendEntry func(audit.Entry) error,
) ([]string, error) {
	rows, err := q.ExpireGrants(ctx, db.ExpireGrantsParams{
		RevokedBy:   call.entry.Subject,
		Namespace:   call.fence.Namespace.String(),
		ExpiresAtMs: pgtype.Int8{Int64: codec.Millis(call.now), Valid: true},
		Limit:       clampInt32(call.limit),
	})
	if err != nil {
		return nil, fmt.Errorf("expire grants: %w", err)
	}

	ids := make([]string, 0, len(rows))

	for _, row := range rows {
		entry := access.ExpiredGrantEntry(call.entry, row.ID, row.Subject, row.Role, row.Object)
		if err := appendEntry(entry); err != nil {
			return nil, fmt.Errorf("append audit entry: %w", err)
		}

		ids = append(ids, row.ID)
	}

	return ids, nil
}

// grantInNamespace returns access.ErrNotFound when no current grant with
// the ID id is in the namespace ns ("" for the installation).
func grantInNamespace(ctx context.Context, q *db.Queries, id string, ns namespace.Name) error {
	row, err := q.GetGrant(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return access.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("select grant: %w", err)
	}

	if row.Namespace != ns.String() {
		return access.ErrNotFound
	}

	return nil
}

// grantFence returns access.ErrInvalid when fence is not the fence of a
// grant write in the namespace ns: the zero fence for the installation (ns
// ""), and a fence of ns for any other object.
func grantFence(ns namespace.Name, fence namespace.Fence) error {
	if ns == "" && fence != (namespace.Fence{Namespace: "", FailoverVersion: 0}) {
		return fmt.Errorf("%w: a grant on the installation takes no fence", access.ErrInvalid)
	}

	if ns != "" && fence.Namespace != ns {
		return fmt.Errorf("%w: the fence names %q, the grant is in %q", access.ErrInvalid, fence.Namespace, ns)
	}

	return nil
}

// CheckStoredProvider compares used with the stored provider in the transaction of a
// membership change, for the check that a sign-in gives with its groups.
func (r grantReads) CheckStoredProvider(ctx context.Context, used *session.ProviderConfig) error {
	return checkStoredProvider(ctx, r.q, used)
}

func (r grantReads) lockHousekeepingPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	// GetLocalUserPrincipal locks a live principal by ID until commit.
	// Read all identity fields only after the lock is held.
	if _, err := r.q.GetLocalUserPrincipal(ctx, id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return principal.Principal{}, principal.ErrNotFound
		}
		return principal.Principal{}, fmt.Errorf("lock principal: %w", err)
	}
	return r.GetPrincipal(ctx, id)
}
