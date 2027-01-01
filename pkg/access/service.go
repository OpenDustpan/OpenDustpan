package access

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

var _ principal.Guard = (*Service)(nil)

// ID prefixes. An ID is opaque: never parse it.
const (
	grantIDPrefix = GrantIDPrefix
	roleIDPrefix  = "rol-"
)

// GrantIDPrefix starts the ID of every grant.
const GrantIDPrefix = "grt-"

// Limits of the text fields of a custom role, in bytes.
const (
	maxRoleNameLength        = 64
	maxRoleDescriptionLength = 1000
)

// Page limits of the grant lists, as for the principal lists.
const (
	DefaultLimit = principal.DefaultLimit
	MaxLimit     = principal.MaxLimit
)

// Directory is what the service reads of the principals and groups, to check
// the subject of a grant and to list the service principals in a group for
// the audit entry of a grant to the group. principal.Store meets it.
type Directory interface {
	// GetPrincipal returns the principal with the ID id, or
	// principal.ErrNotFound.
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
	// GetPrincipalBySubject returns the principal with the subject, or
	// principal.ErrNotFound.
	GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error)
	// GetGroup returns the group with the ID id, or principal.ErrNotFound.
	GetGroup(ctx context.Context, id string) (principal.Group, error)
	// ListMembers returns the members of the group groupID, ordered by
	// subject, or principal.ErrNotFound when the group does not exist.
	ListMembers(ctx context.Context, groupID string, q principal.Query) ([]principal.Member, int64, error)
}

// Namespaces is what the service reads of the namespaces: one namespace, so
// that a grant names one that exists. namespace.Store meets it.
type Namespaces interface {
	GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// Settings answers the effective value of an installation setting.
// *setting.Service meets it.
type Settings interface {
	// Effective returns the setting key of scope with its effective value
	// and its source.
	Effective(ctx context.Context, scope setting.Scope, key string) (setting.Item, error)
}

// ServiceConfig holds the dependencies of a Service.
type ServiceConfig struct {
	Store      Store
	Directory  Directory
	Namespaces Namespaces
	Authorizer *Authorizer
	// Reach holds the ports that the compare of a grant on a service
	// principal reads: the grants, the roles, the callers and the
	// principals. A grant of a role with a delegation action on a service
	// principal needs it: the reach of the principal must fit inside the
	// reach of the granter. A port that is nil refuses such a grant.
	Reach ReachConfig
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
	// NewID returns a new opaque ID with the prefix it takes. Nil means
	// random IDs.
	NewID func(prefix string) string
	// BootstrapAdmins are the subjects of the bootstrap admin tokens (ADR
	// 6). They hold every action with no grant, so an access-review export
	// shows one row for each.
	BootstrapAdmins []string
	// Settings reads the installation settings, for the cap of the export
	// of a collection. Nil means DefaultCollectionUnitCap.
	Settings Settings
	// LimitGroups reads the access limits that a change of the members of
	// a group can lift. Nil keeps the check of a group to its grants: a
	// setup that keeps no access limits names no group.
	LimitGroups LimitGroups
}

// Service implements the role and grant use cases.
//
// Each change takes the audit entry of the caller: who acted, from where,
// through which channel, and the action. The Service sets the time from its
// own clock, the scope, the kind change, the outcome success and the record,
// and the store appends the entry in the transaction of the change.
type Service struct {
	store      Store
	directory  Directory
	namespaces Namespaces
	authz      *Authorizer
	reach      ReachConfig
	now        func() time.Time
	newID      func(prefix string) string
	bootstrap  []string
	settings   Settings
	limits     LimitGroups
	// accessLimits is nil when the server keeps no access limits. See
	// SetAccessLimits.
	accessLimits limitProber
	// holder reads the holder of a grant in the transaction of a write,
	// when the Service runs in one. Nil reads the directory.
	holder principalReader
	// trustFresh asks for a fresh authentication before a decision on the trust
	// of a group. WithTrustDecisions sets it.
	trustFresh freshstep.Guard
}

// NewService returns a Service. Store, Directory, Namespaces and Authorizer
// are required.
func NewService(cfg ServiceConfig) (*Service, error) {
	switch {
	case cfg.Store == nil:
		return nil, fmt.Errorf("%w: access store", ErrMissingDependency)
	case cfg.Directory == nil:
		return nil, fmt.Errorf("%w: directory", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return nil, fmt.Errorf("%w: namespaces", ErrMissingDependency)
	case cfg.Authorizer == nil:
		return nil, fmt.Errorf("%w: authorizer", ErrMissingDependency)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	newID := cfg.NewID
	if newID == nil {
		newID = ident.NewID
	}

	return &Service{
		store:        cfg.Store,
		directory:    cfg.Directory,
		namespaces:   cfg.Namespaces,
		authz:        cfg.Authorizer,
		reach:        cfg.Reach,
		now:          now,
		newID:        newID,
		bootstrap:    slices.Clone(cfg.BootstrapAdmins),
		settings:     cfg.Settings,
		limits:       cfg.LimitGroups,
		holder:       nil,
		accessLimits: nil,
		trustFresh:   freshstep.Guard{},
	}, nil
}

// Authorizer returns the authorizer that the service checks grants with.
func (s *Service) Authorizer() *Authorizer {
	return s.authz
}

// Now returns the time of the Service clock, in UTC to the millisecond:
// the time a change and its audit entry carry.
func (s *Service) Now() time.Time {
	return s.now().UTC().Truncate(time.Millisecond)
}

// ListRoles returns the built-in roles, then the custom roles by name.
func (s *Service) ListRoles(ctx context.Context) ([]Role, error) {
	custom, err := s.store.ListRoles(ctx)
	if err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}

	return append(BuiltInRoles(), custom...), nil
}

// GetRole returns the built-in or custom role with the ID id.
func (s *Service) GetRole(ctx context.Context, id string) (Role, error) {
	return s.authz.role(ctx, id)
}

// RoleInput names the fields of a custom role.
type RoleInput struct {
	Name        string
	Description string
	Actions     []identity.Action
}

// CreateRole validates and stores a custom role, with the entry e. caller
// must hold every action of the role on the installation: a role is a grant
// waiting to happen, so it cannot hold more than its maker.
func (s *Service) CreateRole(
	ctx context.Context,
	e audit.Entry,
	caller identity.Principal,
	in RoleInput,
) (Role, error) {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return Role{}, err
	}

	at := s.Now()
	r := Role{
		CreatedAt: at, UpdatedAt: at, ID: s.newID(roleIDPrefix), Name: in.Name,
		Description: in.Description, Actions: normalizeActions(in.Actions), BuiltIn: false,
	}

	if err := validateRole(r); err != nil {
		return Role{}, err
	}

	if err := s.checkEscalation(ctx, caller, identity.ServerObject(), r); err != nil {
		return Role{}, err
	}

	if err := s.store.CreateRole(ctx, r, change(e, at, RoleRef(r.ID))); err != nil {
		return Role{}, fmt.Errorf("create role %q: %w", in.Name, err)
	}

	return r, nil
}

// UpdateRole replaces the fields of the custom role with the ID id, with
// the entry e. A built-in role answers ErrBuiltIn. caller must hold every
// action of the new set on the installation, because each current grant of
// the role gives the new set at once. caller must also hold every action
// that the change takes away, because each current grant of the role loses
// it at once, as a revoke would. A role that a current grant gives on an
// object other than the installation keeps data actions only (ErrInUse).
// The store runs these checks in the transaction of the write.
//
// The audit entry names the actions that the update gives and takes away, in
// the changes "actionsAdded" and "actionsRemoved". The change "selfGrant" with
// the value "true" says that the caller holds the role and gets an action. The
// service reads the role and the grants of the caller before the write, so the
// entry can miss a change that commits in between.
func (s *Service) UpdateRole(
	ctx context.Context, e audit.Entry, caller identity.Principal, id string, in RoleInput,
) (Role, error) {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return Role{}, err
	}

	if _, ok := BuiltInRole(id); ok {
		return Role{}, fmt.Errorf("%w: %q", ErrBuiltIn, id)
	}

	r, err := s.store.GetRole(ctx, id)
	if err != nil {
		return Role{}, fmt.Errorf("update role %q: %w", id, err)
	}

	current := r

	r.Name = in.Name
	r.Description = in.Description
	r.Actions = normalizeActions(in.Actions)
	r.UpdatedAt = s.Now()

	err = validateRole(r)
	if err != nil {
		return Role{}, err
	}

	e, err = s.withRoleChange(ctx, e, caller, current, r)
	if err != nil {
		return Role{}, err
	}

	w := *s
	w.snapshotLimits(ctx, caller)

	// The store runs the checks in the transaction of the write, so a
	// revoke, a membership change, a grant or a role update that commits
	// first is visible to them.
	err = s.store.UpdateRole(ctx, r, change(e, r.UpdatedAt, RoleRef(id)), w.roleCheck(caller, r))
	if err != nil {
		return Role{}, fmt.Errorf("update role %q: %w", id, err)
	}

	return r, nil
}

// DeleteRole ends the custom role with the ID id, with the entry e. A
// built-in role answers ErrBuiltIn, and a role that a current grant holds
// ErrInUse.
func (s *Service) DeleteRole(ctx context.Context, e audit.Entry, id string) error {
	if err := identity.RefuseJobChange(e.JobID); err != nil {
		return err
	}

	if _, ok := BuiltInRole(id); ok {
		return fmt.Errorf("%w: %q", ErrBuiltIn, id)
	}

	if err := s.store.DeleteRole(ctx, id, change(e, s.Now(), RoleRef(id))); err != nil {
		return fmt.Errorf("delete role %q: %w", id, err)
	}

	return nil
}

// normalizeActions returns actions sorted, without duplicates.
func normalizeActions(actions []identity.Action) []identity.Action {
	out := make([]identity.Action, 0, len(actions))

	for _, a := range actions {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}

	sortActions(out)

	return out
}

// validateRole checks the name, the description and the actions of a custom
// role. A name holds 1 to 64 letters, digits, '-', '_' and '.', and is not
// the name of a built-in role. Each action is classified, and no action is
// a self action, which every signed-in principal holds anyway.
func validateRole(r Role) error {
	if !ident.Valid(r.Name, maxRoleNameLength) {
		return fmt.Errorf("%w: role name %q", ErrInvalid, r.Name)
	}

	if _, builtIn := BuiltInRole(strings.ToLower(r.Name)); builtIn {
		return fmt.Errorf("%w: %q is the name of a built-in role", ErrInvalid, r.Name)
	}

	if len(r.Description) > maxRoleDescriptionLength || ident.HasHidden(r.Description) {
		return fmt.Errorf("%w: role description", ErrInvalid)
	}

	if len(r.Actions) == 0 {
		return fmt.Errorf("%w: a role needs at least one action", ErrInvalid)
	}

	for _, a := range r.Actions {
		family, known := FamilyOf(a)
		if !known || family == FamilySelf {
			return fmt.Errorf("%w: unknown action %q", ErrInvalid, a)
		}
	}

	return nil
}

// GrantInput names a new grant.
type GrantInput struct {
	// ExpiresAt is the end of the new grant. Nil means that the grant has
	// no end.
	ExpiresAt *time.Time
	Object    identity.Object
	Role      string
	Subject   Subject
}

// Grant gives the role in to the subject in on the object in, for granter,
// with the entry e. It checks that the subject exists, that the namespace
// of the object exists, that a role with an operator or administration
// action goes on the installation only, that a grant on a principal names a
// service principal and a role with delegation actions only, and that
// granter holds every action of the role on the object, directly or through
// an object that holds it. A role with a delegation action also needs
// server:manage-access on the installation. The caller has already
// authorized the manage-access action of the object. The store runs the
// checks of the role and of the actions of granter in the transaction of
// the write.
//
// The audit entry of a grant to a service principal names, in the change
// "tokenManagers", every holder of principal:manage-tokens on that
// principal: each of them can act as the principal, with the new grant
// too. The audit entry of a grant to a group names, in one change
// "tokenManagers", the same list for each service principal that is a
// member of the group, as one line per principal in the form
// "<principal ID>: <holder>, <holder>", with the lines sorted by principal
// ID. The audit entry of a grant that the granter gives to itself, or to a
// group with the granter as a member, holds the change "selfGrant" with the
// value "true".
func (s *Service) Grant(ctx context.Context, e audit.Entry, granter identity.Principal, in GrantInput) (Grant, error) {
	return s.GrantWithTrust(ctx, e, granter, in, nil)
}

// grantWithReference returns the reference from the write transaction
// only after the store accepts the grant.
func grantWithReference(
	ctx context.Context, s *Service, e audit.Entry, granter identity.Principal, in decidedInput,
) (Grant, *grantReference, error) {
	role, fence, err := s.checkGrantedRequest(ctx, e, granter, &in)
	if err != nil {
		return Grant{}, nil, err
	}

	s, chain, err := s.prepareGrantWrite(ctx, granter, in.Object, in.moreActions()...)
	if err != nil {
		return Grant{}, nil, err
	}

	if e, err = s.withTokenManagers(ctx, e, in.Subject); err != nil {
		return Grant{}, nil, err
	}

	if e, err = s.withSelfGrant(ctx, e, granter, in.Subject); err != nil {
		return Grant{}, nil, err
	}

	// Defense in depth: the HTTP handler checks the same bound of the expiry;
	// this check stays so that a new caller cannot skip it. The authorizer
	// drops an expired grant, and the grant expiry sweep ends it.
	expiresAt := normalizeGrantExpiry(in.ExpiresAt)
	now := s.Now()
	if err := validateGrantExpiry(expiresAt, now); err != nil {
		return Grant{}, nil, err
	}
	g := Grant{
		ExpiresAt: expiresAt,
		CreatedAt: now, Condition: nil, Object: in.Object, ID: s.newID(grantIDPrefix),
		Role: role.ID, CreatedBy: granter.Subject, Subject: in.Subject,
	}

	// The store checks the role and the actions of granter again in the
	// transaction of the write, so a revoke, a membership change or a role
	// update that commits first is visible to the check.
	compare := s.grantCheck(granter, in.Object, chain, role.ID)
	decided := s.trustDecisionCheck(ctx, granter, g, in.decision)

	var ref *grantReference
	check := compareThenDecide(compare, decided, &ref)

	if err := s.storeGrant(ctx, e, g, grantWrite{fence: fence, decision: in.decision, check: check}); err != nil {
		return Grant{}, nil, fmt.Errorf("create grant: %w", err)
	}

	return g, ref, nil
}

// compareThenDecide returns the check of a grant write: compare, whose answer
// goes to ref, and then decided.
func compareThenDecide(
	compare func(context.Context, GrantReads) (*grantReference, error), decided GrantCheck, ref **grantReference,
) GrantCheck {
	return func(ctx context.Context, reads GrantReads) error {
		answer, err := compare(ctx, reads)
		if err != nil {
			return err
		}

		*ref = answer

		return decided(ctx, reads)
	}
}

// ConnectGrantCheck returns the check that the connect store runs for the
// ceiling grant g of an agent in the transaction of the connect write: the
// role of g, as it is in that transaction, goes on the object of g and is
// not protected, and granter still holds the action that the connect needs on
// that object: server:manage-agent on the installation, and the
// manage-access action of the object on any other object. It reads the chain
// of the object of g before the write. It meets the grant checks port of the
// agent service.
func (s *Service) ConnectGrantCheck(ctx context.Context, granter identity.Principal, g Grant) (GrantCheck, error) {
	s, chain, err := s.prepareGrantWrite(ctx, granter, g.Object)
	if err != nil {
		return nil, err
	}

	return func(ctx context.Context, reads GrantReads) error {
		w, ctx := s.within(ctx, reads, g.Object, chain)

		r, err := w.GetRole(ctx, g.Role)
		if err != nil {
			return err
		}

		// Defense in depth: checkRoleOn refuses an unknown kind too. This
		// check stays so that a new case in checkRoleOn cannot let an object
		// of no known kind take a ceiling grant.
		kind, ok := KindOf(g.Object)
		if !ok {
			return fmt.Errorf("%w: the object %q takes no ceiling grant of an agent", ErrInvalid, g.Object.String())
		}

		if err := checkRoleOn(kind, r); err != nil {
			return err
		}

		// Defense in depth: NewConnectWrite accepts the two ceiling roles
		// only, and Grant refuses a protected role for an agent. This check
		// stays so that a role that changes to hold a sensitive action, or a
		// caller that skips the constructor, cannot give the agent that role.
		if IsProtectedRole(r) {
			return fmt.Errorf(
				"%w: the role %q is protected; an agent holds its ceiling grants only",
				ErrInvalid, r.ID,
			)
		}

		// Defense in depth: the connect service authorizes granter for the
		// same action before it builds the write. This check stays so that a
		// grant that a revoke made stale, or a caller that skips the service,
		// cannot give the agent a role on an object that granter cannot
		// manage.
		return w.authz.Authorize(ctx, granter, connectGrantAction(kind), g.Object)
	}, nil
}

// connectGrantAction returns the action that the granter of a ceiling grant
// of an agent holds on an object of kind: server:manage-agent on the
// installation, and the manage-access action of the object on any other
// object.
func connectGrantAction(kind ObjectKind) identity.Action {
	if kind == ObjectInstallation {
		return identity.ActionServerManageAgent
	}

	return manageAccessAction(kind)
}

// GetGrant returns the current grant with the ID id, or ErrNotFound.
func (s *Service) GetGrant(ctx context.Context, id string) (Grant, error) {
	// Defense in depth: the HTTP handler and both store adapters check the
	// shape of the ID too. This check stays so that a new caller of the
	// service cannot read or end a grant by a text that is not a grant ID. It
	// does not rely on the handler or on the store.
	if !ValidGrantID(id) {
		return Grant{}, errBadGrantID()
	}

	g, err := s.store.GetGrant(ctx, id)
	if err != nil {
		return Grant{}, fmt.Errorf("get grant: %w", err)
	}

	return g, nil
}

// Revoke ends the grant with the ID id on obj for caller, with the entry e.
// A grant on another object answers ErrNotFound, so a caller cannot revoke
// through an object that it manages a grant that it does not manage. caller
// must hold every action that the grant gives on its object (ErrEscalation),
// as it must to make the grant. The caller has already authorized the
// manage-access action of obj.
func (s *Service) Revoke(
	ctx context.Context, e audit.Entry, caller identity.Principal, obj identity.Object, id string,
) (Grant, error) {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return Grant{}, err
	}

	// Defense in depth: the HTTP handler and both store adapters check the
	// shape of the ID too. This check stays so that a new caller of the
	// service cannot read or end a grant by a text that is not a grant ID. It
	// does not rely on the handler or on the store.
	if !ValidGrantID(id) {
		return Grant{}, errBadGrantID()
	}

	g, err := s.store.GetGrant(ctx, id)
	if err != nil {
		return Grant{}, revokeReadError(err)
	}

	if obj, err = s.existingObject(ctx, obj); err != nil {
		return Grant{}, err
	}

	if !sameTarget(g.Object, obj) {
		return Grant{}, revokeReadError(ErrNotFound)
	}

	return s.revokeStored(ctx, e, caller, g, id)
}

// RevokeByID ends the grant with the ID id, whatever its object, for
// caller, with the entry e. It reads the grant and revokes it on its own
// object, with every check of Revoke. An unknown ID answers ErrNotFound,
// and a grant that gives an action the caller does not hold answers
// ErrEscalation. The caller authorizes the manage-access action of the
// grant's object before this call.
func (s *Service) RevokeByID(ctx context.Context, e audit.Entry, caller identity.Principal, id string) (Grant, error) {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return Grant{}, err
	}

	// Defense in depth: the HTTP handler and both store adapters check the
	// shape of the ID too. This check stays so that a new caller of the
	// service cannot read or end a grant by a text that is not a grant ID. It
	// does not rely on the handler or on the store.
	if !ValidGrantID(id) {
		return Grant{}, errBadGrantID()
	}

	g, err := s.store.GetGrant(ctx, id)
	if err != nil {
		return Grant{}, revokeReadError(err)
	}

	return s.revokeStored(ctx, e, caller, g, id)
}

// PageRequest asks for one page of the grants on an object. Cursor is the
// opaque NextCursor of the page before, or empty for the first page, at most
// principal.MaxCursorLength bytes. Limit is 1 to MaxLimit. 0 means that the
// request names no limit, and reads DefaultLimit rows: the HTTP adapter
// refuses a limit of 0 that a request names. Holder, when it is not empty,
// keeps the grants of one subject (the text form, ErrInvalid otherwise).
// Role, when it is not empty, keeps the grants of one role.
type PageRequest struct {
	Cursor string
	Holder string
	Role   string
	Limit  int
}

// Page is one page of grants with their holders. Total is the count of
// every current grant on the object that matches the filters. NextCursor is
// empty on the last page.
type Page struct {
	Grants     []ListedGrant
	NextCursor string
	Total      int64
}

// ListGrants returns one page of the current grants on obj, ordered by
// subject then role.
func (s *Service) ListGrants(ctx context.Context, obj identity.Object, req PageRequest) (Page, error) {
	q, err := grantQuery(req)
	if err != nil {
		return Page{}, err
	}

	limit := q.Limit
	q.Limit++

	if obj, err = s.existingObject(ctx, obj); err != nil {
		return Page{}, err
	}

	listed, total, err := s.store.ListGrantsOn(ctx, obj, q)
	if err != nil {
		return Page{}, fmt.Errorf("list grants on %q: %w", obj.String(), err)
	}

	if err := s.currentListedUnits(ctx, listed); err != nil {
		return Page{}, err
	}

	out := Page{Grants: listed, NextCursor: "", Total: total}

	if len(listed) > limit {
		out.Grants = listed[:limit]
		last := out.Grants[limit-1].Grant
		out.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(last.Subject.String() + "\x00" + last.Role))
	}

	return out, nil
}

// GrantsOf returns the current grants of subject, on every object. A read
// takes no audit entry.
func (s *Service) GrantsOf(ctx context.Context, subject Subject) ([]Grant, error) {
	grants, err := s.store.GrantsOf(ctx, subject)
	if err != nil {
		return nil, fmt.Errorf("read grants of %s: %w", subject.String(), err)
	}

	return grants, nil
}

// grantFilters checks the holder and role filters of req and sets them on
// q.
func grantFilters(q *GrantQuery, req PageRequest) error {
	if req.Holder != "" {
		holder, err := ParseSubject(req.Holder)
		if err != nil {
			return err
		}

		q.Subject = holder.String()
	}

	if req.Role != "" && !ident.Valid(req.Role, maxRoleFilterLength) {
		return fmt.Errorf("%w: role filter %q is not a role ID", ErrInvalid, req.Role)
	}

	q.Role = req.Role

	return nil
}

// maxRoleFilterLength bounds the role filter of a grant list, in bytes. A
// role ID is far shorter.
const maxRoleFilterLength = 128

// grantQuery validates req and returns the store query of its page.
func grantQuery(req PageRequest) (GrantQuery, error) {
	q := GrantQuery{AfterSubject: "", AfterRole: "", Subject: "", Role: "", Limit: req.Limit}

	if err := grantFilters(&q, req); err != nil {
		return GrantQuery{}, err
	}

	switch {
	case q.Limit == 0:
		q.Limit = DefaultLimit
	case q.Limit < 1 || q.Limit > MaxLimit:
		return GrantQuery{}, fmt.Errorf("%w: limit %d is not 1 to %d", ErrInvalid, req.Limit, MaxLimit)
	default:
	}

	if req.Cursor == "" {
		return q, nil
	}

	if len(req.Cursor) > principal.MaxCursorLength {
		return GrantQuery{}, fmt.Errorf("%w: cursor longer than %d bytes", ErrInvalid, principal.MaxCursorLength)
	}

	raw, err := base64.RawURLEncoding.DecodeString(req.Cursor)

	subject, role, found := strings.Cut(string(raw), "\x00")
	if err != nil || !found || !utf8.ValidString(subject+role) || strings.ContainsRune(role, 0) {
		return GrantQuery{}, fmt.Errorf("%w: cursor", ErrInvalid)
	}

	q.AfterSubject, q.AfterRole = subject, role

	return q, nil
}

// housekeepingGrantCreator is the creator of the housekeeping grants of a new
// namespace: the server itself.
const housekeepingGrantCreator = "@server"

// housekeepingNamespaceGrants returns the grants of the housekeeping
// principals that act inside a namespace, on ns. The creator of each grant is
// the server and its time is the creation time of the namespace. newID makes
// the ID of each grant. The store writes the audit entry of each grant.
func housekeepingNamespaceGrants(newID func(prefix string) string, ns namespace.Namespace) []Grant {
	var grants []Grant

	for _, p := range principal.HousekeepingPurposes() {
		if !p.ActsInsideNamespace() {
			continue
		}

		grants = append(grants, Grant{
			ExpiresAt: nil,
			CreatedAt: ns.CreatedAt, Condition: nil, Object: identity.NamespaceObject(ns.Name),
			ID: newID(grantIDPrefix), Role: p.NamespaceRole(), CreatedBy: housekeepingGrantCreator,
			Subject: Subject{Kind: SubjectPrincipal, ID: p.ID()},
		})
	}

	return grants
}

// CreateNamespace stores ns with the entry e. It stores the grants of the
// housekeeping principals that act inside a namespace on ns in the same
// transaction. When creator is a stored principal, it stores the grant of the
// namespace-admin role on ns to creator too. The bootstrap admin token has no
// stored principal: it already holds every action, so it gets no creator
// grant. When opts.DefaultPlacement is true, it stores the default collection
// and the catch-all placement rules in the same transaction.
func (s *Service) CreateNamespace(
	ctx context.Context,
	e audit.Entry,
	creator identity.Principal,
	ns namespace.Namespace,
	opts CreateOptions,
) (*Grant, error) {
	if err := identity.RefuseJobChange(e.JobID, &creator); err != nil {
		return nil, err
	}

	plan := namespacePlan{options: opts, write: s.store.CreateNamespaceWithGrants}
	return plan.persist(ctx, s, e, creator, ns)
}

// RecordingOptions adds a conditional entry to the namespace create transaction.
type RecordingOptions struct {
	Options CreateOptions
	Record  audit.Conditional
}

// CreateNamespaceRecording also appends the conditional entry in the create transaction.
// A store without this operation returns ErrRecordingUnsupported.
func (s *Service) CreateNamespaceRecording(
	ctx context.Context,
	e audit.Entry,
	creator identity.Principal,
	ns namespace.Namespace,
	opts RecordingOptions,
) (*Grant, error) {
	if err := identity.RefuseJobChange(e.JobID, &creator); err != nil {
		return nil, err
	}

	store, ok := s.store.(RecordingCreator)
	if !ok {
		return nil, fmt.Errorf("create namespace %q: %w", ns.Name, ErrRecordingUnsupported)
	}
	write := func(ctx context.Context, ns namespace.Namespace, grants []Grant, d *NamespaceDefault, e audit.Entry) error {
		initial := NamespaceGrants{Grants: grants, Default: d}
		return store.CreateNamespaceWithGrantsRecording(ctx, ns, initial, e, opts.Record)
	}
	plan := namespacePlan{options: opts.Options, write: write}
	return plan.persist(ctx, s, e, creator, ns)
}

type namespacePlan struct {
	options CreateOptions
	write   func(context.Context, namespace.Namespace, []Grant, *NamespaceDefault, audit.Entry) error
}

func (plan namespacePlan) persist(
	ctx context.Context, s *Service,
	e audit.Entry,
	creator identity.Principal,
	ns namespace.Namespace,
) (*Grant, error) {
	// Defense in depth: the HTTP handler and namespace.Service check the name
	// too. This check stays so that a caller that builds the namespace itself
	// cannot store a name with the form of an ID. It does not rely on them.
	if _, err := namespace.ParseNewName(ns.Name.String()); err != nil {
		return nil, fmt.Errorf("create namespace: %w", err)
	}

	var def *NamespaceDefault

	if plan.options.DefaultPlacement {
		var defErr error

		def, defErr = s.namespaceDefault(e, ns)
		if defErr != nil {
			return nil, fmt.Errorf("create namespace %q: %w", ns.Name, defErr)
		}
	}

	record, err := s.directory.GetPrincipalBySubject(ctx, creator.Subject)

	grants := housekeepingNamespaceGrants(s.newID, ns)

	switch {
	case errors.Is(err, principal.ErrNotFound) && creator.Admin:
		entry := change(e, s.Now(), "namespace:"+ns.Name.String())
		if createErr := plan.write(ctx, ns, grants, def, entry); createErr != nil {
			return nil, fmt.Errorf("create namespace %q: %w", ns.Name, s.namespaceWriteError(ctx, e, createErr))
		}

		return nil, nil //nolint:nilnil // The bootstrap admin gets no grant, and nothing failed.
	case err != nil:
		return nil, fmt.Errorf("create namespace %q: %w", ns.Name, err)
	}

	g := Grant{
		ExpiresAt: nil,
		CreatedAt: s.Now(), Condition: nil, Object: identity.NamespaceObject(ns.Name), ID: s.newID(grantIDPrefix),
		Role: RoleNamespaceAdmin, CreatedBy: creator.Subject,
		Subject: Subject{Kind: SubjectPrincipal, ID: record.ID},
	}
	creatorEntry := change(e, g.CreatedAt, GrantRef(g))

	grants = append([]Grant{g}, grants...)

	if err := plan.write(ctx, ns, grants, def, creatorEntry); err != nil {
		return nil, fmt.Errorf("create namespace %q: %w", ns.Name, s.namespaceWriteError(ctx, e, err))
	}

	return &g, nil
}

// DefaultCollectionName is the name of the collection that a new namespace
// holds when the create request keeps the default placement.
const DefaultCollectionName = "default"

// defaultRuleCreator is the creator of the default collection and rules: the
// server makes them with the namespace, so no principal made them.
const defaultRuleCreator = "@server"

// RoleRef returns the audit object of the role id: "role:<id>".
func RoleRef(id string) string {
	return "role:" + id
}

// GrantRef returns the audit object of g. It names the whole tuple, so an
// entry still says what a grant gave after a revoke:
// "grant:<id> <subject> <role> <object>".
func GrantRef(g Grant) string {
	return GrantRowRef(g.ID, g.Subject.String(), g.Role, g.Object.String())
}

// GrantRowRef is GrantRef for the stored texts of a grant. A store uses it to
// end a grant without a decode of the row, so that a row that does not decode
// cannot keep the grant alive.
func GrantRowRef(id, subject, role, object string) string {
	return "grant:" + id + " " + subject + " " + role + " " + object
}

// GrantIDRef returns the audit object of the grant id when the grant is not
// read: "grant:<id>", or "grant:invalid" for a text that is not a grant ID,
// so request text never reaches the audit log.
func GrantIDRef(id string) string {
	if ValidGrantID(id) {
		return "grant:" + id
	}

	return "grant:invalid"
}

// maxGrantIDLength bounds a grant ID, in bytes.
const maxGrantIDLength = 64

// minGrantIDSuffixLength is the least number of bytes that a grant ID holds
// after GrantIDPrefix. The bare prefix names no grant.
const minGrantIDSuffixLength = 1

// ValidGrantID reports whether id has the shape of a grant ID: GrantIDPrefix,
// at least minGrantIDSuffixLength bytes after it, and at most maxGrantIDLength
// bytes in all, of valid identifier characters. Each layer that takes a grant
// ID from outside the process checks it with this function before it reads or
// ends the grant: the HTTP handler, the service, both store adapters and the
// check of a restore.
func ValidGrantID(id string) bool {
	return strings.HasPrefix(id, grantIDPrefix) &&
		len(id) >= len(grantIDPrefix)+minGrantIDSuffixLength &&
		ident.Valid(id, maxGrantIDLength)
}

// errBadGrantID reports a grant ID that has no grant ID shape. The text holds
// no part of the ID, so request text never reaches an error, a log or an
// audit entry. It wraps ErrInvalid.
func errBadGrantID() error {
	return fmt.Errorf("%w: the grant ID is not a grant ID", ErrInvalid)
}

// revokeReadError wraps the error of the read of the grant to revoke. The
// text holds no part of the ID and no object, so every unknown grant, and a
// grant on another object, answers with the same text, and a caller cannot
// tell them apart. It keeps the sentinel of err.
func revokeReadError(err error) error {
	return fmt.Errorf("revoke grant: %w", err)
}

// change completes the entry of the caller for one change of the record
// object at the time at.
func change(e audit.Entry, at time.Time, object string) audit.Entry {
	e.At = at
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess
	e.Object = object

	return e
}

// grantChange completes the entry of the caller for one change of the
// grant record object at the time at, in the audit scope of fence: the
// namespace of the grant, or audit.ServerScope for the installation.
func grantChange(e audit.Entry, at time.Time, fence namespace.Fence, object string) audit.Entry {
	e = change(e, at, object)
	if fence.Namespace != "" {
		e.Namespace = fence.Namespace
	}

	return e
}

// CheckGroupGrants implements principal.Guard: caller must hold every action
// that the current grants of the group give, on each of their objects.
//
// An access limit or a gate of a scope that names the group holds for the
// members of the group, so the change can lift it for one member: an add to
// a group of an unless clause, a remove from a group of a when clause or of
// the principal scope. A rename removes the members from the old name and
// adds them to the new name, so it can lift an object that names either name.
// An add to a group of an approval rule makes the member an approver, which
// widens access.
// The caller must be a site administrator then: the bootstrap administrator,
// or a caller whom the access decision allows every action of the
// site-administrator role on the installation. A change that can only add a
// forbid keeps the grants check, and a read or a parse that fails refuses
// the change.
func (s *Service) CheckGroupGrants(
	ctx context.Context, caller identity.Principal, groupID, newName string, change principal.GroupChange,
) error {
	if err := s.checkSubjectGrants(ctx, caller, Subject{Kind: SubjectGroup, ID: groupID}); err != nil {
		return err
	}

	if s.limits == nil {
		return nil
	}

	siteAdministrator, err := s.isSiteAdministrator(ctx, caller)
	if err != nil {
		return fmt.Errorf("%w: check the site administrator actions of the caller: %w", ErrEscalation, err)
	}

	if siteAdministrator {
		return nil
	}

	limit, lifted, err := s.limits.LimitLiftedBy(ctx, groupID, newName, change)
	if err != nil {
		return fmt.Errorf(
			"%w: read the access limits, gates, approval rules and approval defaults that name the group %q: %w",
			ErrEscalation, groupID, err,
		)
	}

	if !lifted {
		return nil
	}

	kind := limitKindText(limit.Kind)

	if !s.limitReadable(ctx, caller, limit) {
		return fmt.Errorf(
			"%w: %s that you cannot read names the group %q: only a site administrator can %s",
			ErrEscalation, kind, groupID, groupChangeText(change),
		)
	}

	// A scope holds one approval default, so its ref has no ID.
	if limit.ID == "" {
		return fmt.Errorf(
			"%w: %s of %s names the group %q: only a site administrator can %s",
			ErrEscalation, kind, limit.Scope, groupID, groupChangeText(change),
		)
	}

	return fmt.Errorf(
		"%w: %s %q of %s names the group %q: only a site administrator can %s",
		ErrEscalation, kind, limit.ID, limit.Scope, groupID, groupChangeText(change),
	)
}

// limitKindText returns the kind of ref with its article. A ref with no kind
// counts as an access limit: defense in depth, because it comes from a reader
// of another version.
func limitKindText(kind LimitKind) string {
	if kind == "" {
		kind = LimitKindAccessLimit
	}

	if kind == LimitKindAccessLimit || kind == LimitKindApprovalRule || kind == LimitKindApprovalDefault {
		return "an " + string(kind)
	}

	return "a " + string(kind)
}

// groupChangeText returns the text of the change for the refusal of a group
// that an access limit, a gate or an approval rule names.
func groupChangeText(change principal.GroupChange) string {
	switch change {
	case principal.GroupChangeAddMember:
		return "add a member"
	case principal.GroupChangeRemoveMember:
		return "remove a member"
	case principal.GroupChangeDelete:
		return "delete the group"
	case principal.GroupChangeRename:
		return "rename the group"
	default:
		return "change the members"
	}
}

// CheckPrincipalGrants implements principal.Guard: caller must hold every
// action that the current grants of the principal give, on each of their
// objects. The delete of a principal also ends its memberships, and the
// enable restores them, so the grants of each of its current groups count
// too.
func (s *Service) CheckPrincipalGrants(ctx context.Context, caller identity.Principal, principalID string) error {
	if caller.Admin {
		return nil
	}

	p, err := s.directory.GetPrincipal(ctx, principalID)
	if errors.Is(err, principal.ErrNotFound) {
		// Nothing to take away or restore: the store answers the delete or the enable.
		return nil
	}

	if err != nil {
		return fmt.Errorf("read principal %q: %w", principalID, err)
	}

	subjects, err := s.authz.subjectsOf(
		ctx,
		identity.Principal{
			TemporaryAdministrator: false,
			TemporaryExpiresAt:     time.Time{},
			Subject:                p.Subject,
			DisplayName:            "",
			Admin:                  false,
			TokenID:                "",
			TokenExpiresAt:         time.Time{},
			Kind:                   "",
			Credential:             "",
			JobID:                  "",
		},
	)
	if err != nil {
		return err
	}

	for _, subject := range subjects {
		if err := s.checkSubjectGrants(ctx, caller, subject); err != nil {
			return err
		}
	}

	return nil
}

// CheckGroupReach implements principal.GroupReach: caller must hold the
// reach of every service principal that the current grants of the group
// give. A membership gives the grants of the group, and a grant on a
// service principal with a delegation action lets its holder act as that
// principal, with every grant that it has now or gets later. It returns an
// error that wraps identity.ErrDenied when the reach of the caller does not
// hold every action, and when it cannot read what it needs.
func (s *Service) CheckGroupReach(ctx context.Context, caller identity.Principal, groupID string) error {
	if caller.Admin {
		return nil
	}

	grants, err := s.store.GrantsOf(ctx, Subject{Kind: SubjectGroup, ID: groupID})
	if err != nil {
		return fmt.Errorf("%w: read the grants of group %q: %w", identity.ErrDenied, groupID, err)
	}

	// Defense in depth: the sweep ends an expired grant; a check of what a
	// group can reach drops one that has ended.
	grants = liveGrants(grants, s.Now())

	for i := range grants {
		role, err := s.GetRole(ctx, grants[i].Role)
		if errors.Is(err, ErrNotFound) {
			// A deleted custom role gives nothing, so it checks nothing.
			continue
		}

		if err != nil {
			return fmt.Errorf("%w: read the role %q: %w", identity.ErrDenied, grants[i].Role, err)
		}

		if err := s.checkPrincipalReach(ctx, caller, grants[i].Object, role); err != nil {
			return fmt.Errorf("%w: %w", identity.ErrDenied, err)
		}
	}

	return nil
}

// GroupReachCheck implements principal.GroupReach: it returns the MemberCheck
// that a member add to the group groupID, by caller, runs in its write
// transaction. The check reads the grants of the group, their roles and the
// reach of each target through the existing scope helper (Service.within), as
// the existing grant check does, and builds the cover proof. When r does not
// give the grant reads of the access package, it refuses with an error that
// wraps the denied error of the identity package.
func (s *Service) GroupReachCheck(
	ctx context.Context,
	caller identity.Principal,
	groupID string,
) principal.MemberCheck {
	if !caller.Admin {
		w := *s
		w.snapshotReach(ctx)
		s = &w
	}

	return func(ctx context.Context, r principal.GroupReads) error {
		if caller.Admin {
			return nil
		}

		// The store passes a value that implements principal.GroupReads,
		// access.GrantReads and access.ReachReads. We need the reach reads
		// for the check.
		reachReads, ok := r.(ReachReads)
		if !ok {
			return fmt.Errorf("%w: the store passed reads that do not implement access.ReachReads", identity.ErrDenied)
		}

		// Use the same pattern as grantCheck: create a service copy with
		// the transaction reads and run the check on it.
		w, ctx := s.within(ctx, reachReads, identity.ServerObject(), []identity.Object{identity.ServerObject()})

		grants, err := reachReads.GrantsOf(ctx, Subject{Kind: SubjectGroup, ID: groupID})
		if err != nil {
			return fmt.Errorf("%w: read the grants of group %q: %w", identity.ErrDenied, groupID, err)
		}

		// Defense in depth: same expiry check as in CheckGroupReach.
		grants = liveGrants(grants, w.Now())

		for i := range grants {
			if err := checkOneGroupGrant(ctx, w, caller, grants[i]); err != nil {
				return err
			}
		}
		return nil
	}
}

// checkOneGroupGrant checks the cover of one grant of the group: it reads the
// role and checks that caller covers the reach of its target. A deleted custom
// role gives nothing, so it checks nothing.
func checkOneGroupGrant(ctx context.Context, w *Service, caller identity.Principal, grant Grant) error {
	role, err := w.getRoleFromReads(ctx, grant.Role)
	if errors.Is(err, ErrNotFound) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("%w: read the role %q: %w", identity.ErrDenied, grant.Role, err)
	}

	// Defense in depth: the target counts as if it were enabled, as in
	// CheckGroupReach before the write. This check does not rely on that one: a
	// grant of the target that commits between the two counts only here.
	if _, err := w.checkedPrincipalReach(ctx, caller, grant.Object, role, grantTargetReach); err != nil {
		return fmt.Errorf("%w: %w", identity.ErrDenied, err)
	}

	return nil
}

// CheckMove runs the escalation check of a move. A grant on the target that is
// added after the check and before the move is written is not checked here.
// Only a caller with manage-access on the collection can add a grant to it, and
// that caller's own escalation check covers the grant, so the result is a
// normal grant on the collection and not a silent escalation.
//
// CheckMove refuses a move of the unit into the collection target unless the
// caller holds, on the unit, every action of every role that the target
// grants. A move gives the unit each grant of the target, so the check is the
// same one that a direct grant on the unit runs. It returns ErrNotFound when
// the unit or the target does not exist, and an error that wraps
// identity.ErrDenied and ErrEscalation when a grant of the target gives an
// action that the caller does not hold on the unit. A grant whose role no
// longer exists gives nothing, so it is skipped. On success it returns the
// stable ID of the target that it checked. The move is written with that ID,
// so a collection deleted and created again after the check is refused.
func (s *Service) CheckMove(
	ctx context.Context, caller identity.Principal, unit, target identity.Object,
) (string, error) {
	withID, err := s.existingObject(ctx, unit)
	if err != nil {
		return "", fmt.Errorf("move %s: %w", unit.String(), err)
	}

	targetWithID, err := s.existingObject(ctx, target)
	if err != nil {
		return "", fmt.Errorf("move %s into %s: %w", unit.String(), target.String(), err)
	}

	cursor := ""

	for {
		page, err := s.ListGrants(ctx, targetWithID, PageRequest{Cursor: cursor, Limit: MaxLimit, Holder: "", Role: ""})
		if err != nil {
			return "", fmt.Errorf("grants of %s: %w", target.String(), err)
		}

		for i := range page.Grants {
			if err := s.checkMoveGrant(ctx, caller, withID, page.Grants[i].Grant); err != nil {
				return "", err
			}
		}

		if page.NextCursor == "" {
			return targetWithID.CollectionID(), nil
		}

		cursor = page.NextCursor
	}
}

// checkGrantedRequest checks the role, the object, the grant and the reach of
// a grant before its write transaction, and returns its role and fence.
func (s *Service) checkGrantedRequest(
	ctx context.Context, e audit.Entry, granter identity.Principal, in *decidedInput,
) (Role, namespace.Fence, error) {
	var noFence namespace.Fence

	if err := identity.RefuseJobChange(e.JobID, &granter); err != nil {
		return Role{}, noFence, err
	}

	role, err := s.grantedRole(ctx, granter, *in)
	if err != nil {
		return Role{}, noFence, err
	}

	if in.Object, err = s.existingObject(ctx, in.Object); err != nil {
		return Role{}, noFence, err
	}

	fence, err := s.checkGrant(ctx, in.GrantInput, role)
	if err != nil {
		return Role{}, noFence, err
	}

	// Defense in depth: this reach check runs before the write transaction.
	// The same cover check runs again in the write transaction in
	// grantCheck. It stays here so a non-covering caller is refused before
	// the write takes a lock, and it does not rely on the check in the
	// transaction. The reach of the principal is read here, before the
	// write: the reach reads the grants, the roles, the callers and the
	// principals of the whole installation.
	if err := s.checkPrincipalReach(ctx, granter, in.Object, role); err != nil {
		return Role{}, noFence, err
	}

	if err := s.checkEscalation(ctx, granter, in.Object, role); err != nil {
		return Role{}, noFence, err
	}

	if err := s.checkGranteeNotAgent(ctx, e, in.Subject, role); err != nil {
		return Role{}, noFence, err
	}

	return role, fence, nil
}

// namespaceDefault builds the default collection and one catch-all placement
// rule for each tool of ns. The rules hold the creator @server, so a user can
// tell them from the rules of a person.
func (s *Service) namespaceDefault(e audit.Entry, ns namespace.Namespace) (*NamespaceDefault, error) {
	name, err := collection.ParseName(DefaultCollectionName)
	if err != nil {
		return nil, fmt.Errorf("default collection name: %w", err)
	}

	now := s.Now()
	col := collection.Collection{
		CreatedAt: now, ID: s.newID("col-"), Ref: collection.Ref{Namespace: ns.Name, Name: name},
	}

	tools := collection.PlacementTools()
	rules := make([]collection.Rule, 0, len(tools))

	for i, tool := range tools {
		rules = append(rules, collection.Rule{
			CreatedAt: now, ID: s.newID("plr-"), Namespace: ns.Name, Tool: tool,
			Project: "*", Stack: "*", CollectionID: col.ID, CollectionName: name,
			CreatedBy: defaultRuleCreator, Position: i + 1,
		})
	}

	e.Reason = NamespaceDefaultReason

	return &NamespaceDefault{Collection: col, Rules: rules, Entry: e}, nil
}

// getRoleFromReads reads a single role from the transaction reads.
func (s *Service) getRoleFromReads(ctx context.Context, id string) (Role, error) {
	return s.GetRole(ctx, id)
}

// isSiteAdministrator is IsSiteAdministrator with the grants and the access limits
// that s asks.
func (s *Service) isSiteAdministrator(ctx context.Context, caller identity.Principal) (bool, error) {
	return holdsSiteAdministrator(caller, func(action identity.Action) error {
		return s.allowed(ctx, caller, action, identity.ServerObject())
	})
}

// IsSiteAdministrator reports whether the access decision of authz makes caller
// a site administrator: the bootstrap administrator, or a caller whom the
// decision allows every action of the site-administrator role on the
// installation. A caller that the decision refuses one action is not a site
// administrator. It returns the error of a decision that fails for another
// reason than a denial.
func IsSiteAdministrator(ctx context.Context, authz identity.Authorizer, caller identity.Principal) (bool, error) {
	return holdsSiteAdministrator(caller, func(action identity.Action) error {
		return authz.Authorize(ctx, caller, action, identity.ServerObject())
	})
}

// holdsSiteAdministrator is the rule of IsSiteAdministrator. ask decides one
// action of caller on the installation.
func holdsSiteAdministrator(caller identity.Principal, ask func(identity.Action) error) (bool, error) {
	if caller.Admin {
		return true, nil
	}

	for _, action := range builtInActions(RoleSiteAdministrator) {
		err := ask(action)
		if err == nil {
			continue
		}

		if errors.Is(err, identity.ErrDenied) {
			return false, nil
		}

		return false, fmt.Errorf("decide %s on the installation: %w", action, err)
	}

	return true, nil
}

// checkGranteeNotAgent refuses a protected role for a grantee of the kind
// agent, and writes its denied entry. The caller runs it after the granter
// is authorized, so a caller without the right learns nothing about the
// kind of the grantee.
//
// Defense in depth: the connect transaction refuses a protected role for the
// kind agent too, in its grant check. This check stays so that a caller that
// skips the connect cannot give Dusty a role above its ceiling: an agent
// holds its ceiling grants only.
func (s *Service) checkGranteeNotAgent(ctx context.Context, e audit.Entry, subject Subject, role Role) error {
	if subject.Kind != SubjectPrincipal || !IsProtectedRole(role) {
		return nil
	}

	p, err := s.directory.GetPrincipal(ctx, subject.ID)
	if err != nil {
		// Fail closed: a grantee that cannot be read may be an agent.
		return s.refuseAgentGrant(ctx, e, role.ID, "the grantee of a protected role cannot be read",
			fmt.Errorf("grant subject %s: %w", subject.String(), err))
	}

	if p.Kind == principal.KindAgent {
		return s.refuseAgentGrant(ctx, e, role.ID, "a protected role is not for an agent", fmt.Errorf(
			"%w: the role %q is protected; an agent holds its ceiling grants only",
			ErrInvalid, role.ID,
		))
	}

	return nil
}

// refuseAgentGrant appends one entry of the outcome denied for the refused
// grant of the protected role roleID, with the cause, in the scope of the
// installation, and returns err. The refusal changes no record, so the entry
// is the only write. The entry holds no value of the input. A failed append
// joins its error to err.
func (s *Service) refuseAgentGrant(ctx context.Context, e audit.Entry, roleID, cause string, err error) error {
	e.At = s.Now()
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeDenied
	e.Object = RoleRef(roleID)
	e.Changes = []audit.Change{{
		Key: "cause", Old: nil, New: cause, Layer: "", TakesEffect: "",
	}}

	if _, appendErr := s.store.AppendServer(ctx, e); appendErr != nil {
		return errors.Join(err, fmt.Errorf("append the audit entry of a refused grant: %w", appendErr))
	}

	return err
}

// limitReadable reports whether caller may read the gate configuration of
// the namespace of limit. The refusal of a change that can lift a limit
// names the limit, so it names it only when caller may read it. A scope
// that does not parse, and a scope with no namespace, name none that caller
// may read, so the text stays hidden.
func (s *Service) limitReadable(ctx context.Context, caller identity.Principal, limit LimitRef) bool {
	scope, err := gate.ParseScopeKey(limit.Scope)
	if err != nil {
		return false
	}

	ns := scope.Namespace()
	if ns == "" {
		return false
	}

	return s.allowed(ctx, caller, identity.ActionNamespaceReadGates, identity.NamespaceObject(ns)) == nil
}

// checkMoveGrant checks one grant of a move target against the unit it would
// reach. A role that no longer exists gives nothing, so it passes.
func (s *Service) checkMoveGrant(ctx context.Context, caller identity.Principal, unit identity.Object, g Grant) error {
	role, err := s.GetRole(ctx, g.Role)
	if errors.Is(err, ErrNotFound) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("role of grant %s: %w", g.ID, err)
	}

	if err := s.checkEscalation(ctx, caller, unit, role); err != nil {
		return fmt.Errorf("move %s: %w: %w", unit.String(), identity.ErrDenied, err)
	}

	return nil
}

// revokeStored ends the stored grant g with the ID id for caller, with the
// entry e. It holds the checks that Revoke and RevokeByID share: the caller
// holds every action the grant gives, and the entry goes in the scope of
// the grant. The store runs the check of the caller's actions in the
// transaction of the revoke.
func (s *Service) revokeStored(
	ctx context.Context, e audit.Entry, caller identity.Principal, g Grant, id string,
) (Grant, error) {
	fence, err := s.fenceOf(ctx, g.Object)
	if err != nil {
		return Grant{}, revokeReadError(err)
	}

	s, chain, err := s.prepareGrantWrite(ctx, caller, g.Object)
	if err != nil {
		return Grant{}, err
	}

	// The store checks that caller holds every action of g in the
	// transaction of the revoke, so a revoke, a membership change or a role
	// update that commits first is visible to the check.
	check := s.revokeCheck(caller, g, chain)

	if err := s.store.RevokeGrant(ctx, id, fence, grantChange(e, s.Now(), fence, GrantRef(g)), check); err != nil {
		return Grant{}, revokeReadError(err)
	}

	return g, nil
}

// checkGrant runs the checks of Grant that do not read the actions of the
// granter. It returns the fence of the namespace of the object, or the zero
// fence for the installation.
func (s *Service) checkGrant(ctx context.Context, in GrantInput, role Role) (namespace.Fence, error) {
	var none namespace.Fence

	kind, ok := KindOf(in.Object)
	if !ok {
		return none, fmt.Errorf("%w: object %q takes no grant", ErrInvalid, in.Object.String())
	}

	if err := s.checkSubject(ctx, in.Subject, role); err != nil {
		return none, err
	}

	if err := s.checkSubjectNamespace(ctx, in.Subject, in.Object); err != nil {
		return none, err
	}

	fence, err := s.fenceOf(ctx, in.Object)
	if err != nil {
		return none, fmt.Errorf("grant on %q: %w", in.Object.String(), err)
	}

	if kind == ObjectPrincipal {
		if err := s.checkPrincipalObject(ctx, in.Object); err != nil {
			return none, err
		}
	}

	if err := checkRoleOn(kind, role); err != nil {
		return none, err
	}

	return fence, nil
}

// checkRoleOn refuses role on an object of kind: a role with an action
// outside the data family on a namespace, a collection or a unit, and a
// role with no action or an action outside the delegation family on a
// principal.
func checkRoleOn(kind ObjectKind, role Role) error {
	switch kind {
	case ObjectInstallation:
	case ObjectPrincipal:
		if len(role.Actions) == 0 {
			return fmt.Errorf("%w: role %q holds no principal action; a grant on a principal needs one, "+
				"for example the role %s", ErrInvalid, role.ID, RoleTokenManager)
		}

		if a, ok := actionOutside(role, FamilyDelegation); ok {
			return fmt.Errorf("%w: role %q holds %s; a grant on a principal can give principal actions only, "+
				"for example the role %s", ErrInvalid, role.ID, a, RoleTokenManager)
		}
	case ObjectNamespace, ObjectCollection, ObjectUnit, ObjectProfileFolder, ObjectProfile:
		if a, ok := actionOutside(role, FamilyData); ok {
			return fmt.Errorf("%w: role %q holds %s, which only a grant on the installation can give",
				ErrInvalid, role.ID, a)
		}
	default:
		return fmt.Errorf("%w: object kind %q takes no grant", ErrInvalid, kind)
	}

	return nil
}

// checkSubjectNamespace refuses a grant to a principal of a namespace on an
// object that is not that namespace or inside it (ErrInvalid). The store
// checks it again in the transaction of the grant.
func (s *Service) checkSubjectNamespace(ctx context.Context, subject Subject, obj identity.Object) error {
	if subject.Kind != SubjectPrincipal {
		return nil
	}

	p, err := s.directory.GetPrincipal(ctx, subject.ID)
	if err != nil {
		return fmt.Errorf("grant subject %s: %w", subject.String(), err)
	}

	if p.Namespace != "" && p.Namespace != obj.Namespace() {
		return fmt.Errorf("%w: %s is a principal of the namespace %q, and can only hold grants inside it",
			ErrInvalid, subject.String(), p.Namespace.String())
	}

	return nil
}

// checkPrincipalObject refuses a grant on obj, a principal, unless the
// principal is a service principal of the installation. It returns
// principal.ErrNotFound when the principal does not exist.
func (s *Service) checkPrincipalObject(ctx context.Context, obj identity.Object) error {
	p, err := s.directory.GetPrincipal(ctx, obj.PrincipalID())
	if err != nil {
		return fmt.Errorf("grant on %q: %w", obj.String(), err)
	}

	if p.Kind != principal.KindService {
		return fmt.Errorf("%w: principal %q is a %s principal; only a service principal takes a grant",
			ErrInvalid, p.ID, p.Kind)
	}

	if p.Namespace != "" {
		return fmt.Errorf("%w: principal %q belongs to the namespace %q; a grant on it is not available yet",
			ErrInvalid, p.ID, p.Namespace.String())
	}

	return nil
}

// checkDelegationGranter refuses a role with a delegation action unless
// granter holds server:manage-access on the installation. A delegation
// action lets its holder act as a service principal, with every grant that
// the principal has, so only a principal that manages every grant can give
// it.
func (s *Service) checkDelegationGranter(ctx context.Context, granter identity.Principal, role Role) error {
	if !delegationAction(role) {
		return nil
	}

	err := s.allowed(ctx, granter, identity.ActionServerManageAccess, identity.ServerObject())
	if errors.Is(err, identity.ErrDenied) {
		return fmt.Errorf("%w: role %q holds a principal action, which needs %s on the installation",
			ErrEscalation, role.ID, identity.ActionServerManageAccess)
	}

	return err
}

// delegationAction reports whether role holds an action of the delegation
// family, for example principal:manage-tokens.
func delegationAction(role Role) bool {
	return slices.ContainsFunc(role.Actions, isDelegationAction)
}

// servicePrincipalsOfGroup returns the sorted IDs of the service
// principals that are members of the group groupID. It returns
// principal.ErrNotFound when the group does not exist.
func (s *Service) servicePrincipalsOfGroup(ctx context.Context, groupID string) ([]string, error) {
	var out []string

	after := ""

	for {
		members, _, err := s.directory.ListMembers(
			ctx,
			groupID,
			principal.Query{After: after, Low: "", High: "", Limit: principal.MaxLimit, InstallationOnly: false},
		)
		if err != nil {
			return nil, fmt.Errorf("list members of group %q: %w", groupID, err)
		}

		for i := range members {
			if members[i].Principal.Kind == principal.KindService {
				out = append(out, members[i].Principal.ID)
			}
		}

		if len(members) < principal.MaxLimit {
			break
		}

		after = members[len(members)-1].Principal.Subject
	}

	slices.Sort(out)

	return out, nil
}

// installationTokenHolders returns the sorted holders of
// principal:manage-tokens on the installation: the subjects of the bootstrap
// admin tokens and of the current grants on the installation with a role
// that holds the action.
func (s *Service) installationTokenHolders(ctx context.Context) ([]string, error) {
	roles, err := s.authz.rolesWith(ctx, identity.ActionPrincipalManageTokens)
	if err != nil {
		return nil, err
	}

	want := make(map[string]bool, len(roles))
	for _, r := range roles {
		want[r] = true
	}

	seen := make(map[string]bool, len(s.bootstrap))
	for _, b := range s.bootstrap {
		seen[b] = true
	}

	afterSubject, afterRole := "", ""

	for {
		listed, _, err := s.store.ListGrantsOn(ctx, identity.ServerObject(), GrantQuery{
			AfterSubject: afterSubject, AfterRole: afterRole, Subject: "", Role: "", Limit: MaxLimit,
		})
		if err != nil {
			return nil, fmt.Errorf("list grants on %q: %w", identity.ServerObject().String(), err)
		}

		for i := range listed {
			if want[listed[i].Grant.Role] {
				seen[listed[i].Grant.Subject.String()] = true
			}
		}

		if len(listed) < MaxLimit {
			break
		}

		last := listed[len(listed)-1].Grant
		afterSubject, afterRole = last.Subject.String(), last.Role
	}

	return slices.Sorted(maps.Keys(seen)), nil
}

// directTokenHolders returns the subjects of the current grants on the
// service principal with the ID id. Every grant on a service principal holds
// principal:manage-tokens, so every subject is a holder.
func (s *Service) directTokenHolders(ctx context.Context, id string) ([]string, error) {
	obj := identity.PrincipalObject(id)
	var out []string

	afterSubject, afterRole := "", ""

	for {
		listed, _, err := s.store.ListGrantsOn(ctx, obj, GrantQuery{
			AfterSubject: afterSubject, AfterRole: afterRole, Subject: "", Role: "", Limit: MaxLimit,
		})
		if err != nil {
			return nil, fmt.Errorf("list grants on %q: %w", obj.String(), err)
		}

		for i := range listed {
			out = append(out, listed[i].Grant.Subject.String())
		}

		if len(listed) < MaxLimit {
			break
		}

		last := listed[len(listed)-1].Grant
		afterSubject, afterRole = last.Subject.String(), last.Role
	}

	return out, nil
}

// checkNamespaceTokenGranter refuses a role with
// namespace:manage-principal-tokens unless granter holds every data action
// on the namespace of obj, or server:manage-access on the installation. A
// grant on the installation needs server:manage-access. The action reaches
// the tokens of the principals of one namespace, so only a principal with
// the whole data access of that namespace can give it.
func (s *Service) checkNamespaceTokenGranter(
	ctx context.Context, granter identity.Principal, obj identity.Object, role Role,
) error {
	if !role.Has(identity.ActionNamespaceManagePrincipalTokens) {
		return nil
	}

	if obj.IsServer() || obj.Namespace() == "" {
		err := s.allowed(ctx, granter, identity.ActionServerManageAccess, identity.ServerObject())
		if errors.Is(err, identity.ErrDenied) {
			return fmt.Errorf("%w: role %q holds %s, which needs %s on the installation",
				ErrEscalation, role.ID, identity.ActionNamespaceManagePrincipalTokens,
				identity.ActionServerManageAccess)
		}

		return err
	}

	if err := s.allowed(ctx, granter, identity.ActionServerManageAccess, identity.ServerObject()); err == nil {
		return nil
	} else if !errors.Is(err, identity.ErrDenied) {
		return err
	}

	held, err := s.authz.heldActions(ctx, granter, identity.NamespaceObject(obj.Namespace()))
	if err != nil {
		return err
	}

	for _, a := range familyActions(FamilyData) {
		if !held.has(a) {
			return fmt.Errorf("%w: role %q holds %s, which needs every data action on namespace %q or %s "+
				"on the installation",
				ErrEscalation, role.ID, identity.ActionNamespaceManagePrincipalTokens, obj.Namespace().String(),
				identity.ActionServerManageAccess)
		}
	}

	return nil
}

// withSelfGrant returns e with the change "selfGrant" when subject is granter
// or a group with granter as a current member. It returns e as it is for any
// other subject.
func (s *Service) withSelfGrant(
	ctx context.Context, e audit.Entry, granter identity.Principal, subject Subject,
) (audit.Entry, error) {
	own, err := s.authz.subjectsOf(ctx, granter)
	if err != nil {
		return e, fmt.Errorf("read the subjects of the granter: %w", err)
	}

	if !slices.Contains(own, subject) {
		return e, nil
	}

	return withChange(e, selfGrantKey, "true"), nil
}

// selfGrantKey is the key of the audit change that marks a self-grant.
const selfGrantKey = "selfGrant"

// withChange returns e with one more change that has no old value.
func withChange(e audit.Entry, key, value string) audit.Entry {
	e.Changes = append(slices.Clone(e.Changes), audit.Change{
		Key: key, Old: nil, New: value, Layer: "", TakesEffect: "",
	})

	return e
}

// withRoleChange returns e with the actions that the update of the role current
// to next gives and takes away, and with the mark of a self-grant when caller
// holds the role and the update gives an action.
func (s *Service) withRoleChange(
	ctx context.Context, e audit.Entry, caller identity.Principal, current, next Role,
) (audit.Entry, error) {
	added, removed := removedActions(next, current).Actions, removedActions(current, next).Actions

	if len(removed) > 0 {
		e = withChange(e, "actionsRemoved", joinActions(removed))
	}

	if len(added) == 0 {
		return e, nil
	}

	e = withChange(e, "actionsAdded", joinActions(added))

	own, err := s.authz.subjectsOf(ctx, caller)
	if err != nil || len(own) == 0 {
		return e, err
	}

	for chunk := range slices.Chunk(own, MaxLimit) {
		grants, err := s.store.GrantsOfSubjects(ctx, chunk)
		if err != nil {
			return e, fmt.Errorf("read the grants of the caller: %w", err)
		}

		if slices.ContainsFunc(grants, func(g Grant) bool { return g.Role == next.ID }) {
			return withChange(e, selfGrantKey, "true"), nil
		}
	}

	return e, nil
}

// joinActions returns actions as one line.
func joinActions(actions []identity.Action) string {
	names := make([]string, 0, len(actions))
	for _, a := range actions {
		names = append(names, string(a))
	}

	return strings.Join(names, ", ")
}

// withTokenManagers returns e with the change "tokenManagers" when subject
// is a service principal: the sorted holders of principal:manage-tokens on
// it. When subject is a group, it returns e with one change "tokenManagers"
// that lists each service principal member and its holders, as lines sorted
// by principal ID, one line per principal in the form
// "<principal ID>: <holder>, <holder>". It returns e as it is for any other
// subject.
func (s *Service) withTokenManagers(ctx context.Context, e audit.Entry, subject Subject) (audit.Entry, error) {
	switch subject.Kind {
	case SubjectPrincipal:
		p, err := s.directory.GetPrincipal(ctx, subject.ID)
		if err != nil {
			return e, fmt.Errorf("grant subject %s: %w", subject.String(), err)
		}

		if p.Kind != principal.KindService {
			return e, nil
		}

		holders, err := s.TokenManagers(ctx, p.ID)
		if err != nil {
			return e, err
		}

		e.Changes = append(slices.Clone(e.Changes), audit.Change{
			Key: "tokenManagers", Old: nil, New: strings.Join(holders, ", "), Layer: "", TakesEffect: "",
		})

		return e, nil
	case SubjectGroup:
		return s.groupTokenManagers(ctx, e, subject)
	default:
		return e, nil
	}
}

// groupTokenManagers returns e with one change "tokenManagers" that lists
// each service principal member of subject and its holders, as lines sorted
// by principal ID, one line per principal in the form
// "<principal ID>: <holder>, <holder>". It returns e as it is when the
// group has no service principal members.
func (s *Service) groupTokenManagers(
	ctx context.Context, e audit.Entry, subject Subject,
) (audit.Entry, error) {
	ids, err := s.servicePrincipalsOfGroup(ctx, subject.ID)
	if err != nil {
		return e, fmt.Errorf("grant subject %s: %w", subject.String(), err)
	}

	if len(ids) == 0 {
		return e, nil
	}

	installation, err := s.installationTokenHolders(ctx)
	if err != nil {
		return e, err
	}

	base := slices.Clone(e.Changes)
	lines := make([]string, 0, len(ids))

	for _, id := range ids {
		holders, err := s.tokenHoldersOf(ctx, installation, id)
		if err != nil {
			return e, err
		}

		lines = append(lines, id+": "+strings.Join(holders, ", "))
	}

	base = append(base, audit.Change{
		Key: "tokenManagers", Old: nil, New: strings.Join(lines, "\n"), Layer: "", TakesEffect: "",
	})
	e.Changes = base

	return e, nil
}

// tokenHoldersOf returns the sorted union of installation and the direct
// holders of principal:manage-tokens on the service principal with the ID
// id.
func (s *Service) tokenHoldersOf(ctx context.Context, installation []string, id string) ([]string, error) {
	direct, err := s.directTokenHolders(ctx, id)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool, len(installation)+len(direct))
	for _, h := range installation {
		seen[h] = true
	}

	for _, h := range direct {
		seen[h] = true
	}

	return slices.Sorted(maps.Keys(seen)), nil
}

// fenceOf returns the fence of the namespace of obj, or the zero fence for
// the installation. It returns namespace.ErrNotFound when the namespace
// does not exist.
func (s *Service) fenceOf(ctx context.Context, obj identity.Object) (namespace.Fence, error) {
	if obj.Namespace() == "" {
		return namespace.Fence{Namespace: "", FailoverVersion: 0}, nil
	}

	ns, err := s.namespaces.GetNamespace(ctx, obj.Namespace())
	if err != nil {
		return namespace.Fence{}, err
	}

	return ns.Fence(), nil
}

// checkEscalation refuses a role with an action that granter does not hold
// on obj, a role with a delegation action when granter does not hold
// server:manage-access on the installation, and a role with
// namespace:manage-principal-tokens when granter holds neither every data
// action on the namespace of obj nor server:manage-access. A grant, a
// revoke, a change of who holds a grant and a change of a role all run it.
//
// One stored action opens one exception: a holder of
// installation:grant-gate-breaker gives and takes away the break-glass
// actions of a gate in error without holding them. An administrator then does
// not have the pass all the time, and can still take it away. The exception
// covers these actions only, so each other action of the role needs its own.
func (s *Service) checkEscalation(
	ctx context.Context,
	granter identity.Principal,
	obj identity.Object,
	role Role,
) error {
	if granter.Admin {
		return nil
	}

	if err := s.checkDelegationGranter(ctx, granter, role); err != nil {
		return err
	}

	if err := s.checkNamespaceTokenGranter(ctx, granter, obj, role); err != nil {
		return err
	}

	held, err := s.authz.heldActions(ctx, granter, obj)
	if err != nil {
		return err
	}

	var missing []HeldAction

	for _, a := range role.Actions {
		if !held.has(a) {
			missing = append(missing, HeldAction{Action: a, Object: obj})
		}
	}

	missing, err = s.withoutGrantableBreakGate(ctx, granter, missing)
	if err != nil {
		return err
	}

	if len(missing) == 0 {
		return nil
	}

	slices.SortFunc(missing, func(a, b HeldAction) int {
		if c := strings.Compare(string(a.Action), string(b.Action)); c != 0 {
			return c
		}

		return strings.Compare(a.Object.String(), b.Object.String())
	})

	return &escalationError{
		text: fmt.Sprintf("%s: %s does not hold %s on %q",
			ErrEscalation, granter.Subject, missing[0].Action, obj.String()),
		missing: missing,
	}
}

// withoutGrantableBreakGate returns missing without the break-glass actions of
// a gate in error when granter holds installation:grant-gate-breaker on the
// installation. It returns missing as it is for any other granter. When the
// read of the grants fails, it returns an error and missing as it is, so a
// caller that reads only the actions refuses too.
func (s *Service) withoutGrantableBreakGate(
	ctx context.Context, granter identity.Principal, missing []HeldAction,
) ([]HeldAction, error) {
	grantable := breakGateActions()
	isGrantable := func(h HeldAction) bool { return slices.Contains(grantable, h.Action) }

	if !slices.ContainsFunc(missing, isGrantable) {
		return missing, nil
	}

	err := s.authz.Authorize(ctx, granter, identity.ActionInstallationGrantGateBreaker, identity.ServerObject())
	if errors.Is(err, identity.ErrDenied) {
		return missing, nil
	}

	if err != nil {
		return missing, fmt.Errorf("check who can give the break-glass of a gate in error: %w", err)
	}

	return slices.DeleteFunc(missing, isGrantable), nil
}

// escalationError reports a role with actions that the granter does not hold
// on the object. It wraps ErrEscalation, and it carries the missing actions
// for the audit entry. Its text names the first action, as before.
type escalationError struct {
	text    string
	missing []HeldAction
}

// Error implements error.
func (e *escalationError) Error() string {
	return e.text
}

// Unwrap lets errors.Is match ErrEscalation.
func (e *escalationError) Unwrap() error {
	return ErrEscalation
}

// MissingActions returns the actions of the role that the granter does not
// hold, with the object of each, sorted.
func (e *escalationError) MissingActions() []HeldAction {
	return slices.Clone(e.missing)
}

// checkPrincipalReach refuses a grant of a role with a delegation action on
// a service principal when the reach of the principal does not fit inside
// the reach of granter. A holder of such a grant acts as the principal,
// with every grant that it has now or gets later, so the grant must not
// give more than the granter holds.
//
// It reads the reaches before the write, not in the transaction of the
// write: the reach reads the grants, the roles, the callers and the
// principals of the whole installation, and the transaction of a write
// holds its own connection and its own reads.
//
// It returns nil when granter is an administrator, when obj is not a
// service principal, and when the role holds no delegation action. A
// missing port, a granter with no principal record and a failed read refuse
// the grant. The refusal names the principal, and no cause.
//
// Defense in depth: callers run this before the write transaction, and
// grantCheck runs the same cover check inside the write transaction.
func (s *Service) checkPrincipalReach(
	ctx context.Context, granter identity.Principal, obj identity.Object, role Role,
) error {
	_, err := s.checkedPrincipalReach(ctx, granter, obj, role, TargetReachOf)

	return err
}

type targetReachReader func(context.Context, ReachConfig, string) (Reach, error)

func (s *Service) checkedPrincipalReach(
	ctx context.Context, granter identity.Principal, obj identity.Object, role Role,
	readTarget targetReachReader,
) (reachCheck, error) {
	var empty reachCheck

	if granter.Admin {
		return empty, nil
	}

	kind, ok := KindOf(obj)
	if !ok || kind != ObjectPrincipal || !delegationAction(role) {
		return empty, nil
	}

	principalID := obj.PrincipalID()

	check, err := s.missingReachActions(ctx, granter, principalID, readTarget)

	if refusal := refuseReach(ctx, principalID, check, err); refusal != nil {
		return empty, refusal
	}

	return check, nil
}

// refuseReach turns the result of the reach compare into the answer of
// checkPrincipalReach. It refuses when the compare failed, when the granter
// lacks an action, and when the compare gave no cover proof.
func refuseReach(ctx context.Context, principalID string, check reachCheck, err error) error {
	if err != nil {
		return principalReachRefusal(ctx, check.holder, principalID, check.missing, err)
	}

	if len(check.missing) > 0 {
		refusal := principalReachRefusal(ctx, check.holder, principalID, check.missing, nil)
		refusal.text += check.target.DisabledText(ctx, check.holder, check.missing)

		// The text names no principal that the caller cannot read, and the hint
		// follows the same rule.
		readable, err := check.holder.Has(
			ctx, identity.ActionServerReadPrincipals, identity.PrincipalObject(principalID),
		)
		if err != nil || !readable {
			return refusal
		}

		return WithBreakGlassHint(ctx, refusal, check.holder, check.target, check.missing)
	}

	// Defense in depth: the missing actions above are empty only when the
	// compare approved the reach. This check stays so that a new caller
	// cannot skip the proof.
	if err := requireCoverProof(check.proof); err != nil {
		return principalReachRefusal(ctx, check.holder, principalID, check.missing, err)
	}

	return nil
}

// reachCheck is the result of the reach compare of a grant: the reach of the
// granter, the reach of the principal, the cover proof, and the actions that
// the granter lacks.
type reachCheck struct {
	holder  Reach
	target  Reach
	proof   *coverProof
	missing []HeldAction
}

// missingReachActions returns the reach of granter, the cover proof, and the
// actions of the reach of the service principal principalID that it does not
// hold. A missing port and a granter with no principal record answer an
// error: the caller then refuses the grant.
func (s *Service) missingReachActions(
	ctx context.Context, granter identity.Principal, principalID string, readTarget targetReachReader,
) (reachCheck, error) {
	if err := s.reachReady(); err != nil {
		return reachCheck{}, err
	}

	p, err := s.directory.GetPrincipalBySubject(ctx, granter.Subject)
	if err != nil {
		return reachCheck{}, fmt.Errorf("read the principal of the caller %q: %w", granter.Subject, err)
	}

	holder, err := ReachOf(ctx, s.reach, p.ID)
	if err != nil {
		return reachCheck{}, fmt.Errorf("read the reach of the caller: %w", err)
	}

	target, err := readTarget(ctx, s.reach, principalID)
	if err != nil {
		return reachCheck{holder: holder, target: target, proof: nil, missing: nil},
			fmt.Errorf("read the reach of principal %q: %w", principalID, err)
	}

	proof, missing, err := newCoverProof(ctx, holder, target)
	if err != nil {
		return reachCheck{holder: holder, target: target, proof: nil, missing: nil}, err
	}

	return reachCheck{holder: holder, target: target, proof: proof, missing: missing}, nil
}

// reachReady returns an error when the reach config does not hold the ports
// that the reach compare reads. The caller then refuses the grant: the
// compare never skips.
func (s *Service) reachReady() error {
	if s.reach.Grants == nil || s.reach.Roles == nil || s.reach.Callers == nil || s.reach.Principals == nil {
		return fmt.Errorf("%w: the reach needs the grants, the roles, the callers and the principals",
			ErrMissingDependency)
	}

	return nil
}

// principalReachRefusal returns the refusal of a grant on the service
// principal principalID whose reach is not inside the reach of the granter,
// and of a grant whose reaches the server cannot compare. Its text names
// the principal only when holder reads the principals of the installation,
// so the refusal never names an object that the caller cannot read. The
// text never holds cause, which may hold driver detail. missing holds the
// actions of the reach of the principal that the granter does not hold, for
// the audit entry.
func principalReachRefusal(
	ctx context.Context, holder Reach, principalID string, missing []HeldAction, cause error,
) *principalReachError {
	text := "the reach of an object that you cannot read is not inside the reach of the caller"

	readable, err := holder.Has(ctx, identity.ActionServerReadPrincipals, identity.PrincipalObject(principalID))
	if err == nil && readable {
		text = fmt.Sprintf("the reach of principal %q is not inside the reach of the caller", principalID)
	}

	return &principalReachError{text: text, missing: slices.Clone(missing), cause: cause}
}

// principalReachError reports a grant that the reach compare refused. It
// wraps ErrEscalation and the cause, which may hold driver detail. Its text
// names the principal and not the cause.
type principalReachError struct {
	text    string
	missing []HeldAction
	cause   error
}

// Error implements error.
func (r *principalReachError) Error() string {
	return ErrEscalation.Error() + ": " + r.text
}

// MissingActions returns the actions of the reach of the principal that the
// granter does not hold, with the object of each, sorted.
func (r *principalReachError) MissingActions() []HeldAction {
	return slices.Clone(r.missing)
}

// Unwrap lets errors.Is match ErrEscalation and the cause.
func (r *principalReachError) Unwrap() []error {
	if r.cause == nil {
		return []error{ErrEscalation}
	}

	return []error{ErrEscalation, r.cause}
}

// RefusalText returns the text of the refusal in err that explains which
// reach the caller does not cover, or the text of ErrEscalation when err holds
// no such refusal. The text never holds the cause of err or a text that wraps
// the refusal, so an API can send it.
func RefusalText(err error) string {
	if refusal, ok := errors.AsType[*principalReachError](err); ok {
		return refusal.Error()
	}

	return ErrEscalation.Error()
}

// checkSubject returns principal.ErrNotFound when the subject does not
// exist, and ErrInvalid for an unknown subject kind. It returns ErrInvalid,
// wrapped with principal.ErrReservedSubject, for a principal record with the
// subject of the namespace service principal, and an *OutOfPurposeError for
// a grant of role to a housekeeping principal out of its purpose.
func (s *Service) checkSubject(ctx context.Context, subject Subject, role Role) error {
	switch subject.Kind {
	case SubjectPrincipal:
		p, err := s.directory.GetPrincipal(ctx, subject.ID)
		if err != nil {
			return fmt.Errorf("grant subject %s: %w", subject.String(), err)
		}

		// Defense in depth: the principal API refuses this subject, so no
		// record should have it, and the Authorizer ignores every stored
		// grant of it. This check stays so that a record from a restore or a
		// row of another version never takes a grant, and no role, also not
		// one with unit:run-plan, goes to the namespace service principal.
		if identity.IsNamespaceServiceSubject(p.Subject) {
			return fmt.Errorf("%w: %s is the namespace service principal, which takes no grant: %w",
				ErrInvalid, subject.String(), principal.ErrReservedSubject)
		}

		// Defense in depth: the authorizer honors no grant of a housekeeping
		// principal out of its purpose. This check stays so that such a grant
		// is never stored, and an access review never lists one.
		if err := refuseHousekeepingRole(p, role); err != nil {
			return err
		}
	case SubjectGroup:
		if _, err := s.directory.GetGroup(ctx, subject.ID); err != nil {
			return fmt.Errorf("grant subject %s: %w", subject.String(), err)
		}
	default:
		return fmt.Errorf("%w: subject kind %q", ErrInvalid, subject.Kind)
	}

	return nil
}

// existingObject resolves the stable ID of a unit or a collection, checks
// that a profile is live, and returns ErrNotFound when the object does not
// exist: a grant can only name an object that exists. Any other object is
// returned as it is.
func (s *Service) existingObject(ctx context.Context, obj identity.Object) (identity.Object, error) {
	if obj.IsCollection() {
		return s.existingCollection(ctx, obj)
	}

	if obj.IsProfile() {
		return s.existingProfile(ctx, obj)
	}

	return s.existingUnit(ctx, obj)
}

// existingProfile returns obj when it names a live profile, and ErrNotFound
// otherwise. Without a profile port no profile is live, so every grant on
// one answers ErrNotFound. A profile folder needs no such check: it is a
// name in the namespace, and it lives while the namespace exists.
func (s *Service) existingProfile(ctx context.Context, obj identity.Object) (identity.Object, error) {
	_, found, err := profileFolderOf(ctx, obj, s.authz.profiles)
	if err != nil {
		return obj, err
	}

	if !found {
		return obj, fmt.Errorf("%w: profile %q does not exist", ErrNotFound, obj.String())
	}

	return obj, nil
}

// existingCollection resolves the stable ID of a collection. Without a
// collection port no collection is found, so every grant on one answers
// ErrNotFound.
func (s *Service) existingCollection(ctx context.Context, obj identity.Object) (identity.Object, error) {
	if s.authz.collections == nil {
		return obj, fmt.Errorf("%w: %w: collection %q does not exist", ErrNotFound, ErrCollectionMissing, obj.String())
	}

	id, found, err := s.authz.collections.CollectionID(ctx, obj)
	if err != nil {
		return obj, fmt.Errorf("read collection %q: %w", obj.String(), err)
	}

	if !found {
		return obj, fmt.Errorf("%w: %w: collection %q does not exist", ErrNotFound, ErrCollectionMissing, obj.String())
	}

	return obj.WithCollectionID(id), nil
}

// existingUnit returns obj with its stable ID when obj is a unit, and
// ErrNotFound when no such unit exists: a grant names a unit that exists, so
// that it follows the unit and not the name. Any other object returns as
// it is.
func (s *Service) existingUnit(ctx context.Context, obj identity.Object) (identity.Object, error) {
	if !obj.IsUnit() {
		return obj, nil
	}

	withID, err := s.authz.withUnitID(ctx, obj)
	if err != nil {
		return obj, err
	}

	if withID.UnitID() == "" {
		return obj, fmt.Errorf("%w: %w: unit %q does not exist", ErrNotFound, ErrUnitMissing, obj.String())
	}

	return withID, nil
}

// sameTarget reports whether a and b are the same object for a grant: the
// same stable ID for units, the same wire form for any other object.
func sameTarget(a, b identity.Object) bool {
	if a.IsCollection() || b.IsCollection() {
		return a.IsCollection() && b.IsCollection() && a.CollectionID() != "" && a.CollectionID() == b.CollectionID()
	}

	if a.IsUnit() || b.IsUnit() {
		return a.IsUnit() && b.IsUnit() && a.UnitID() != "" && a.UnitID() == b.UnitID()
	}

	return a.String() == b.String()
}

// checkGrantHeld refuses when caller does not hold every action that g
// gives on its object: the rule of a revoke, and of a change of who holds g.
// A grant whose holder is a principal of the source builtin needs the
// manage-access action of its object instead, never each action of its role:
// the roles of the housekeeping principals are in no other built-in role, so
// a site administrator holds none of their actions. A holder of another
// source keeps the rule of every action.
func (s *Service) checkGrantHeld(ctx context.Context, caller identity.Principal, g Grant) error {
	source, err := s.grantHolderSource(ctx, g)
	if err != nil {
		return err
	}

	if source == principal.SourceBuiltin {
		kind, ok := KindOf(g.Object)
		if !ok {
			return fmt.Errorf("%w: object %q takes no grant", ErrInvalid, g.Object.String())
		}

		// On the guard path of DisablePrincipal and EnablePrincipal
		// (CheckPrincipalGrants), this check is the only authorization after
		// the route: no other check follows it, so a change that makes it
		// pass for a caller without manage-access lets that caller disable or
		// enable a built-in principal. On the revoke path it is a defense in
		// depth: revokeCheck authorizes this action again in the transaction
		// of the write, and the route of the revoke authorizes it before the
		// call. This check does not rely on them, so that a new caller of the
		// service cannot end the grant of a built-in principal without it.
		return s.authz.Authorize(ctx, caller, manageAccessAction(kind), g.Object)
	}

	role, err := s.GetRole(ctx, g.Role)
	if errors.Is(err, ErrNotFound) {
		// A deleted custom role gives nothing, so nothing is taken away.
		return nil
	}

	if err != nil {
		return err
	}

	return s.checkEscalation(ctx, caller, g.Object, role)
}

// grantHolderSource returns the source of the holder of g. A group has no
// source of a principal. It reads the holder in the transaction of a write
// when the Service runs in one, so the check reads no connection other than
// its own. An unknown holder kind, an unknown principal and a failed read
// return an error: the check denies.
func (s *Service) grantHolderSource(ctx context.Context, g Grant) (principal.Source, error) {
	switch g.Subject.Kind {
	case SubjectGroup:
		return "", nil
	case SubjectPrincipal:
	default:
		return "", fmt.Errorf("%w: grant holder kind %q", ErrInvalid, g.Subject.Kind)
	}

	reader := s.holder
	if reader == nil {
		reader = s.directory
	}

	p, err := reader.GetPrincipal(ctx, g.Subject.ID)
	if err != nil {
		return "", fmt.Errorf("read grant holder %s: %w", g.Subject.String(), err)
	}

	return p.Source, nil
}

// checkPlacement refuses a role with an action outside the data family
// while a current grant gives it on a namespace, a collection or a unit,
// and a role with an action outside the delegation family while a current
// grant gives it on a principal: such a grant would then give those actions
// on an object that must not take them.
func (s *Service) checkPlacement(ctx context.Context, r Role) error {
	if _, ok := actionOutside(r, FamilyData); ok {
		below, err := s.store.RoleGrantedBelowInstallation(ctx, r.ID)
		if err != nil {
			return fmt.Errorf("read grants of role %q: %w", r.ID, err)
		}

		if below {
			return fmt.Errorf("%w: role %q is granted below the installation, so it can hold data actions only",
				ErrInUse, r.ID)
		}
	}

	if _, ok := actionOutside(r, FamilyDelegation); ok || len(r.Actions) == 0 {
		onPrincipal, err := s.store.RoleGrantedOnPrincipal(ctx, r.ID)
		if err != nil {
			return fmt.Errorf("read grants of role %q: %w", r.ID, err)
		}

		if onPrincipal {
			return fmt.Errorf("%w: role %q is granted on a principal, so it can hold principal actions only",
				ErrInUse, r.ID)
		}
	}

	return nil
}

// removedActions returns r with each action of before that r does not
// hold, and no other action.
func removedActions(before, r Role) Role {
	removed := r
	removed.Actions = slices.DeleteFunc(slices.Clone(before.Actions), func(a identity.Action) bool {
		return slices.Contains(r.Actions, a)
	})

	return removed
}

// actionOutside returns the first action of r that is not in the family f,
// and false when every action of r is in f.
func actionOutside(r Role, f Family) (identity.Action, bool) {
	for _, a := range r.Actions {
		if family, _ := FamilyOf(a); family != f {
			return a, true
		}
	}

	return "", false
}

// checkSubjectGrants checks each current grant of subject with
// checkGrantHeld.
func (s *Service) checkSubjectGrants(ctx context.Context, caller identity.Principal, subject Subject) error {
	if caller.Admin {
		return nil
	}

	grants, err := s.store.GrantsOf(ctx, subject)
	if err != nil {
		return fmt.Errorf("read grants of %s: %w", subject.String(), err)
	}

	// Defense in depth: the sweep ends an expired grant; a check of what a
	// subject holds drops one that has ended.
	grants = liveGrants(grants, s.Now())

	for i := range grants {
		if err := s.checkGrantHeld(ctx, caller, grants[i]); err != nil {
			return err
		}
	}

	return nil
}

// currentListedUnits puts the current name of each unit in the grants of
// listed.
func (s *Service) currentListedUnits(ctx context.Context, listed []ListedGrant) error {
	grants := make([]Grant, 0, len(listed))
	for i := range listed {
		grants = append(grants, listed[i].Grant)
	}

	if _, err := s.authz.currentUnits(ctx, grants); err != nil {
		return err
	}

	for i := range listed {
		listed[i].Grant.Object = grants[i].Object
	}

	return nil
}
