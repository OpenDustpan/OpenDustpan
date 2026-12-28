package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrMissingDependency reports a Config without a required port.
var ErrMissingDependency = errors.New("missing dependency")

// Authorizer checks one action at the point of use. identity.Authorizer
// meets it; the connect service needs Authorize only, never the list scope.
type Authorizer interface {
	Authorize(ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object) error
}

// PrincipalDirectory reads the sponsors of the connect. It resolves the
// authenticated caller to its principal record.
type PrincipalDirectory interface {
	GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error)
}

// NamespaceDirectory reads the namespaces of the ceiling grants, with their
// fences.
type NamespaceDirectory interface {
	GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// GrantChecks builds the check that a ceiling grant of the agent runs in the
// transaction of the connect write: the role fits the object and is not
// protected, and granter still holds the action that the grant needs on its
// object. access.Service meets it.
type GrantChecks interface {
	ConnectGrantCheck(ctx context.Context, granter identity.Principal, g access.Grant) (access.GrantCheck, error)
}

// RefusalAuditor appends the audit entry of a refused connect, which changes
// nothing, in the scope of the installation.
type RefusalAuditor interface {
	// AppendServer appends e in audit.ServerScope.
	AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
}

// Config holds the dependencies of a Service.
type Config struct {
	Store ConnectStore
	// Audit appends the entry of each refused connect. Required.
	Audit RefusalAuditor
	// Principals resolves the authenticated caller to its record. Required.
	Principals PrincipalDirectory
	// Namespaces reads the namespaces of the ceiling grants. Required.
	Namespaces NamespaceDirectory
	// Authorizer checks ActionServerManageAgent at the point of use.
	// Required.
	Authorizer Authorizer
	// Grants builds the grant checks of the connect write. Required.
	Grants GrantChecks
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
	// NewID returns a new opaque ID with the prefix it takes. Nil means
	// random IDs.
	NewID func(prefix string) string
}

// Service implements the model connect use case: it makes the Dusty agent
// record with its ceiling grants in one transaction of the connect store.
type Service struct {
	store      ConnectStore
	audit      RefusalAuditor
	principals PrincipalDirectory
	namespaces NamespaceDirectory
	auth       Authorizer
	grants     GrantChecks
	now        func() time.Time
	newID      func(prefix string) string
}

// NewService returns a Service. Every dependency but the clock and the IDs
// is required.
func NewService(cfg Config) (*Service, error) {
	switch {
	case cfg.Store == nil:
		return nil, fmt.Errorf("%w: connect store", ErrMissingDependency)
	case cfg.Audit == nil:
		return nil, fmt.Errorf("%w: connect audit", ErrMissingDependency)
	case cfg.Principals == nil:
		return nil, fmt.Errorf("%w: connect principals", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return nil, fmt.Errorf("%w: connect namespaces", ErrMissingDependency)
	case cfg.Authorizer == nil:
		return nil, fmt.Errorf("%w: connect authorizer", ErrMissingDependency)
	case cfg.Grants == nil:
		return nil, fmt.Errorf("%w: connect grants", ErrMissingDependency)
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
		store:      cfg.Store,
		audit:      cfg.Audit,
		principals: cfg.Principals,
		namespaces: cfg.Namespaces,
		auth:       cfg.Authorizer,
		grants:     cfg.Grants,
		now:        now,
		newID:      newID,
	}, nil
}

// ConnectInput names the namespaces of the ceiling grants: the
// administrator lists them, none by default. The creator and the sponsor
// come from the authenticated caller, never from the request body.
type ConnectInput struct {
	Namespaces []namespace.Name
}

// ConnectModel makes the Dusty agent record with the connecting
// administrator as its creator and first sponsor, and the ceiling grants:
// agent-tools-read on the installation and agent-tools on each listed
// namespace. It needs ActionServerManageAgent on the installation and
// ActionNamespaceManageAccess on each listed namespace, checked at the point
// of use. A refused connect writes one audit entry of the outcome denied,
// with the cause of the refusal: the caller without an action, the caller
// that is not a person that is not disabled, a read
// that fails, a write that does not validate, and a store that refuses the
// write. It writes through the connect store in one transaction, or
// nothing: ConnectModel takes no transaction. A second connect writes no
// record, no sponsor and no grant: it answers nil and appends one entry of
// the outcome success that names the reason. A store that finds the agent
// record while the agent principal is not stored refuses the connect.
func (s *Service) ConnectModel(ctx context.Context, actor identity.Principal, in ConnectInput) error {
	if err := s.auth.Authorize(ctx, actor, ActionServerManageAgent, identity.ServerObject()); err != nil {
		return s.refuse(ctx, actor, "the caller does not hold the action", err)
	}

	sponsor, err := s.principals.GetPrincipalBySubject(ctx, actor.Subject)
	if err != nil {
		return s.refuse(ctx, actor, "the sponsor cannot be read",
			fmt.Errorf("connect sponsor %q: %w", actor.Subject, err))
	}

	// Defense in depth: NewConnectWrite checks the shape of each sponsor ID,
	// and the store reads each sponsor in its transaction and refuses one
	// that is not a person or is disabled. This check stays so that the
	// service refuses such a caller by itself; it does not rely on the
	// store.
	if sponsor.Kind != principal.KindPerson || !sponsor.DisabledAt.IsZero() {
		return s.refuse(ctx, actor, "the caller is not a person that is not disabled", fmt.Errorf(
			"%w: the sponsor %q is not a person that is not disabled",
			ErrConnectSponsorInvalid, sponsor.ID,
		))
	}

	exists, err := s.agentRecordExists(ctx)
	if err != nil {
		return s.refuse(ctx, actor, "the agent record cannot be read", err)
	}

	if exists {
		return s.recordNoOp(ctx, actor, "the agent record already exists, so the connect did nothing")
	}

	fences, err := s.checkedFences(ctx, actor, in.Namespaces)
	if err != nil {
		return err
	}

	validateErr := principal.ValidateAgentRecord(principal.AgentInput{
		Subject: principal.AgentSubject, Sponsors: []string{sponsor.ID}, FallbackGroup: "", Creator: sponsor.ID,
	})
	if validateErr != nil {
		return s.refuse(ctx, actor, "the agent record is not valid", validateErr)
	}

	w, err := s.connectWrite(ctx, actor, sponsor, in, fences)
	if err != nil {
		return s.refuse(ctx, actor, "the connect write cannot be built", err)
	}

	if err := s.store.ConnectModel(ctx, w); err != nil {
		// Defense in depth: the service returns nil when the record exists,
		// so a second connect writes nothing. This mapping stays so that a
		// connect that races another still makes no second record.
		if errors.Is(err, ErrConnectSubjectTaken) {
			return s.subjectTaken(ctx, actor, err)
		}

		return s.refuse(ctx, actor, storeCause(err), err)
	}

	return nil
}

// subjectTaken handles a store that finds the agent record. It answers nil
// only when the agent principal is stored, because only then Dusty exists.
// A record without its principal refuses the connect with err.
func (s *Service) subjectTaken(ctx context.Context, actor identity.Principal, err error) error {
	exists, readErr := s.agentRecordExists(ctx)
	if readErr != nil {
		return s.refuse(ctx, actor, "the agent record cannot be read", errors.Join(err, readErr))
	}

	if !exists {
		return s.refuse(ctx, actor, "the agent record is stored without its principal", err)
	}

	return s.recordNoOp(ctx, actor, "the subject is taken, so the connect did nothing")
}

// storeCause names the step that refused the connect write, for the audit
// entry of the refusal.
func storeCause(err error) string {
	switch {
	case errors.Is(err, ErrConnectGrantRefused):
		return "the store refused a ceiling grant"
	case errors.Is(err, ErrConnectFenceStale):
		return "the store refused a stale fence"
	case errors.Is(err, ErrConnectSponsorInvalid):
		return "the store refused the sponsor"
	default:
		return "the store refused the connect write"
	}
}

// refuse appends the entry of a refused connect of actor with the cause, and
// returns err. A refused append joins its error to err: the refusal changed
// nothing, and the caller still refuses.
func (s *Service) refuse(ctx context.Context, actor identity.Principal, cause string, err error) error {
	step := refusedStep{action: ActionServerManageAgent, object: identity.ServerObject()}

	return s.refuseAction(ctx, actor, step, cause, err)
}

// refusedStep is the action and the object that a refused step checked.
type refusedStep struct {
	action identity.Action
	object identity.Object
}

// refuseAction is refuse with the action and the object that the refused step
// checked.
func (s *Service) refuseAction(
	ctx context.Context, actor identity.Principal, step refusedStep, cause string, err error,
) error {
	e := connectEntry(s.now().UTC().Truncate(time.Millisecond), actor.Subject, audit.ServerScope,
		step.action, step.object.String())
	e.Channel = audit.ChannelFrom(ctx)
	e.Outcome = audit.OutcomeDenied
	e.Changes = []audit.Change{{Key: "cause", Old: nil, New: cause, Layer: "", TakesEffect: ""}}

	if _, appendErr := s.audit.AppendServer(ctx, e); appendErr != nil {
		return errors.Join(err, fmt.Errorf("append the audit entry of a refused connect: %w", appendErr))
	}

	return err
}

// recordNoOp appends the entry of a connect that changed nothing because the
// agent record already exists, with the cause. It returns nil: a second
// connect made no second record. A failed append returns its error, so a
// connect never stays without its record.
func (s *Service) recordNoOp(ctx context.Context, actor identity.Principal, cause string) error {
	e := connectEntry(s.now().UTC().Truncate(time.Millisecond), actor.Subject, audit.ServerScope,
		ActionServerManageAgent, identity.ServerObject().String())
	e.Channel = audit.ChannelFrom(ctx)
	e.Changes = []audit.Change{{Key: "cause", Old: nil, New: cause, Layer: "", TakesEffect: ""}}

	if _, err := s.audit.AppendServer(ctx, e); err != nil {
		return fmt.Errorf("append the audit entry of a connect that changed nothing: %w", err)
	}

	return nil
}

// agentRecordExists reports whether the agent principal is stored. It reads
// the principal of the subject of the Dusty agent, not the record table.
func (s *Service) agentRecordExists(ctx context.Context) (bool, error) {
	_, err := s.principals.GetPrincipalBySubject(ctx, principal.AgentSubject)
	if err == nil {
		return true, nil
	}

	if !errors.Is(err, principal.ErrNotFound) {
		return false, fmt.Errorf("read the agent record: %w", err)
	}

	return false, nil
}

// checkedFences refuses a namespace that names lists twice, authorizes actor
// on each namespace of names and reads their fences, in order. A refusal
// appends its denied entry and returns the error.
func (s *Service) checkedFences(
	ctx context.Context, actor identity.Principal, names []namespace.Name,
) ([]namespace.Fence, error) {
	// The connect makes one ceiling grant for each listed namespace, so a
	// repeat would store a second grant on the same object.
	for i, name := range names {
		if slices.Contains(names[:i], name) {
			return nil, s.refuse(ctx, actor, "a namespace is listed more than once", fmt.Errorf(
				"%w: the namespace %q is listed more than once", ErrInvalid, name.String(),
			))
		}
	}

	if refused, authErr := s.authorizeNamespaces(ctx, actor, names); authErr != nil {
		step := refusedStep{action: identity.ActionNamespaceManageAccess, object: identity.NamespaceObject(refused)}

		return nil, s.refuseAction(ctx, actor, step,
			"the caller cannot manage the access of a listed namespace", authErr)
	}

	fences, err := s.namespaceFences(ctx, names)
	if err != nil {
		return nil, s.refuse(ctx, actor, "the namespace fences cannot be read", err)
	}

	return fences, nil
}

// authorizeNamespaces checks that actor holds the manage-access action of
// each namespace of names: a ceiling grant on a namespace gives the agent
// access there, so only a caller that can grant on that namespace lists it.
// A refusal also returns the namespace that it refused.
func (s *Service) authorizeNamespaces(
	ctx context.Context, actor identity.Principal, names []namespace.Name,
) (namespace.Name, error) {
	for _, name := range names {
		err := s.auth.Authorize(ctx, actor, identity.ActionNamespaceManageAccess, identity.NamespaceObject(name))
		if err != nil {
			return name, fmt.Errorf("connect namespace %q: %w", name.String(), err)
		}
	}

	return "", nil
}

// namespaceFences reads the fence of each namespace of names, in order.
func (s *Service) namespaceFences(ctx context.Context, names []namespace.Name) ([]namespace.Fence, error) {
	fences := make([]namespace.Fence, 0, len(names))

	for _, name := range names {
		ns, err := s.namespaces.GetNamespace(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("connect namespace %q: %w", name.String(), err)
		}

		fences = append(fences, ns.Fence())
	}

	return fences, nil
}

// connectWrite builds the one write of the connect: the agent principal, the
// installation grant, the ceiling grant of each namespace, and the audit
// entries of all of them.
func (s *Service) connectWrite(
	ctx context.Context,
	actor identity.Principal,
	sponsor principal.Principal,
	in ConnectInput,
	fences []namespace.Fence,
) (ConnectWrite, error) {
	at := s.now().UTC().Truncate(time.Millisecond)
	p := principal.Principal{
		CreatedAt:   at,
		UpdatedAt:   at,
		DisabledAt:  time.Time{},
		ID:          s.newID(principal.IDPrefix),
		Subject:     principal.AgentSubject,
		DisplayName: principal.AgentSubject,
		Kind:        principal.KindAgent,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	subject := access.Subject{Kind: access.SubjectPrincipal, ID: p.ID}

	installation := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at,
		Condition: nil,
		Object:    identity.ServerObject(),
		ID:        s.newID(access.GrantIDPrefix),
		Role:      access.RoleAgentToolsRead,
		CreatedBy: actor.Subject,
		Subject:   subject,
	}

	installationWrite, err := s.grantWrite(
		ctx, actor, installation, namespace.Fence{Namespace: "", FailoverVersion: 0},
	)
	if err != nil {
		return ConnectWrite{}, err
	}

	w := connectWriter{service: s, actor: actor, subject: subject, at: at}
	nsWrites, nsEntries, err := w.namespaceWrites(ctx, in.Namespaces, fences)
	if err != nil {
		return ConnectWrite{}, err
	}

	grants := append([]GrantWrite{installationWrite}, nsWrites...)

	principalEntries := []audit.Entry{
		connectEntry(at, actor.Subject, audit.ServerScope, ActionServerManageAgent, principal.Ref(p.ID)),
		connectEntry(at, actor.Subject, audit.ServerScope, ActionServerManageAgent, "agent:"+p.ID),
		connectEntry(at, actor.Subject, audit.ServerScope, ActionServerManageAgent,
			"agent:"+p.ID+"#sponsor:"+sponsor.ID),
		connectEntry(at, actor.Subject, audit.ServerScope, ActionServerManageAgent,
			access.GrantIDRef(installation.ID)),
	}

	entries := make([]audit.Entry, 0, len(principalEntries)+len(nsEntries))
	entries = append(entries, principalEntries...)
	entries = append(entries, nsEntries...)

	for i := range entries {
		entries[i].Channel = audit.ChannelFrom(ctx)
	}

	return NewConnectWrite(p, []string{sponsor.ID}, grants, entries)
}

// connectWriter builds the ceiling grants of one connect: the actor and the
// grantee of each grant, and the time of the write.
type connectWriter struct {
	service *Service
	actor   identity.Principal
	subject access.Subject
	at      time.Time
}

// namespaceWrites builds the ceiling grant of each namespace of names with
// its fence, and the audit entry of each grant, in order.
func (w connectWriter) namespaceWrites(
	ctx context.Context, names []namespace.Name, fences []namespace.Fence,
) ([]GrantWrite, []audit.Entry, error) {
	writes := make([]GrantWrite, 0, len(names))
	entries := make([]audit.Entry, 0, len(names))

	for i, name := range names {
		grant := access.Grant{
			ExpiresAt: nil,
			CreatedAt: w.at,
			Condition: nil,
			Object:    identity.NamespaceObject(name),
			ID:        w.service.newID(access.GrantIDPrefix),
			Role:      access.RoleAgentTools,
			CreatedBy: w.actor.Subject,
			Subject:   w.subject,
		}

		gw, err := w.service.grantWrite(ctx, w.actor, grant, fences[i])
		if err != nil {
			return nil, nil, err
		}

		writes = append(writes, gw)
		entries = append(entries, connectEntry(w.at, w.actor.Subject, name,
			identity.ActionNamespaceManageAccess, access.GrantIDRef(grant.ID)))
	}

	return writes, entries, nil
}

// grantWrite returns the write of one ceiling grant with its fence and the
// check that the connect store runs in its transaction for the granter actor.
func (s *Service) grantWrite(
	ctx context.Context, actor identity.Principal, g access.Grant, fence namespace.Fence,
) (GrantWrite, error) {
	check, err := s.grants.ConnectGrantCheck(ctx, actor, g)
	if err != nil {
		return GrantWrite{}, fmt.Errorf("connect grant check: %w", err)
	}

	return GrantWrite{Grant: g, Fence: fence, Check: check}, nil
}

// connectEntry returns the audit entry of one write of the connect: the
// actor made the write at the time at, in the scope, with the action that
// authorized it and on the object.
func connectEntry(
	at time.Time, subject string, scope namespace.Name, action identity.Action, object string,
) audit.Entry {
	return audit.Entry{
		At:            at,
		Namespace:     scope,
		Subject:       subject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        string(action),
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        "",
		Origin:        nil,
	}
}
