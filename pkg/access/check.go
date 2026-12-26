package access

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// principalReader reads one principal in the transaction of a write.
type principalReader interface {
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
}

// ReachReads is the reads of a write transaction that the reach needs.
type ReachReads interface {
	GrantReads
	PrincipalNamespaces

	// GrantTargetSubjects includes a disabled target and its active groups.
	// Only the root of a grant target walk uses this read.
	GrantTargetSubjects(ctx context.Context, subject string) ([]Subject, error)
	GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error) // principal.ErrNotFound
	UnitObjects(ctx context.Context, ids []string) (map[string]identity.Object, error)
	CollectionID(ctx context.Context, collection identity.Object) (string, bool, error)
	CollectionOf(ctx context.Context, unit identity.Object) (string, bool, error)
	UnitID(ctx context.Context, obj identity.Object) (string, bool, error)
}

// errNoPrincipalReadInWrite marks a principal read that the transaction of a
// write cannot do.
var errNoPrincipalReadInWrite = errors.New("no principal read in the write")

// errNoReachReadInWrite marks a reach read that the transaction of a write
// cannot do.
var errNoReachReadInWrite = errors.New("no reach read in the write")

// writePrincipals is the principal port of an Authorizer inside the
// transaction of a write. It reads one principal in that transaction, and
// never on another connection. With no reader, each read fails, so the check
// denies. A grant check lists no principal of a namespace, so a list fails.
type writePrincipals struct {
	reader principalReader
}

func (p writePrincipals) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if p.reader == nil {
		return principal.Principal{}, fmt.Errorf("%w: principal %q", errNoPrincipalReadInWrite, id)
	}

	return p.reader.GetPrincipal(ctx, id)
}

func (writePrincipals) ListNamespacePrincipals(
	_ context.Context, ns namespace.Name, _ principal.Query,
) ([]principal.Principal, int64, error) {
	return nil, 0, fmt.Errorf("%w: principals of namespace %q", errNoPrincipalReadInWrite, ns.String())
}

// writeReach reads the reach ports inside the transaction of a write. With
// no ReachReads, each read fails closed.
type writeReach struct {
	reads ReachReads
}

// ProfileFolder reads the folder of a profile inside the transaction of a
// write. Reads that do not answer the folder of a profile fail closed.
func (r writeReach) ProfileFolder(ctx context.Context, profile identity.Object) (string, bool, error) {
	folders, ok := r.reads.(profileFolders)
	if !ok {
		return "", false, fmt.Errorf("%w: profile %q", errNoReachReadInWrite, profile.String())
	}

	folder, found, err := folders.ProfileFolder(ctx, profile)
	if err != nil {
		return "", false, fmt.Errorf("read profile %q in the write: %w", profile.String(), err)
	}

	return folder, found, nil
}

func (r writeReach) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if r.reads == nil {
		return principal.Principal{}, fmt.Errorf("%w: principal %q", errNoReachReadInWrite, id)
	}

	return r.reads.GetPrincipal(ctx, id)
}

func (r writeReach) GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error) {
	if r.reads == nil {
		return principal.Principal{}, fmt.Errorf("%w: subject %q", errNoReachReadInWrite, subject)
	}

	return r.reads.GetPrincipalBySubject(ctx, subject)
}

func (writeReach) GetGroup(_ context.Context, id string) (principal.Group, error) {
	return principal.Group{}, fmt.Errorf("%w: group %q", errNoReachReadInWrite, id)
}

func (writeReach) ListMembers(
	_ context.Context, groupID string, _ principal.Query,
) ([]principal.Member, int64, error) {
	return nil, 0, fmt.Errorf("%w: members of group %q", errNoReachReadInWrite, groupID)
}

func (r writeReach) ListNamespacePrincipals(
	ctx context.Context, ns namespace.Name, q principal.Query,
) ([]principal.Principal, int64, error) {
	if r.reads == nil {
		return nil, 0, fmt.Errorf("%w: principals of namespace %q", errNoReachReadInWrite, ns.String())
	}

	return r.reads.ListNamespacePrincipals(ctx, ns, q)
}

func (r writeReach) UnitObjects(ctx context.Context, ids []string) (map[string]identity.Object, error) {
	if r.reads == nil {
		return nil, fmt.Errorf("%w: units", errNoReachReadInWrite)
	}

	return r.reads.UnitObjects(ctx, ids)
}

func (r writeReach) UnitID(ctx context.Context, obj identity.Object) (string, bool, error) {
	if r.reads == nil {
		return "", false, fmt.Errorf("%w: unit %s", errNoReachReadInWrite, obj.String())
	}

	return r.reads.UnitID(ctx, obj)
}

func (r writeReach) CollectionID(ctx context.Context, collection identity.Object) (string, bool, error) {
	if r.reads == nil {
		return "", false, fmt.Errorf("%w: collection %s", errNoReachReadInWrite, collection.String())
	}

	return r.reads.CollectionID(ctx, collection)
}

func (r writeReach) CollectionOf(ctx context.Context, unit identity.Object) (string, bool, error) {
	if r.reads == nil {
		return "", false, fmt.Errorf("%w: collection of %s", errNoReachReadInWrite, unit.String())
	}

	return r.reads.CollectionOf(ctx, unit)
}

// readsStore is the Store of an Authorizer inside the transaction of a
// write. It reads the grants, the roles and where a role is granted with
// reads, in that transaction. The checks of a write read nothing else of
// the Store.
type readsStore struct {
	Store

	reads GrantReads
}

func (s readsStore) GrantsOn(ctx context.Context, subjects []Subject, objects []identity.Object) ([]Grant, error) {
	grants, err := s.reads.GrantsOn(ctx, subjects, objects)
	if err != nil {
		return nil, fmt.Errorf("read grants in the write: %w", err)
	}

	return grants, nil
}

func (s readsStore) GrantsOf(ctx context.Context, subject Subject) ([]Grant, error) {
	grants, err := s.reads.GrantsOf(ctx, subject)
	if err != nil {
		return nil, fmt.Errorf("read grants in the write: %w", err)
	}

	return grants, nil
}

// GrantsOfSubjects reads the grants of each subject on its own: a write reads
// the few groups of one sync, and GrantReads has no batch read.
func (s readsStore) GrantsOfSubjects(ctx context.Context, subjects []Subject) ([]Grant, error) {
	var out []Grant

	for _, subject := range subjects {
		grants, err := s.GrantsOf(ctx, subject)
		if err != nil {
			return nil, err
		}

		out = append(out, grants...)
	}

	return out, nil
}

func (s readsStore) GetRoles(ctx context.Context, ids []string) ([]Role, error) {
	roles, err := s.reads.GetRoles(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("read roles in the write: %w", err)
	}

	return roles, nil
}

func (s readsStore) GetRole(ctx context.Context, id string) (Role, error) {
	roles, err := s.GetRoles(ctx, []string{id})
	if err != nil {
		return Role{}, err
	}

	for i := range roles {
		if roles[i].ID == id {
			return roles[i], nil
		}
	}

	return Role{}, fmt.Errorf("%w: role %q", ErrNotFound, id)
}

func (s readsStore) RoleGrantedBelowInstallation(ctx context.Context, role string) (bool, error) {
	below, err := s.reads.RoleGrantedBelowInstallation(ctx, role)
	if err != nil {
		return false, fmt.Errorf("read grants of role in the write: %w", err)
	}

	return below, nil
}

func (s readsStore) RoleGrantedOnPrincipal(ctx context.Context, role string) (bool, error) {
	on, err := s.reads.RoleGrantedOnPrincipal(ctx, role)
	if err != nil {
		return false, fmt.Errorf("read grants of role in the write: %w", err)
	}

	return on, nil
}

// within returns a copy of s that reads the grants, the roles, the subjects
// of callers and the namespace of a principal with reads, in the transaction
// of a write, and a context with no request cache: a change that committed
// after the request read them is visible. The copy reads the chain of obj
// from chain, which the Service read before the write: the copy reads no unit
// or collection record, so the write uses no connection other than its own.
func (s *Service) within(
	ctx context.Context, reads GrantReads, obj identity.Object, chain []identity.Object,
) (*Service, context.Context) {
	st := readsStore{Store: s.store, reads: reads}

	principals := writePrincipals{reader: nil}
	if reader, ok := reads.(principalReader); ok {
		principals.reader = reader
	}

	// The chain of obj was read before the transaction, so the profile port
	// is not needed for it: a profile that is not in the chain gives
	// nothing.
	authz := &Authorizer{
		store: st, callers: reads, collections: nil, units: nil, principals: principals, profiles: nil,
		settings: s.authz.settings, now: s.authz.now, chains: map[string][]identity.Object{obj.String(): chain},
	}

	w := *s
	w.store = st
	w.authz = authz

	if reader, ok := reads.(principalReader); ok {
		w.holder = reader
	}

	// Defense in depth: the cover check inside the write transaction reads
	// reach only through the transaction reads. Pool ports see no transaction
	// snapshot and, on PostgreSQL, can wait for a connection while the grant
	// holds the scope lock. Each reach port fails closed when the reads do
	// not implement ReachReads. The check of the service before the write
	// (checkPrincipalReach) reads the pool ports and is another layer: this
	// copy does not rely on it.
	// Grant, revoke and connect checks use the prepared authorizer setting.
	// Only a principal grant or a member add needs the reach setting. Those
	// checks take its snapshot before the write. Other readers can still
	// point to the pool and must not be used here.
	w.reach = s.reach
	if rr, ok := reads.(ReachReads); ok {
		tx := writeReach{reads: rr}
		w.directory = tx
		w.reach.Grants = st
		w.reach.Roles = st
		w.reach.Callers = reads
		w.reach.Principals = tx
		w.reach.Units = tx
		w.reach.Collections = tx
		w.reach.profiles = tx
	} else {
		refused := writeReach{reads: nil}
		w.directory = refused
		w.reach.Grants = st
		w.reach.Roles = st
		w.reach.Callers = reads
		w.reach.Principals = refused
		w.reach.Units = refused
		w.reach.Collections = refused
		w.reach.profiles = refused
	}

	return &w, WithoutRequestCache(ctx)
}

// Exactly one source supplies the reference. An empty principal reach is
// a non-nil slice. A failed read gives no reference.
type grantReference struct {
	proof          *coverProof
	roleReach      []HeldAction
	principalReach []HeldAction
}

// grantTarget keeps the checked root for ReachOf. Other principals still
// use the transaction reads of the walk.
type grantTarget struct {
	PrincipalNamespaces

	reads ReachReads
	root  principal.Principal
}

func (g *grantTarget) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if id == g.root.ID {
		return g.root, nil
	}

	return g.PrincipalNamespaces.GetPrincipal(ctx, id)
}

func (g *grantTarget) SubjectsOf(ctx context.Context, subject string) ([]Subject, error) {
	if subject != g.root.Subject {
		return g.reads.SubjectsOf(ctx, subject)
	}

	subjects, err := g.reads.GrantTargetSubjects(ctx, subject)
	if err != nil {
		return nil, err
	}

	// Defense in depth: a missing or different principal cannot prove
	// empty reach, even when the target is disabled. This check does not rely
	// on the query of the store or on the checks of the root row.
	if !slices.Contains(subjects, Subject{Kind: SubjectPrincipal, ID: g.root.ID}) {
		return nil, fmt.Errorf("%w: the grant target has no matching principal subject", ErrInvalid)
	}

	return subjects, nil
}

// grantTargetReach changes only the target walk. The holder and all other
// walks keep their ordinary caller reads.
func grantTargetReach(ctx context.Context, cfg ReachConfig, id string) (Reach, error) {
	// Defense in depth: check the target again after authorization. The
	// preflight read can be stale and ReachOf skips a missing principal.
	root, err := cfg.Principals.GetPrincipal(ctx, id)
	if err != nil {
		return Reach{}, fmt.Errorf("read the grant target: %w", err)
	}

	// Defense in depth: the store returns the row of the ID and the handler
	// checks the form of the ID. These checks stay so that a row from any
	// other source gives no reference. They do not rely on those layers.
	if root.ID != id || !validSubjectID(id) || root.Kind != principal.KindService || root.Namespace != "" ||
		root.Validate() != nil {
		return Reach{}, fmt.Errorf("%w: the grant target must be an installation service principal", ErrInvalid)
	}

	// Defense in depth: the scope of a write refuses each read when it has no
	// reach reads. This check does not rely on it.
	reads, ok := cfg.Callers.(ReachReads)
	if !ok {
		return Reach{}, errNoReachReadInWrite
	}

	target := &grantTarget{PrincipalNamespaces: cfg.Principals, reads: reads, root: root}
	cfg.Principals = target
	cfg.Callers = target

	return ReachOf(ctx, cfg, id)
}

// grantCheck returns the check that a grant of the role with the ID role
// on obj, by granter, runs in its write: granter still holds the
// manage-access action of obj, which the route authorized, the role as it
// is now goes on obj, granter holds every action of it there, and for a
// delegation role on a service principal the reach of granter still covers
// the reach of that principal.
func (s *Service) grantCheck(
	granter identity.Principal, obj identity.Object, chain []identity.Object, role string,
) func(context.Context, GrantReads) (*grantReference, error) {
	return func(ctx context.Context, reads GrantReads) (*grantReference, error) {
		if err := s.checkUnitCollection(ctx, reads, obj, chain); err != nil {
			return nil, err
		}

		w, ctx := s.within(ctx, reads, obj, chain)

		r, roleErr := w.GetRole(ctx, role)
		if roleErr != nil {
			return nil, roleErr
		}

		kind, _ := KindOf(obj)
		if err := checkRoleOn(kind, r); err != nil {
			return nil, err
		}

		if err := w.checkEscalation(ctx, granter, obj, r); err != nil {
			return nil, err
		}

		if err := w.authz.Authorize(ctx, granter, manageAccessAction(kind), obj); err != nil {
			return nil, err
		}

		return w.referenceForGrant(ctx, granter, kind, obj, r)
	}
}

func (s *Service) referenceForGrant(
	ctx context.Context, granter identity.Principal, kind ObjectKind, obj identity.Object, r Role,
) (*grantReference, error) {
	if granter.Admin && kind == ObjectPrincipal && delegationAction(r) {
		target, err := grantTargetReach(ctx, s.reach, obj.PrincipalID())
		if err != nil {
			return nil, fmt.Errorf("read the reach of the grant target: %w", err)
		}

		return &grantReference{proof: nil, roleReach: nil, principalReach: target.heldActions()}, nil
	}

	reach, err := s.checkedPrincipalReach(ctx, granter, obj, r, grantTargetReach)
	if err != nil {
		return nil, err
	}

	if reach.proof != nil {
		return &grantReference{proof: reach.proof, roleReach: nil, principalReach: nil}, nil
	}

	return &grantReference{proof: nil, roleReach: RoleApprovedReach(r, obj), principalReach: nil}, nil
}

// roleCheck returns the check that an update of the custom role to r, by
// caller, runs in its write: caller still holds server:manage-roles, which
// the route authorized, caller holds every action of r, and every
// action that the update takes away from the role as it is now, on the
// installation, and r still fits each object that the role is granted on.
func (s *Service) roleCheck(caller identity.Principal, r Role) GrantCheck {
	return func(ctx context.Context, reads GrantReads) error {
		server := identity.ServerObject()
		w, ctx := s.within(ctx, reads, server, []identity.Object{server})

		current, err := w.store.GetRole(ctx, r.ID)
		if err != nil {
			return err
		}

		if err := w.checkEscalation(ctx, caller, server, r); err != nil {
			return err
		}

		if err := w.checkEscalation(ctx, caller, server, removedActions(current, r)); err != nil {
			return err
		}

		if err := w.checkPlacement(ctx, r); err != nil {
			return err
		}

		return w.authz.Authorize(ctx, caller, identity.ActionServerManageRoles, server)
	}
}

// manageAccessAction returns the action that manages the grants on an
// object of kind: the action that the grant routes authorize on the object.
// The installation and a principal take server:manage-access. A profile and
// a profile folder take namespace:manage-access, checked on the profile or
// the folder: a profile has no manage-access action of its own.
func manageAccessAction(kind ObjectKind) identity.Action {
	if a, ok := manageAccessActions[kind]; ok {
		return a
	}

	return identity.ActionServerManageAccess
}

// manageAccessActions holds the manage-access action of each object kind
// below the installation.
//
//nolint:gochecknoglobals // A constant table of actions; Go has no constant maps.
var manageAccessActions = map[ObjectKind]identity.Action{
	ObjectNamespace:     identity.ActionNamespaceManageAccess,
	ObjectCollection:    identity.ActionCollectionManageAccess,
	ObjectUnit:          identity.ActionUnitManageAccess,
	ObjectProfileFolder: identity.ActionNamespaceManageAccess,
	ObjectProfile:       identity.ActionNamespaceManageAccess,
}

// ActsAs returns, sorted and each once, what the members of subject can
// act as through the current grants of subject, as r reads them. Each line
// is the wire form of the object of a grant, as the access review names
// it: "principal:<id>" for a service principal on which a grant gives
// principal:manage-tokens, the name of a namespace whose grant gives
// namespace:manage-principal-tokens, so each service principal of that
// namespace, and "@server" for a grant on the installation that gives
// principal:manage-tokens, so every service principal. It covers grants
// only. A workload trust rule gives no other act-as right to a member: a
// create of a rule needs principal:manage-tokens on its principal, which a
// grant gives. A grant that has ended at now gives nothing. A store calls it
// with the reads of a membership write.
func ActsAs(ctx context.Context, r GrantReads, subject Subject, now time.Time) ([]string, error) {
	grants, err := r.GrantsOf(ctx, subject)
	if err != nil {
		return nil, fmt.Errorf("read grants of %s: %w", subject.String(), err)
	}

	// Defense in depth: the sweep ends an expired grant; this read gives
	// authority, so it drops one that has ended at now.
	grants = liveGrants(grants, now)

	roles, err := rolesOfGrants(ctx, r, grants)
	if err != nil {
		return nil, fmt.Errorf("read roles of %s: %w", subject.String(), err)
	}

	seen := map[string]bool{}

	for i := range grants {
		role, ok := roles[grants[i].Role]
		if ok && givesActAs(role, grants[i].Object) {
			seen[grants[i].Object.String()] = true
		}
	}

	return slices.Sorted(maps.Keys(seen)), nil
}

// givesActAs reports whether a grant of role on obj lets its holder make
// the tokens of a service principal: principal:manage-tokens on the
// installation or on a principal, and namespace:manage-principal-tokens on
// a namespace, as the Authorizer decides.
func givesActAs(role Role, obj identity.Object) bool {
	if isNamespaceGrant(obj) {
		return role.Has(identity.ActionNamespaceManagePrincipalTokens)
	}

	return (obj.IsServer() || obj.IsPrincipal()) && role.Has(identity.ActionPrincipalManageTokens)
}

// rolesOfGrants returns the role of each grant of grants that exists, by
// ID: the built-in roles from code, and the custom roles with r in one
// read.
func rolesOfGrants(ctx context.Context, r GrantReads, grants []Grant) (map[string]Role, error) {
	out := map[string]Role{}

	var custom []string

	for i := range grants {
		if role, ok := BuiltInRole(grants[i].Role); ok {
			out[role.ID] = role
		} else if !slices.Contains(custom, grants[i].Role) {
			custom = append(custom, grants[i].Role)
		}
	}

	roles, err := r.GetRoles(ctx, custom)
	if err != nil {
		return nil, err
	}

	for i := range roles {
		out[roles[i].ID] = roles[i]
	}

	return out, nil
}

// revokeCheck returns the check that a revoke of g by caller runs in its
// write: caller holds every action that g gives on its object, with the
// role of g as it is now, and still holds the manage-access action of that
// object, which the route authorized.
func (s *Service) revokeCheck(caller identity.Principal, g Grant, chain []identity.Object) GrantCheck {
	return func(ctx context.Context, reads GrantReads) error {
		if err := s.checkUnitCollection(ctx, reads, g.Object, chain); err != nil {
			return err
		}

		w, ctx := s.within(ctx, reads, g.Object, chain)

		if err := w.checkGrantHeld(ctx, caller, g); err != nil {
			return err
		}

		kind, _ := KindOf(g.Object)

		return w.authz.Authorize(ctx, caller, manageAccessAction(kind), g.Object)
	}
}

// checkUnitCollection refuses with ErrUnitMoved when obj is a unit and the
// collection that it is in now, as reads answers in the transaction of the
// write, is not the collection in chain: the chain that the Service read
// before the write, through the collection port. An Authorizer with no
// collection port puts no unit in a collection, so it checks nothing.
func (s *Service) checkUnitCollection(
	ctx context.Context, reads GrantReads, obj identity.Object, chain []identity.Object,
) error {
	if !obj.IsUnit() || obj.UnitID() == "" || s.authz.collections == nil {
		return nil
	}

	want := ""

	for i := range chain {
		if chain[i].IsCollection() {
			want = chain[i].CollectionID()
		}
	}

	got, found, err := reads.UnitCollectionID(ctx, obj.UnitID())
	if err != nil {
		return fmt.Errorf("read collection of unit in the write: %w", err)
	}

	if !found {
		got = ""
	}

	if got != want {
		return fmt.Errorf("%w: unit %q changed collection during the request; send the request again",
			ErrUnitMoved, obj.String())
	}

	return nil
}

// TokenWriteAccess builds the authorizer and reach for a service token
// issue. Both read grants, memberships and principals in the same write.
// The caller supplies the installation setting it read before the write.
func TokenWriteAccess(r ReachReads, settings Settings, now func() time.Time) (*Authorizer, ReachConfig) {
	tx := writeReach{reads: r}
	st := readsStore{Store: nil, reads: r}
	authz := &Authorizer{
		store:       st,
		callers:     r,
		collections: tx,
		units:       tx,
		principals:  tx,
		profiles:    tx,
		settings:    settings,
		now:         now,
		chains:      nil,
	}
	return authz, ReachConfig{
		Grants:      st,
		Roles:       st,
		Callers:     r,
		Principals:  tx,
		Collections: tx,
		Units:       tx,
		Settings:    settings,
		Now:         now,
		profiles:    tx,
	}
}
