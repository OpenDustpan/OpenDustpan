package principal

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Tokens reports the holders of principal:manage-tokens on a service
// principal, for the audit entry of a membership add. access.Service meets
// it.
type Tokens interface {
	// TokenManagers returns the current holders of principal:manage-tokens
	// on the service principal with the ID id, sorted and each once.
	TokenManagers(ctx context.Context, id string) ([]string, error)
}

// GroupReach checks a membership add against the reach of the service
// principals that the grants of the group reach. A membership gives the
// grants of the group, and a grant on a service principal with a delegation
// action lets its holder act as that principal, with every grant that it
// has now or gets later, so the reach of each such principal must fit
// inside the reach of the caller. It also checks a change of the trust of a
// group against the reach of the group. access.Service meets it.
type GroupReach interface {
	// CheckGroupReach returns an error that wraps identity.ErrDenied when
	// the reach of caller does not hold every action that the current
	// grants of the group groupID reach, and when it cannot read what it
	// needs.
	CheckGroupReach(ctx context.Context, caller identity.Principal, groupID string) error
	// GroupReachCheck returns the MemberCheck that a member add to the group
	// groupID, by caller, runs in its write: the check of CheckGroupReach,
	// with the reads of the transaction.
	GroupReachCheck(ctx context.Context, caller identity.Principal, groupID string) MemberCheck
	// GroupTrustCheck returns the check that a change of the trust of the
	// group groupID, by caller, runs in its write transaction: caller still
	// holds server:manage-sign-in on the installation, and the reach of
	// caller covers the reach of the group. The check refuses with an error
	// that wraps identity.ErrDenied or access.ErrEscalation, also when it
	// cannot read what it needs.
	GroupTrustCheck(ctx context.Context, caller identity.Principal, groupID string) MemberCheck
	// GroupOpenCheck returns the check that a change by caller that opens the
	// closed group groupID to the identity provider runs in its write
	// transaction: the reach of caller covers the reach of the group, and for
	// a protected group caller also holds server:manage-sign-in on the
	// installation. The check refuses as the check of GroupTrustCheck does.
	GroupOpenCheck(ctx context.Context, caller identity.Principal, groupID string) MemberCheck
	// GroupTrustEndCheck returns the check of a change that ends the trust of
	// the group groupID. It has the rules of GroupTrustCheck, but a disabled
	// principal gives the group nothing: the change takes a right away.
	GroupTrustEndCheck(ctx context.Context, caller identity.Principal, groupID string) MemberCheck
}

// Config holds the dependencies of a Service.
type Config struct {
	Store Store
	// Guard checks that the caller of a membership change, a delete or an enable holds
	// what the grants of the principal or the group give. It is required.
	// An installation that keeps no grants passes AdminOnlyGuard, which
	// allows only an administrator.
	Guard Guard
	// GroupReach checks a membership add against the reach of the service
	// principals that the grants of the group reach. Nil allows an
	// administrator only, like AdminOnlyGuard, because the Service cannot
	// compare the reaches without the port. An installation that keeps
	// grants passes the access service.
	GroupReach GroupReach
	// Namespaces reads the fence of the namespace of a principal of a
	// namespace. Nil means the Service keeps no principal of a namespace.
	Namespaces Namespaces
	// Tokens reports the token managers of a service principal for the
	// audit entry of a membership add. Nil means the Service writes no
	// such change.
	Tokens Tokens
	// TempAdmins tells the temporary administrators among the principals,
	// so a sign-in through an identity provider cannot name one. Nil means
	// the Service keeps no temporary administrator.
	TempAdmins TempAdmins
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
	// NewID returns a new opaque ID with the prefix it takes. Nil means
	// random IDs.
	NewID func(prefix string) string
}

// TempAdmins tells the temporary administrators among the principals.
type TempAdmins interface {
	// IsTempAdmin reports whether a temporary administrator record, that
	// works or that ended, names the principal id.
	IsTempAdmin(ctx context.Context, id string) (bool, error)
}

// Service implements the principal and group use cases.
//
// Each change takes the audit entry of the caller: who acted, from where,
// through which channel, and the action. The Service sets the time from its
// own clock, the scope, the kind change, the outcome success and the record,
// and the store appends the entry in the transaction of the change.
type Service struct {
	store             Store
	guard             Guard
	groupReach        GroupReach
	namespaces        Namespaces
	tempAdmins        TempAdmins
	tokens            Tokens
	installationReach InstallationReach
	testPeriod        breakGlassTestPeriod
	trust             groupTrustGuards
	now               func() time.Time
	newID             func(prefix string) string
}

// NewService returns a Service. Store and Guard are required.
func NewService(cfg Config) (*Service, error) {
	if cfg.Store == nil {
		return nil, fmt.Errorf("%w: principal store", ErrMissingDependency)
	}

	if cfg.Guard == nil {
		return nil, fmt.Errorf("%w: principal guard", ErrMissingDependency)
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
		store:             cfg.Store,
		guard:             cfg.Guard,
		groupReach:        cfg.GroupReach,
		namespaces:        cfg.Namespaces,
		tempAdmins:        cfg.TempAdmins,
		tokens:            cfg.Tokens,
		installationReach: nil,
		testPeriod:        nil,
		trust:             groupTrustGuards{reach: nil, fresh: freshstep.Guard{}},
		now:               now,
		newID:             newID,
	}, nil
}

// WithInstallationReach returns a copy of s that reads the installation reach
// setting through reach. A nil reach reads the default, true. The copy shares
// every other dependency with s.
func (s *Service) WithInstallationReach(reach InstallationReach) *Service {
	out := *s
	out.installationReach = reach

	return &out
}

// Now returns the time of the Service clock, in UTC to the millisecond:
// the time a change and its audit entry carry.
func (s *Service) Now() time.Time {
	return s.now().UTC().Truncate(time.Millisecond)
}

// Input names the fields of a new principal. An empty display name
// takes the subject.
type Input struct {
	Subject     string
	DisplayName string
	Kind        Kind
}

// CreatePrincipal validates and stores a new principal, with the entry e.
// It refuses the kind agent: the model connect request makes that record,
// with its sponsors.
func (s *Service) CreatePrincipal(ctx context.Context, e audit.Entry, in Input) (Principal, error) {
	if err := identity.RefuseJobChange(e.JobID); err != nil {
		return Principal{}, err
	}

	// Defense in depth: the HTTP create route of the principals refuses the
	// kind agent too, and a later model connect request makes the agent
	// record with its sponsors. This check stays so that a caller that skips
	// the route cannot make an agent without its sponsors through this
	// method.
	if in.Kind == KindAgent {
		return Principal{}, s.refuse(ctx, e, "principals", "the kind agent comes from the model connect request",
			fmt.Errorf(
				"%w: the kind %q comes from the model connect request, with its sponsors",
				ErrInvalid, in.Kind,
			))
	}

	displayName := in.DisplayName
	if displayName == "" {
		displayName = in.Subject
	}

	at := s.Now()
	p := Principal{
		CreatedAt:   at,
		UpdatedAt:   at,
		DisabledAt:  time.Time{},
		ID:          s.newID(principalIDPrefix),
		Subject:     in.Subject,
		DisplayName: displayName,
		Kind:        in.Kind,
		Source:      SourceLocal,
		Namespace:   "", GroupCount: 0, BreakGlass: false, name: "",
	}

	// Validate refuses the reserved subject dusty, the sign-in methods of an
	// agent and a source other than local. It is a pure function with no
	// store, so this service writes the denied entry for it.
	if err := p.Validate(); err != nil {
		return Principal{}, s.refuse(ctx, e, "principals", "the principal record is not valid", err)
	}

	if err := s.store.CreatePrincipal(ctx, p, change(e, at, Ref(p.ID))); err != nil {
		return Principal{}, fmt.Errorf("create principal %q: %w", in.Subject, err)
	}

	return p, nil
}

// GetPrincipal returns the principal with the ID id.
func (s *Service) GetPrincipal(ctx context.Context, id string) (Principal, error) {
	p, err := s.store.GetPrincipal(ctx, id)
	if err != nil {
		return Principal{}, fmt.Errorf("get principal %q: %w", id, err)
	}

	return p, nil
}

// GetAgentRecord returns the agent record of the principal principalID with
// its sponsors, or ErrNotFound when the principal has no agent record. A
// read takes no audit entry.
func (s *Service) GetAgentRecord(ctx context.Context, principalID string) (AgentRecord, []AgentSponsor, error) {
	record, sponsors, err := s.store.GetAgentRecord(ctx, principalID)
	if err != nil {
		return AgentRecord{}, nil, fmt.Errorf("get agent record %q: %w", principalID, err)
	}

	return record, sponsors, nil
}

// ListPrincipals returns one page of the principals, ordered by subject.
// The prefix matches the start of the subject, exactly. A kind that is not
// empty keeps the principals of that kind. A source that is not empty keeps
// the principals of that source. An unknown kind or source returns
// ErrInvalid. The setting that decides whether a grant on the installation
// reaches the namespaces limits the list for every reader: with the setting
// false, the list holds the principals of the installation only. A reader
// that may be the bootstrap administrator uses ListPrincipalsAs.
func (s *Service) ListPrincipals(
	ctx context.Context, req PageRequest, kind Kind, source Source,
) (Page[Principal], error) {
	pq, err := listQuery(req, kind, source)
	if err != nil {
		return Page[Principal]{}, err
	}

	if limitErr := s.limitToInstallation(ctx, &pq.q); limitErr != nil {
		return Page[Principal]{}, limitErr
	}

	return s.listPage(ctx, pq)
}

// ListPrincipalsAs returns the page of ListPrincipals for the caller. The
// setting that limits the reach of a grant on the installation does not limit
// the bootstrap administrator token, so the list of an administrator holds the
// principals of the namespaces with each value of the setting. Any other
// caller gets the list that ListPrincipals returns.
func (s *Service) ListPrincipalsAs(
	ctx context.Context, caller identity.Principal, req PageRequest, kind Kind, source Source,
) (Page[Principal], error) {
	pq, err := listQuery(req, kind, source)
	if err != nil {
		return Page[Principal]{}, err
	}

	// Defense in depth: the handler gives the caller that the authenticator
	// made. This check stays so that no other caller than the bootstrap
	// administrator gets the unlimited list, whatever the route does.
	if !caller.Admin {
		if limitErr := s.limitToInstallation(ctx, &pq.q); limitErr != nil {
			return Page[Principal]{}, limitErr
		}
	}

	return s.listPage(ctx, pq)
}

// pageQuery is the checked query of one page of principals.
type pageQuery struct {
	q      Query
	kind   Kind
	source Source
	limit  int
}

// listQuery checks the kind and the source and builds the query of a page.
func listQuery(req PageRequest, kind Kind, source Source) (pageQuery, error) {
	if kind != "" {
		parsed, err := ParseKind(string(kind))
		if err != nil {
			return pageQuery{}, err
		}

		kind = parsed
	}

	if source != "" {
		parsed, err := ParseSource(string(source))
		if err != nil {
			return pageQuery{}, err
		}

		source = parsed
	}

	q, limit, err := req.query(exactKey)
	if err != nil {
		return pageQuery{}, err
	}

	return pageQuery{q: q, kind: kind, source: source, limit: limit}, nil
}

// ListBreakGlassAccounts returns each live break-glass person of the
// installation, ordered by subject. A deleted account is not listed. An account of a
// namespace is not listed: the list, the rotate route and the working count
// read the same set. The read pages all persons of the installation, MaxLimit
// rows in each page, and keeps the break-glass accounts in Go. Its cost grows
// with the number of persons, not with the number of break-glass accounts.
func (s *Service) ListBreakGlassAccounts(ctx context.Context) ([]Principal, error) {
	var accounts []Principal

	req := PageRequest{Prefix: "", Cursor: "", Limit: MaxLimit}
	for {
		page, err := s.ListPrincipals(ctx, req, KindPerson, "")
		if err != nil {
			return nil, err
		}

		for i := range page.Items {
			if p := &page.Items[i]; p.BreakGlass && p.Namespace == "" {
				accounts = append(accounts, *p)
			}
		}

		if page.NextCursor == "" {
			return accounts, nil
		}

		req.Cursor = page.NextCursor
	}
}

// CountWorkingBreakGlass returns the number of working break-glass accounts
// at the time at. It returns ErrBreakGlassUnavailable when the store cannot
// count.
func (s *Service) CountWorkingBreakGlass(ctx context.Context, at time.Time) (int64, error) {
	counter, ok := s.store.(WorkingBreakGlassCounter)
	// Defense in depth: NewService accepts any Store, and the built-in
	// stores implement the count. This check stays so that a store without
	// the count cannot reach a nil call and fails closed. It does not rely on
	// the HTTP handler, on the wiring of the server or on the store adapters:
	// each of them may change without this check.
	if !ok {
		return 0, fmt.Errorf("%w: the principal store does not count break-glass accounts", ErrBreakGlassUnavailable)
	}

	n, err := counter.CountWorkingBreakGlass(ctx, at)
	if err != nil {
		return 0, fmt.Errorf("count working break-glass accounts: %w", err)
	}

	return n, nil
}

// Change names the fields of a principal that a change sets. A nil field
// keeps its value.
type Change struct {
	DisplayName *string
}

// UpdatePrincipal applies c to the principal with the ID id, with the entry
// e, and returns the stored principal. A principal of a namespace is refused
// when a grant on the installation does not reach namespaces. The setting does
// not limit the bootstrap administrator token.
func (s *Service) UpdatePrincipal(
	ctx context.Context, e audit.Entry, caller identity.Principal, id string, c Change,
) (Principal, error) {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return Principal{}, err
	}

	p, err := s.store.GetPrincipal(ctx, id)
	if err != nil {
		return Principal{}, fmt.Errorf("update principal %q: %w", id, err)
	}

	// Defense in depth: the HTTP handler of the principal routes refuses a
	// principal of a namespace with the setting false too; this check stays so
	// that a caller that skips the handler cannot change the principal through
	// this method. It fails closed when the read of the setting fails.
	if p.Namespace != "" && !caller.Admin {
		reaches, reachErr := s.grantsReachNamespaces(ctx)
		if reachErr != nil || !reaches {
			return Principal{}, fmt.Errorf("update principal %q: %w", id, identity.ErrDenied)
		}
	}

	return s.applyStoredPrincipalChange(ctx, e, id, c)
}

// DeletePrincipal ends the principal with the ID id and its memberships,
// with the entry e. The store revokes its grants in the same transaction, so
// the Guard checks that caller holds every action that they give. A principal
// of the source builtin is ErrReservedSubject: the server makes it and keeps
// it. It returns ErrNoWorkingBreakGlass when the principal is the last enabled
// break-glass account. The delete of a principal of a namespace goes to the
// audit log of the namespace, with its fence.
func (s *Service) DeletePrincipal(ctx context.Context, e audit.Entry, caller identity.Principal, id string) error {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return err
	}

	p, err := s.loadGuardedPrincipal(ctx, caller, id, "delete principal")
	if err != nil {
		return err
	}

	if err = refuseNamespaceServiceSubject(p.Subject); err != nil {
		return fmt.Errorf("delete principal %q: %w", id, err)
	}

	if err = refuseBuiltinPrincipal(p); err != nil {
		return fmt.Errorf("delete principal %q: %w", id, err)
	}

	// Defense in depth: the HTTP handler sends a break-glass target to
	// DeleteBreakGlass, and the store refuses a plain delete of a break-glass
	// row. This check stays so that a new caller cannot delete one without
	// its notice. It does not rely on those layers.
	if p.BreakGlass {
		return fmt.Errorf("delete principal %q: %w", id, ErrBreakGlassNeedsNotice)
	}

	if p.Namespace == "" {
		err = s.store.DeletePrincipal(ctx, id, change(e, s.Now(), Ref(id)))
	} else {
		err = s.endNamespacePrincipal(ctx, e, p)
	}

	if err != nil {
		return fmt.Errorf("delete principal %q: %w", id, err)
	}

	return nil
}

// EnablePrincipal enables the principal with the ID id again after an
// inactivity disable, with the entry e. The enable restores the use of its
// grants, so the Guard checks that caller holds every action that they give.
func (s *Service) EnablePrincipal(
	ctx context.Context, e audit.Entry, caller identity.Principal, id string,
) error {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return err
	}

	if _, err := s.loadGuardedPrincipal(ctx, caller, id, "enable principal"); err != nil {
		return err
	}

	if err := s.refuseServiceRecord(ctx, id); err != nil {
		return fmt.Errorf("enable principal %q: %w", id, err)
	}

	if err := s.store.EnablePrincipal(ctx, id, change(e, s.Now(), Ref(id))); err != nil {
		return fmt.Errorf("enable principal %q: %w", id, err)
	}

	return nil
}

// DisablePrincipal disables the principal with the ID id, with the entry e. It
// only narrows access: the grants of the principal stay and it cannot use
// them until EnablePrincipal clears the disable. The Guard still checks that
// caller holds every action that the grants of the principal give, so that a
// caller cannot lock out a principal with more rights than their own. The
// check is a read and the write works in maintenance mode, as a revocation
// does. It returns ErrNotFound when no such principal exists, ErrDisabled
// when it is disabled, and ErrNoWorkingBreakGlass when it is the last enabled
// break-glass account: the store refuses that in the same transaction as the
// write.
func (s *Service) DisablePrincipal(
	ctx context.Context, e audit.Entry, caller identity.Principal, id string,
) error {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return err
	}

	p, err := s.loadGuardedPrincipal(ctx, caller, id, "disable principal")
	if err != nil {
		return err
	}
	// Defense in depth: neither the HTTP dispatch nor the store guard
	// authorizes this service to disable a break-glass account directly.
	if p.BreakGlass {
		return ErrBreakGlassNeedsNotice
	}

	if err := s.refuseServiceRecord(ctx, id); err != nil {
		return fmt.Errorf("disable principal %q: %w", id, err)
	}

	if err := s.store.DisablePrincipal(ctx, id, change(e, s.Now(), Ref(id))); err != nil {
		return fmt.Errorf("disable principal %q: %w", id, err)
	}

	return nil
}

// GroupInput names the fields of a new group.
type GroupInput struct {
	Name        string
	Description string
}

// CreateGroup validates and stores a new group, with the entry e.
func (s *Service) CreateGroup(ctx context.Context, e audit.Entry, in GroupInput) (Group, error) {
	if err := identity.RefuseJobChange(e.JobID); err != nil {
		return Group{}, err
	}

	at := s.Now()
	g := Group{
		CreatedAt:                at,
		UpdatedAt:                at,
		ID:                       s.newID(groupIDPrefix),
		Name:                     in.Name,
		Description:              in.Description,
		Source:                   SourceLocal,
		MemberCount:              0,
		ClosedToIdentityProvider: false,
	}

	if err := g.Validate(); err != nil {
		return Group{}, err
	}

	if err := s.store.CreateGroup(ctx, g, change(e, at, GroupRef(g.ID))); err != nil {
		return Group{}, fmt.Errorf("create group %q: %w", in.Name, err)
	}

	return g, nil
}

// GetGroup returns the group with the ID id.
func (s *Service) GetGroup(ctx context.Context, id string) (Group, error) {
	g, err := s.store.GetGroup(ctx, id)
	if err != nil {
		return Group{}, fmt.Errorf("get group %q: %w", id, err)
	}

	return g, nil
}

// ListGroups returns one page of the groups, ordered by name. The prefix
// matches the start of the name, without regard to case.
func (s *Service) ListGroups(ctx context.Context, req PageRequest) (Page[Group], error) {
	q, limit, err := req.query(strings.ToLower)
	if err != nil {
		return Page[Group]{}, err
	}

	rows, total, err := s.store.ListGroups(ctx, q)
	if err != nil {
		return Page[Group]{}, fmt.Errorf("list groups: %w", err)
	}

	return pageOf(rows, total, limit, groupKey), nil
}

// GroupUpdate names the fields of a group that a change sets. A nil field
// keeps its value. A change that sets ClosedToIdentityProvider to its
// current value is not an error.
type GroupUpdate struct {
	Name        *string
	Description *string
	// ClosedToIdentityProvider sets the switch of the group: true closes
	// the group to the identity provider.
	ClosedToIdentityProvider *bool
}

// UpdateGroup applies c to the group with the ID id, with the entry e, and
// returns the stored group. A change of the switch ClosedToIdentityProvider
// records the new value in the reason of the entry. A change of the name or
// the description keeps its entry. A change that opens a closed group needs a
// fresh authentication and the check of GroupReach.GroupOpenCheck.
//
// A rename moves the members of the group from its old name to its new
// name, so an access limit that names either name can lift for them: the
// Guard checks the rename. A change of another field names the group as it
// is, so it keeps the grants check.
func (s *Service) UpdateGroup(
	ctx context.Context, e audit.Entry, caller identity.Principal, id string, c GroupUpdate,
) (Group, error) {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return Group{}, err
	}

	g, err := s.store.GetGroup(ctx, id)
	if err != nil {
		return Group{}, fmt.Errorf("update group %q: %w", id, err)
	}

	old, entry := g.Name, change(e, s.Now(), GroupRef(id))

	// The switch is the only stop for the identity provider in a group that is
	// trusted, or while full sync is on. So a caller that opens the group
	// needs what a caller that adds its members needs.
	var openCheck MemberCheck

	if c.opens(g) {
		if openCheck, err = s.openCheck(ctx, caller, id); err != nil {
			return Group{}, fmt.Errorf("update group %q: %w", id, err)
		}
	}

	entry.Reason = c.apply(&g, entry.Reason)
	g.UpdatedAt = entry.At

	if err := g.Validate(); err != nil {
		return Group{}, err
	}

	if g.Name != old {
		if err := s.checkGroup(ctx, caller, id, g.Name, GroupChangeRename); err != nil {
			return Group{}, fmt.Errorf("update group %q: %w", id, err)
		}
	}

	if err := s.store.UpdateGroup(ctx, g, entry, openCheck); err != nil {
		return Group{}, fmt.Errorf("update group %q: %w", id, err)
	}

	return g, nil
}

// opens reports whether c opens the closed group g to the identity provider.
func (c GroupUpdate) opens(g Group) bool {
	return g.ClosedToIdentityProvider && c.ClosedToIdentityProvider != nil && !*c.ClosedToIdentityProvider
}

// apply sets the fields of c in g. It returns the reason of the audit entry:
// the new value of the switch when c changes it, and reason when it does not.
func (c GroupUpdate) apply(g *Group, reason string) string {
	if c.Name != nil {
		g.Name = *c.Name
	}

	if c.Description != nil {
		g.Description = *c.Description
	}

	if c.ClosedToIdentityProvider == nil || *c.ClosedToIdentityProvider == g.ClosedToIdentityProvider {
		return reason
	}

	g.ClosedToIdentityProvider = *c.ClosedToIdentityProvider
	if g.ClosedToIdentityProvider {
		return identityProviderMembersOff
	}

	return identityProviderMembersOn
}

// The reasons of the audit entry of a change of the switch that closes a
// group to the identity provider: the identity provider may add members only
// while the group is open.
const (
	identityProviderMembersOn  = "the identity provider may add members: on"
	identityProviderMembersOff = "the identity provider may add members: off"
)

// DeleteGroup ends the group with the ID id and its memberships, with the
// entry e. The store revokes its grants in the same transaction, so the
// Guard checks that caller holds every action that they give.
func (s *Service) DeleteGroup(ctx context.Context, e audit.Entry, caller identity.Principal, id string) error {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return err
	}

	if err := s.checkGroup(ctx, caller, id, "", GroupChangeDelete); err != nil {
		return fmt.Errorf("delete group %q: %w", id, err)
	}

	if err := s.store.DeleteGroup(ctx, id, change(e, s.Now(), GroupRef(id))); err != nil {
		return fmt.Errorf("delete group %q: %w", id, err)
	}

	return nil
}

// AddMember puts the principal principalID in the group groupID, with the
// entry e. A membership gives the grants of the group, so it is a grant by
// proxy: the Guard checks that caller holds every action that they give,
// and GroupReach checks that the reach of caller holds the reach of every
// service principal that they reach.
//
// The audit entry of a membership add of a service principal names, in the
// change "tokenManagers", every holder of principal:manage-tokens on that
// principal: each of them can act as the principal, with the grants of the
// group too. The entry of a person or a workload names none.
//
// When the grants of the group let its members act as service principals,
// the entry names them in the change "actsAs", one per line, as the access
// review names them: "principal:<id>" for one service principal, the name
// of a namespace for each service principal of that namespace, and
// "@server" for every service principal. The store
// reads them in the transaction of the write, so a grant or a revoke that
// commits first is in the list.
func (s *Service) AddMember(
	ctx context.Context, e audit.Entry, caller identity.Principal, groupID, principalID string,
) (Membership, error) {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return Membership{}, err
	}

	if err := s.checkGroup(ctx, caller, groupID, "", GroupChangeAddMember); err != nil {
		return Membership{}, fmt.Errorf("add principal %q to group %q: %w", principalID, groupID, err)
	}

	// Defense in depth: the Guard checks the actions that the grants of the
	// group give, in the transaction of the write, and the reach of the
	// service principals that they reach is checked here, before the write.
	if err := s.checkGroupReach(ctx, caller, groupID); err != nil {
		return Membership{}, fmt.Errorf("add principal %q to group %q: %w", principalID, groupID, err)
	}

	member, memberErr := s.member(ctx, principalID)
	if memberErr != nil {
		return Membership{}, fmt.Errorf("add principal %q to group %q: %w", principalID, groupID, memberErr)
	}

	if err := s.refuseMember(ctx, e, groupID, principalID, member); err != nil {
		return Membership{}, err
	}

	kind := member.Kind

	m := Membership{
		AddedAt: s.Now(), SuspendedAt: time.Time{}, GroupID: groupID, PrincipalID: principalID,
		Source: MembershipSourceLocal, SourceID: "", State: MembershipStateActive, Pinned: false,
	}

	if err := m.Validate(); err != nil {
		return Membership{}, fmt.Errorf("add principal %q to group %q: %w", principalID, groupID, err)
	}

	entry := change(e, m.AddedAt, MemberRef(groupID, principalID))
	entry.Changes = append(entry.Changes,
		audit.Change{Key: "source", Old: nil, New: string(m.Source), Layer: "", TakesEffect: ""},
		audit.Change{Key: "sourceID", Old: nil, New: m.SourceID, Layer: "", TakesEffect: ""},
		audit.Change{Key: "state", Old: nil, New: string(m.State), Layer: "", TakesEffect: ""},
		audit.Change{Key: "pinned", Old: nil, New: strconv.FormatBool(m.Pinned), Layer: "", TakesEffect: ""},
	)

	if kind == KindService && s.tokens != nil {
		holders, err := s.tokens.TokenManagers(ctx, principalID)
		if err != nil {
			return Membership{}, fmt.Errorf("add principal %q to group %q: %w", principalID, groupID, err)
		}

		entry.Changes = append(entry.Changes, audit.Change{
			Key: "tokenManagers", Old: nil, New: strings.Join(holders, ", "), Layer: "", TakesEffect: "",
		})
	}

	check := s.groupReachCheckForMemberAdd(ctx, caller, groupID)
	if err := s.storeMember(ctx, e, m, entry, check); err != nil {
		return Membership{}, err
	}

	return m, nil
}

// RemoveMember ends the membership of the principal principalID in the
// group groupID, with the entry e. It takes the grants of the group away, so
// the Guard checks that caller holds every action that they give.
func (s *Service) RemoveMember(
	ctx context.Context, e audit.Entry, caller identity.Principal, groupID, principalID string,
) error {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return err
	}

	if err := s.checkGroup(ctx, caller, groupID, "", GroupChangeRemoveMember); err != nil {
		return fmt.Errorf("remove principal %q from group %q: %w", principalID, groupID, err)
	}

	err := s.store.RemoveMember(ctx, groupID, principalID, change(e, s.Now(), MemberRef(groupID, principalID)))
	if err != nil {
		return fmt.Errorf("remove principal %q from group %q: %w", principalID, groupID, err)
	}

	return nil
}

// ListMembers returns one page of the members of the group groupID, ordered
// by subject. The prefix matches the start of the subject, exactly.
func (s *Service) ListMembers(ctx context.Context, groupID string, req PageRequest) (Page[Member], error) {
	q, limit, err := req.query(exactKey)
	if err != nil {
		return Page[Member]{}, err
	}

	rows, total, err := s.store.ListMembers(ctx, groupID, q)
	if err != nil {
		return Page[Member]{}, fmt.Errorf("list members of group %q: %w", groupID, err)
	}

	return pageOf(rows, total, limit, func(m Member) string { return m.Principal.Subject }), nil
}

// ListGroupsOf returns one page of the groups of the principal principalID,
// ordered by name. The prefix matches the start of the name, without regard
// to case.
func (s *Service) ListGroupsOf(ctx context.Context, principalID string, req PageRequest) (Page[Group], error) {
	q, limit, err := req.query(strings.ToLower)
	if err != nil {
		return Page[Group]{}, err
	}

	rows, total, err := s.store.ListGroupsOf(ctx, principalID, q)
	if err != nil {
		return Page[Group]{}, fmt.Errorf("list groups of principal %q: %w", principalID, err)
	}

	return pageOf(rows, total, limit, groupKey), nil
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

// exactKey is the sort key of a subject: the subject itself.
func exactKey(s string) string { return s }

// groupKey is the sort key of a group: its name in lower case.
func groupKey(g Group) string { return strings.ToLower(g.Name) }

// SignInInput names the person of a sign-in through an identity provider.
// Subject is the subject of the principal: "<provider>:<sub>". Names are
// the display name candidates in order of preference; the first one that
// is a valid display name wins, and the subject wins when none is. Create
// allows a new principal when no principal has the subject.
type SignInInput struct {
	Subject string
	// Source is the source of a principal that the sign-in makes:
	// for example SourceOIDC or SourceOAuth. An empty or unknown source
	// gets ErrInvalid when the sign-in makes a principal. A sign-in that
	// finds a principal does not read it.
	Source Source
	Names  []string
	Create bool
}

// SignInPrincipal returns the principal of a sign-in through an identity
// provider: the principal with the subject in.Subject. When none exists
// and in.Create is true, it makes a person with the source in.Source, no
// grant and no group, with the entry e, and created is true.
//
// It returns ErrNotFound when no principal has the subject and in.Create
// is false, ErrDisabled for a disabled principal, ErrNotSignInTarget for a
// principal that is not a person, a principal of a namespace, a
// break-glass account or a temporary administrator, ErrTempAdminRead when
// the read of the temporary administrators fails, and ErrInvalid or
// ErrReservedSubject for a subject that is not valid. With ErrNotSignInTarget
// and ErrDisabled it returns the stored principal too, so that the caller can
// name it in the audit entry of the refusal.
//
// It runs no classification rule. The sign-in service therefore never sets
// in.Create: it makes the person with NewSignInPerson and stores it in the
// transaction that runs the rules.
func (s *Service) SignInPrincipal(ctx context.Context, e audit.Entry, in SignInInput) (Principal, bool, error) {
	// Defense in depth: Validate refuses the subject too, but only for a
	// principal that this call makes. This check runs before the read, so
	// a provider that composes "dev:admin" never reaches the dev person
	// that already exists.
	if IsDevSubject(in.Subject) {
		return Principal{}, false, fmt.Errorf(
			"%w: %q starts with %q, which only the dev sign-in of opendustpan dev uses",
			ErrReservedSubject,
			in.Subject,
			DevSubjectPrefix,
		)
	}

	// Defense in depth: Validate refuses the subject too, but only for a
	// principal that this call makes. This check runs before the read, so a
	// provider that composes a subject with the local prefix never reaches
	// the person of a local user. The provider configuration refuses the
	// provider ID of the local users too, and this check does not rely on it.
	if IsLocalSubject(in.Subject) {
		return Principal{}, false, errLocalSubject(in.Subject)
	}

	// Defense in depth: Validate refuses the subject of the namespace service
	// principal too, but only for a principal that this call makes. This
	// check runs before the read, so a record of another version never signs
	// in.
	if err := refuseNamespaceServiceSubject(in.Subject); err != nil {
		return Principal{}, false, err
	}

	// Defense in depth: Validate and the store refuse the prefix of the service
	// principals of a namespace too, but only for a principal that this call
	// makes. This check runs before the read, so a provider with the ID
	// namespace-principal never reaches such a principal.
	if err := refuseNamespaceSubject(in.Subject); err != nil {
		return Principal{}, false, err
	}

	// Defense in depth: validation and the store check new records only.
	// Refuse the reserved subject before a lookup can return an existing row.
	// A provider puts its ID and a colon before each subject, so a provider
	// with the ID housekeeping composes a subject with this prefix.
	if err := refuseHousekeepingSubject(in.Subject); err != nil {
		return Principal{}, false, err
	}
	if in.Source == SourceBuiltin {
		return Principal{}, false, fmt.Errorf("%w: a sign-in cannot use the source builtin", ErrReservedSubject)
	}

	return s.signIn(ctx, e, in, Principal.Validate)
}

// NewLocalPerson returns the person of a new local user userID, with a new ID
// and the subject LocalSubjectPrefix and userID. An empty display name takes
// the subject. It stores nothing: localuser.Store.CreateUser stores the
// person and the local user in one transaction, so that a refused local user
// leaves no person. It returns ErrInvalid for a value that is not valid.
func (s *Service) NewLocalPerson(userID, displayName string) (Principal, error) {
	subject := LocalSubjectPrefix + userID
	if displayName == "" {
		displayName = subject
	}

	at := s.Now()
	p := Principal{
		CreatedAt:   at,
		UpdatedAt:   at,
		DisabledAt:  time.Time{},
		ID:          s.newID(principalIDPrefix),
		Subject:     subject,
		DisplayName: displayName,
		Kind:        KindPerson,
		Source:      SourceLocal,
		Namespace:   "", GroupCount: 0, BreakGlass: false, name: "",
	}

	if err := p.ValidateLocalPerson(userID); err != nil {
		return Principal{}, err
	}

	return p, nil
}

// SignInDevAdministrator returns the person DevAdminSubject for the dev
// sign-in of opendustpan dev, and makes it when none exists: a local person
// with no grant and no group. It takes no subject, so it cannot make any
// other principal. It is the only path that makes a principal with a subject
// that starts with DevSubjectPrefix. It returns the errors of
// SignInPrincipal, and created is true when it made the person.
func (s *Service) SignInDevAdministrator(
	ctx context.Context, e audit.Entry, displayName string,
) (Principal, bool, error) {
	if err := identity.RefuseJobChange(e.JobID); err != nil {
		return Principal{}, false, err
	}

	in := SignInInput{Subject: DevAdminSubject, Source: SourceLocal, Names: []string{displayName}, Create: true}

	return s.signIn(ctx, e, in, Principal.validateDevAdministrator)
}

// SeedDemoPerson returns the person DemoSubject for the demo seed of
// opendustpan dev, and makes it when none exists: a local person with no
// grant and no group. It takes no subject, so it cannot make any other
// principal. created is true when it made the person.
func (s *Service) SeedDemoPerson(ctx context.Context, e audit.Entry, displayName string) (Principal, bool, error) {
	in := SignInInput{Subject: DemoSubject, Source: SourceLocal, Names: []string{displayName}, Create: true}

	return s.signIn(ctx, e, in, Principal.validateDemoPerson)
}

// signIn is SignInPrincipal. validate checks the principal that it makes.
func (s *Service) signIn(
	ctx context.Context, e audit.Entry, in SignInInput, validate func(Principal) error,
) (Principal, bool, error) {
	p, err := s.store.GetPrincipalBySubject(ctx, in.Subject)

	switch {
	case err == nil:
		return p, false, s.signInTarget(ctx, p)
	case !errors.Is(err, ErrNotFound):
		return Principal{}, false, fmt.Errorf("get principal %q: %w", in.Subject, err)
	case !in.Create:
		return Principal{}, false, fmt.Errorf("principal %q: %w", in.Subject, ErrNotFound)
	}

	p = s.signInPerson(in)

	if validErr := validate(p); validErr != nil {
		return Principal{}, false, validErr
	}

	err = s.store.CreatePrincipal(ctx, p, change(e, p.CreatedAt, Ref(p.ID)))
	if errors.Is(err, ErrAlreadyExists) {
		// A parallel first sign-in of the same person made it.
		return s.existingSignIn(ctx, in.Subject)
	}

	if err != nil {
		return Principal{}, false, fmt.Errorf("create principal %q: %w", in.Subject, err)
	}

	return p, true, nil
}

// refuseMember refuses a member that cannot hold a membership of its own: a
// housekeeping principal and a principal of the kind agent. It writes the
// denied entry of each refusal.
func (s *Service) refuseMember(
	ctx context.Context, e audit.Entry, groupID, principalID string, member Principal,
) error {
	// Defense in depth: the HTTP handler refuses a housekeeping principal,
	// and the store refuses it again in the transaction of the write. This
	// check stays so that a caller that skips the route cannot give a
	// housekeeping principal the grants of a group: it holds only the grants
	// of its purpose. The check uses the ID of the request too, so that a
	// principal that the read does not find is refused on its ID.
	if err := RefuseHousekeepingMember(principalID, member.Subject); err != nil {
		return s.refuse(ctx, e, MemberRef(groupID, principalID), housekeepingMemberCause,
			fmt.Errorf("add principal %q to group %q: %w", principalID, groupID, err))
	}

	// Defense in depth: the grant service refuses the kind agent too, and
	// the audit log never names an agent membership. This check stays so
	// that a caller that skips the route cannot give an agent the grants of
	// a group: an agent acts for a person and holds no membership of its
	// own. The service holds the store, so it writes the denied entry of
	// this refusal with AppendServer.
	if member.Kind == KindAgent {
		return s.refuse(ctx, e, MemberRef(groupID, principalID), "the kind agent holds no membership",
			fmt.Errorf(
				"add principal %q to group %q: %w: the kind %q holds no membership; the agent acts for a person",
				principalID, groupID, ErrInvalid, member.Kind,
			))
	}

	return nil
}

// storeMember writes the membership m with the entry of the change. When the
// store refuses a housekeeping principal in its transaction, it wrote
// nothing, so storeMember writes the denied entry with the entry e.
func (s *Service) storeMember(
	ctx context.Context, e audit.Entry, m Membership, entry audit.Entry, check MemberCheck,
) error {
	groupID, principalID := m.GroupID, m.PrincipalID

	err := s.store.AddMember(ctx, m, entry, check, actsAsChange(groupID))
	if errors.Is(err, ErrHousekeepingMember) {
		return s.refuse(ctx, e, MemberRef(groupID, principalID), housekeepingMemberCause,
			fmt.Errorf("add principal %q to group %q: %w", principalID, groupID, err))
	}

	if errors.Is(err, ErrAlreadyExists) {
		return fmt.Errorf("add principal %q to group %q: %w: the principal is a member of the group, "+
			"or it left the group in this millisecond. If it is not a member, try again", principalID, groupID, err)
	}

	if err != nil {
		return fmt.Errorf("add principal %q to group %q: %w", principalID, groupID, err)
	}

	return nil
}

// housekeepingMemberCause is the cause of the denied entry of a membership
// of a housekeeping principal.
const housekeepingMemberCause = "a housekeeping principal holds no membership"

// member returns the principal with the ID principalID, for the add of a
// member, and the zero Principal when no such principal exists: the store
// refuses the membership then. It refuses a principal that cannot be a
// member of a group: a principal of a namespace, and a record with a
// reserved subject.
func (s *Service) member(ctx context.Context, principalID string) (Principal, error) {
	p, err := s.store.GetPrincipal(ctx, principalID)
	if errors.Is(err, ErrNotFound) {
		var none Principal

		return none, nil
	}

	if err != nil {
		return Principal{}, err
	}

	if refuseErr := refuseNamespaceServiceSubject(p.Subject); refuseErr != nil {
		return Principal{}, refuseErr
	}

	if p.Namespace != "" {
		return Principal{}, fmt.Errorf("%w: a principal of a namespace cannot be a member of a group, "+
			"because a group belongs to the whole installation", ErrInvalid)
	}

	return p, nil
}

// refuseServiceRecord returns ErrReservedSubject when the principal with the
// ID id exists and has a reserved subject. No record
// should have it, so no API changes one that a restore or a row of another
// version put in the store. An unknown principal returns nil: the store
// reports it.
func (s *Service) refuseServiceRecord(ctx context.Context, id string) error {
	p, err := s.store.GetPrincipal(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("get principal %q: %w", id, err)
	}

	return refuseNamespaceServiceSubject(p.Subject)
}

// checkGroup asks the Guard whether caller may make the change of the group
// groupID. newName is the name that the group takes in a rename, and "" for
// another change.
func (s *Service) checkGroup(
	ctx context.Context, caller identity.Principal, groupID, newName string, change GroupChange,
) error {
	// Defense in depth: NewService refuses a missing Guard. This check stays so
	// that a Service built any other way allows only an administrator.
	if s.guard == nil {
		return AdminOnlyGuard{}.CheckGroupGrants(ctx, caller, groupID, newName, change)
	}

	return s.guard.CheckGroupGrants(ctx, caller, groupID, newName, change)
}

// checkPrincipal asks the Guard whether caller may revoke the grants of the
// principal principalID.
func (s *Service) checkPrincipal(ctx context.Context, caller identity.Principal, principalID string) error {
	// Defense in depth: NewService refuses a missing Guard. This check stays so
	// that a Service built any other way allows only an administrator.
	if s.guard == nil {
		return AdminOnlyGuard{}.CheckPrincipalGrants(ctx, caller, principalID)
	}

	return s.guard.CheckPrincipalGrants(ctx, caller, principalID)
}

// checkGroupReach asks GroupReach whether the reach of caller holds the
// reach of every service principal that the grants of the group groupID
// reach.
//
// This check is a defense-in-depth layer. The store runs the MemberCheck of
// groupReachCheckForMemberAdd in the write transaction and does not rely on
// this check. This check does not rely on the store check either: each one
// stops a member add alone.
func (s *Service) checkGroupReach(ctx context.Context, caller identity.Principal, groupID string) error {
	// Defense in depth: NewService allows a missing GroupReach, for an
	// installation that keeps no grants. This check stays so that a Service
	// built any other way fails closed: without the port it allows only an
	// administrator, like AdminOnlyGuard.
	if s.groupReach == nil {
		if caller.Admin {
			return nil
		}

		return errMemberAddAdminOnly()
	}

	return s.groupReach.CheckGroupReach(ctx, caller, groupID)
}

// groupReachCheckForMemberAdd returns the MemberCheck that a member add to
// the group groupID, by caller, runs in its write. When the Service has no
// GroupReach port, it returns a check that allows an administrator only.
func (s *Service) groupReachCheckForMemberAdd(
	ctx context.Context,
	caller identity.Principal,
	groupID string,
) MemberCheck {
	if s.groupReach == nil {
		return func(_ context.Context, _ GroupReads) error {
			if caller.Admin {
				return nil
			}
			return errMemberAddAdminOnly()
		}
	}
	return s.groupReach.GroupReachCheck(ctx, caller, groupID)
}

// errMemberAddAdminOnly is the refusal of a member add by a caller that is not
// an administrator, when the Service has no GroupReach port.
func errMemberAddAdminOnly() error {
	return fmt.Errorf(
		"%w: only an administrator can add a member to a group on this server; "+
			"ask an administrator to send POST /api/server/groups/{id}/members",
		identity.ErrDenied,
	)
}

// existingSignIn returns the principal with the subject for a sign-in,
// after a create found it taken.
func (s *Service) existingSignIn(ctx context.Context, subject string) (Principal, bool, error) {
	p, err := s.store.GetPrincipalBySubject(ctx, subject)
	if err != nil {
		return Principal{}, false, fmt.Errorf("get principal %q: %w", subject, err)
	}

	return p, false, s.signInTarget(ctx, p)
}

// signInTarget returns why a sign-in through an identity provider cannot
// name p, or nil. A temporary administrator signs in only with its host
// token, never through an identity provider. A failed read of the records
// refuses the sign-in.
func (s *Service) signInTarget(ctx context.Context, p Principal) error {
	if err := signInKind(p); err != nil {
		return err
	}

	if s.tempAdmins == nil {
		return nil
	}

	temp, err := s.tempAdmins.IsTempAdmin(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrTempAdminRead, Ref(p.ID), err)
	}

	if temp {
		return fmt.Errorf("%w: %s is a temporary administrator", ErrNotSignInTarget, Ref(p.ID))
	}

	return nil
}

// signInKind returns why a sign-in through an identity provider cannot
// name p by its kind, its scope or its state, or nil.
func signInKind(p Principal) error {
	switch {
	case p.Kind != KindPerson || p.Namespace != "" || p.BreakGlass:
		return fmt.Errorf("%w: %s", ErrNotSignInTarget, Ref(p.ID))
	case !p.DisabledAt.IsZero():
		return fmt.Errorf("%w: %s", ErrDisabled, Ref(p.ID))
	default:
		return nil
	}
}

// signInDisplayName returns the first name of in.Names that is a valid,
// non-empty display name, or the subject.
func signInDisplayName(in SignInInput) string {
	for _, name := range in.Names {
		if name != "" && validateText("display name", name, maxDisplayNameLength) == nil {
			return name
		}
	}

	return in.Subject
}

// actsAsChange returns the audit of a membership add that the store runs in
// the transaction of the write: when the grants of the group groupID let
// its members act as service principals, the change "actsAs" names each,
// one per line, so the entry records what the new member can now act as.
func actsAsChange(groupID string) MemberAudit {
	return func(ctx context.Context, r GroupReads) ([]audit.Change, error) {
		ids, err := r.ActsAs(ctx, groupID)
		if err != nil {
			return nil, fmt.Errorf("read what the members of group %q act as: %w", groupID, err)
		}

		if len(ids) == 0 {
			return nil, nil
		}

		return []audit.Change{{Key: "actsAs", Old: nil, New: strings.Join(ids, "\n"), Layer: "", TakesEffect: ""}}, nil
	}
}

// limitToInstallation limits the query to the principals of the installation
// when the setting says that a grant on the installation does not reach the
// namespaces. A read of the setting that fails returns the error.
func (s *Service) limitToInstallation(ctx context.Context, q *Query) error {
	reaches, err := s.grantsReachNamespaces(ctx)
	if err != nil {
		return fmt.Errorf("list principals: %w", err)
	}

	if !reaches {
		q.InstallationOnly = true
	}

	return nil
}

// listPage reads the page of the query from the store.
func (s *Service) listPage(ctx context.Context, pq pageQuery) (Page[Principal], error) {
	rows, total, err := s.store.ListPrincipals(ctx, pq.q, pq.kind, pq.source)
	if err != nil {
		return Page[Principal]{}, fmt.Errorf("list principals: %w", err)
	}

	return pageOf(rows, total, pq.limit, func(p Principal) string { return p.Subject }), nil
}

// grantsReachNamespaces returns whether a grant on the installation reaches
// the actions inside a namespace. A nil port reads the default, true. A
// failed read returns the error.
func (s *Service) grantsReachNamespaces(ctx context.Context) (bool, error) {
	if s.installationReach == nil {
		return true, nil
	}

	return s.installationReach.GrantsReachNamespaces(ctx)
}

// applyStoredPrincipalChange applies c to the principal with the ID id, with
// the entry e, and returns the stored principal, without the reach check. The
// callers that are authorized on the namespace use it.
func (s *Service) applyStoredPrincipalChange(
	ctx context.Context, e audit.Entry, id string, c Change,
) (Principal, error) {
	p, err := s.store.GetPrincipal(ctx, id)
	if err != nil {
		return Principal{}, fmt.Errorf("update principal %q: %w", id, err)
	}

	if err := refuseNamespaceServiceSubject(p.Subject); err != nil {
		return Principal{}, fmt.Errorf("update principal %q: %w", id, err)
	}

	if c.DisplayName != nil {
		p.DisplayName = *c.DisplayName
		if p.DisplayName == "" {
			p.DisplayName = p.ListKey()
		}
	}

	p.UpdatedAt = s.Now()

	// The stored row goes through Validate again: a row that another version
	// or a restore wrote can hold an agent with another subject or a source
	// other than local. The check is a pure function with no store, so this
	// service writes the denied entry for it.
	if err := p.validateStored(); err != nil {
		return Principal{}, s.refuse(ctx, e, Ref(p.ID), "the principal record is not valid", err)
	}

	if err := s.storeUpdate(ctx, e, p); err != nil {
		return Principal{}, fmt.Errorf("update principal %q: %w", id, err)
	}

	return p, nil
}

// removeStoredPrincipal ends the principal with the ID id and its memberships,
// with the entry e, without the reach check. The callers that are authorized
// on the namespace use it.
func (s *Service) removeStoredPrincipal(
	ctx context.Context, e audit.Entry, caller identity.Principal, id string,
) error {
	if err := s.checkPrincipal(ctx, caller, id); err != nil {
		return fmt.Errorf("delete principal %q: %w", id, err)
	}

	p, err := s.store.GetPrincipal(ctx, id)
	if err != nil {
		return fmt.Errorf("delete principal %q: %w", id, err)
	}

	if err = refuseNamespaceServiceSubject(p.Subject); err != nil {
		return fmt.Errorf("delete principal %q: %w", id, err)
	}

	// Defense in depth: the namespace route does not call DeletePrincipal.
	// Refuse a changed row before the store checks its source again.
	if err = refuseBuiltinPrincipal(p); err != nil {
		return fmt.Errorf("delete principal %q: %w", id, err)
	}

	// Defense in depth: the HTTP handler sends a break-glass target to
	// DeleteBreakGlass, and the store refuses a plain delete of a break-glass
	// row. This check stays so that a new caller cannot delete one without
	// its notice. It does not rely on those layers.
	if p.BreakGlass {
		return fmt.Errorf("delete principal %q: %w", id, ErrBreakGlassNeedsNotice)
	}

	if p.Namespace == "" {
		err = s.store.DeletePrincipal(ctx, id, change(e, s.Now(), Ref(id)))
	} else {
		err = s.endNamespacePrincipal(ctx, e, p)
	}

	if err != nil {
		return fmt.Errorf("delete principal %q: %w", id, err)
	}

	return nil
}

// loadGuardedPrincipal checks the guard of caller for id, reads the principal
// and refuses a principal of a namespace when a grant on the installation does
// not reach namespaces. op names the operation for the error, for example
// "delete principal".
func (s *Service) loadGuardedPrincipal(
	ctx context.Context, caller identity.Principal, id, op string,
) (Principal, error) {
	if err := s.checkPrincipal(ctx, caller, id); err != nil {
		return Principal{}, fmt.Errorf("%s %q: %w", op, id, err)
	}

	p, err := s.store.GetPrincipal(ctx, id)
	if err != nil {
		return Principal{}, fmt.Errorf("%s %q: %w", op, id, err)
	}

	// Defense in depth: the HTTP handler of the principal routes refuses a
	// principal of a namespace with the setting false too; this check stays so
	// that a caller that skips the handler cannot reach the principal through
	// this method. It fails closed when the read of the setting fails. The
	// setting does not limit the bootstrap administrator token.
	if p.Namespace != "" && !caller.Admin {
		reaches, reachErr := s.grantsReachNamespaces(ctx)
		if reachErr != nil || !reaches {
			return Principal{}, fmt.Errorf("%s %q: %w", op, id, identity.ErrDenied)
		}
	}

	return p, nil
}

// openCheck returns the check of the write that opens the closed group id to
// the identity provider, after a fresh authentication. A Service without
// WithGroupTrust refuses with ErrNoGroupTrust.
func (s *Service) openCheck(ctx context.Context, caller identity.Principal, id string) (MemberCheck, error) {
	if s.trust.reach == nil || s.trust.fresh.IsZero() {
		return nil, ErrNoGroupTrust
	}

	if err := s.trust.fresh.Require(ctx, caller.Subject); err != nil {
		return nil, err
	}

	return s.trust.reach.GroupOpenCheck(ctx, caller, id), nil
}
