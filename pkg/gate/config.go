package gate

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// NamespaceSource gives a namespace with its fence.
type NamespaceSource interface {
	// Get returns the namespace name. It returns namespace.ErrNotFound for
	// a name that no namespace holds.
	Get(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// MemberCounts says how many members of a group could approve.
type MemberCounts struct {
	// Enabled is the number of current members that are enabled: not disabled
	// and not ended. A disabled principal cannot approve.
	Enabled int64
	// Persons is the number of those members that are persons. Only a person
	// signs in to the console, so only a person gives the fresh authentication
	// that an approval window asks for.
	Persons int64
}

// GroupRef names one group by its immutable ID. The name is the current name
// of the group, and a rename changes it. Only the ID is the identity.
type GroupRef struct {
	ID   string
	Name string
}

// GroupResolver finds a group by its name.
type GroupResolver interface {
	// ResolveGroup returns the group that is called name now, without regard
	// to case. It returns ErrInvalid when name is not a valid group name, and
	// ErrNotFound when no group has that name.
	ResolveGroup(ctx context.Context, name string) (GroupRef, error)
}

// ApproverDirectory reads the groups that approvers name. The config service
// uses it to resolve a group name to the ID of the group at save, and to
// refuse an approver list that no one can meet. Package approverdirectorytest
// holds the conformance suite of an adapter.
type ApproverDirectory interface {
	GroupResolver
	// GroupByID returns the group with the ID id, with its current name and
	// the counts of its current members. A member counts when its membership
	// is active and its principal is not disabled. It returns ErrNotFound
	// when no group has that ID, also for a group that someone deleted and
	// made again with the same name: the new group has another ID. A group
	// with no member answers zero counts and no error.
	GroupByID(ctx context.Context, id string) (GroupRef, MemberCounts, error)
}

// UserRef identifies an enabled approver by stable principal ID and exact subject.
// Person reports whether the principal can give a fresh sign-in.
type UserRef struct {
	ID     string
	Name   string
	Person bool
}

// UserResolver resolves named approvers at save. The conformance suite is
// approverdirectorytest.RunUsers.
type UserResolver interface {
	// ResolveUser returns the principal with this exact subject, or ErrNotFound
	// for an absent, disabled or ineligible principal. A read failure is an error.
	ResolveUser(ctx context.Context, name string) (UserRef, error)
	// ResolveMachine returns the principal with this exact stable ID that can
	// approve with an access token: an enabled person or service principal.
	// It returns ErrNotFound for an absent, disabled or ineligible principal.
	// A name never matches. A read failure is an error.
	ResolveMachine(ctx context.Context, id string) (UserRef, error)
}

// ConfigService reads and writes the gates, the access limits, the approval
// defaults, the approval rules, the path sets and the ownership rules of the scopes that hold a namespace. It reads the
// fence of the
// namespace, completes the audit entry of the caller, and calls the Store,
// which checks the fence and appends the entry in the transaction of the
// write.
//
// The service does not check who may call. The adapter of the transport
// checks the action of the route before it calls.
type ConfigService struct {
	store  Store
	ns     NamespaceSource
	groups ApproverDirectory
	users  UserResolver
	engine Engine
	reach  func(ctx context.Context, caller identity.Principal, text string) error
	// managers gives the persons who can remove an access limit.
	managers managerSource
	fresh    func(ctx context.Context) error
	now      func() time.Time
}

// ConfigServiceConfig holds the ports of a ConfigService.
type ConfigServiceConfig struct {
	Store      Store
	Namespaces NamespaceSource
	// Approvers reads the groups that approvers name.
	Approvers ApproverDirectory
	// Users resolves user subjects. Without it a save that names a user fails with ErrUnavailable.
	Users UserResolver
	// Engine type-checks the gates and the access limits at save. With a
	// nil Engine, a save of a gate or of an access limit fails with
	// ErrUnavailable: the service never stores a policy that no engine
	// checked.
	Engine Engine
	// LimitGroups decides whether the author of an access limit may name
	// the groups that its text names: a change of the members of such a
	// group can lift the limit. It returns nil when the text names no group
	// and when caller may manage groups. It returns an error that wraps
	// ErrLimitGroupReach when caller may not, an error that wraps
	// ErrUnavailable when it cannot decide, and an error that wraps
	// ErrLimitMembership for a text whose groups it cannot read. With a nil
	// LimitGroups, a save of an access limit fails with ErrUnavailable: the
	// service never stores a limit whose groups it did not check.
	LimitGroups func(ctx context.Context, caller identity.Principal, text string) error
	// Managers gives the persons who can manage the gates, so that a save of
	// an access limit leaves one of them. With a nil Managers, a save of an
	// access limit of the installation or of a namespace fails with
	// ErrUnavailable.
	Managers managerSource
	// Fresh returns nil when the installation asks for no fresh authentication,
	// and when the session in ctx has one. The service asks it for each write of
	// an ownership rule that needs the step. With a nil Fresh, such a write fails
	// with ErrFreshRequired.
	Fresh func(ctx context.Context) error
	// Now is the clock, and time.Now when nil.
	Now func() time.Time
}

// NewConfigService returns a ConfigService. It returns ErrInvalid when a
// port is nil.
func NewConfigService(cfg ConfigServiceConfig) (*ConfigService, error) {
	if cfg.Store == nil || cfg.Namespaces == nil || cfg.Approvers == nil {
		return nil, fmt.Errorf(
			"%w: the gate config service needs a store, a namespace source and an approver directory", ErrInvalid,
		)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &ConfigService{
		store: cfg.Store, ns: cfg.Namespaces, groups: cfg.Approvers, users: cfg.Users, engine: cfg.Engine,
		reach: cfg.LimitGroups, managers: cfg.Managers, fresh: cfg.Fresh, now: now,
	}, nil
}

// Audit actions of the writes of this service. They name the entry only. The
// authorization action of the route is a different value.
const (
	AuditSetApprovalDefault    = "namespace:set-approval-default"
	AuditDeleteApprovalDefault = "namespace:delete-approval-default"
	AuditSetApprovalRule       = "namespace:set-approval-rule"
	AuditDeleteApprovalRule    = "namespace:delete-approval-rule"
)

// Audit actions of the writes at the installation scope. They name the entry
// only. The authorization action of the route is a different value.
const (
	AuditInstallationSetApprovalRule    = "installation:set-approval-rule"
	AuditInstallationDeleteApprovalRule = "installation:delete-approval-rule"
)

// auditWrite names one write of the service. It picks the audit action in
// prepare, from the level of the scope: auditNames holds the action of each
// level, so a write at a level has no name of another level.
type auditWrite int

const (
	writeSetApprovalDefault auditWrite = iota + 1
	writeDeleteApprovalDefault
	writeSetApprovalRule
	writeDeleteApprovalRule
	writeSetGate
	writeDeleteGate
	writeSetAccessLimit
	writeDeleteAccessLimit
	writeSetPathSet
	writeDeletePathSet
	writeSetOwnershipRule
	writeDeleteOwnershipRule
)

// auditNames holds the audit action of one write for each level of scope. An
// empty installation name means that the installation holds no such write.
type auditNames struct {
	namespace    string
	installation string
}

// names returns the audit actions of the write w. An unknown write has no
// action at any level, so prepare refuses it.
func (w auditWrite) names() auditNames {
	return map[auditWrite]auditNames{
		writeSetApprovalDefault:    {namespace: AuditSetApprovalDefault, installation: ""},
		writeDeleteApprovalDefault: {namespace: AuditDeleteApprovalDefault, installation: ""},
		writeSetApprovalRule:       {namespace: AuditSetApprovalRule, installation: AuditInstallationSetApprovalRule},
		writeDeleteApprovalRule:    {namespace: AuditDeleteApprovalRule, installation: AuditInstallationDeleteApprovalRule},
		writeSetGate:               {namespace: AuditSetGate, installation: AuditInstallationSetGate},
		writeDeleteGate:            {namespace: AuditDeleteGate, installation: AuditInstallationDeleteGate},
		writeSetAccessLimit:        {namespace: AuditSetAccessLimit, installation: AuditInstallationSetAccessLimit},
		writeDeleteAccessLimit:     {namespace: AuditDeleteAccessLimit, installation: AuditInstallationDeleteAccessLimit},
		writeSetPathSet:            {namespace: AuditSetPathSet, installation: AuditInstallationSetPathSet},
		writeDeletePathSet:         {namespace: AuditDeletePathSet, installation: AuditInstallationDeletePathSet},
		writeSetOwnershipRule:      {namespace: AuditSetOwnershipRule, installation: AuditInstallationSetOwnershipRule},
		writeDeleteOwnershipRule:   {namespace: AuditDeleteOwnershipRule, installation: AuditInstallationDeleteOwnershipRule},
	}[w]
}

// scopeUse says what a method does with a scope.
type scopeUse int

const (
	// useRead reads a gate, an access limit, an approval rule or a path set.
	useRead scopeUse = iota + 1
	// useWrite saves or deletes a gate, an access limit, an approval rule or a path set.
	useWrite
	// useApprovalDefault reads, saves or deletes an approval default.
	useApprovalDefault
)

// ApprovalDefault returns the approval default of scope. It returns
// ErrNotFound when scope sets none. It returns namespace.ErrNotFound when no
// namespace has the name of scope.
func (s *ConfigService) ApprovalDefault(ctx context.Context, scope Scope) (ApprovalDefault, error) {
	if err := requireScope(scope, useApprovalDefault); err != nil {
		return ApprovalDefault{}, err
	}

	if err := s.requireNamespace(ctx, scope); err != nil {
		return ApprovalDefault{}, err
	}

	d, err := s.store.Settings().ApprovalDefault(ctx, scope)
	if err != nil {
		return ApprovalDefault{}, fmt.Errorf("read the approval default: %w", err)
	}

	if d.Approvers, err = s.currentNames(ctx, d.Approvers); err != nil {
		return ApprovalDefault{}, err
	}

	return d, nil
}

// PutApprovalDefault stores d at d.Scope and returns it with its new version.
// With prev 0, d must be new, else prev is the stored version. e holds the
// caller. The service sets its namespace, time, object, kind, outcome and
// changes. It returns ErrInvalid for a scope with no approval default or a
// default that is not valid, ErrConflict for a stale version, and the fence
// errors of Objects.
func (s *ConfigService) PutApprovalDefault(
	ctx context.Context, d ApprovalDefault, prev int64, e audit.Entry,
) (ApprovalDefault, error) {
	if err := requireScope(d.Scope, useApprovalDefault); err != nil {
		return ApprovalDefault{}, err
	}

	if err := d.Validate(); err != nil {
		return ApprovalDefault{}, err
	}

	approvers, err := s.checkApprovers(ctx, ScopedDefaultRequirement(d.Scope), d.Approvers, d.Count, d.FreshAuth)
	if err != nil {
		return ApprovalDefault{}, err
	}

	d.Approvers = approvers

	fence, entry, err := s.prepare(ctx, d.Scope, e, d.Scope.Key()+"/approval-default", writeSetApprovalDefault)
	if err != nil {
		return ApprovalDefault{}, err
	}

	entry.Changes = putChanges("approval-default", prev)

	version, err := s.store.Settings().PutApprovalDefault(ctx, d, prev, fence, entry)
	if err != nil {
		return ApprovalDefault{}, fmt.Errorf("store the approval default: %w", err)
	}

	d.Version = version

	return d, nil
}

// DeleteApprovalDefault removes the approval default of scope when its
// version is prev. It returns ErrNotFound when scope sets none and
// ErrConflict for another version.
func (s *ConfigService) DeleteApprovalDefault(
	ctx context.Context, scope Scope, prev int64, e audit.Entry,
) error {
	if err := requireScope(scope, useApprovalDefault); err != nil {
		return err
	}

	fence, entry, err := s.prepare(ctx, scope, e, scope.Key()+"/approval-default", writeDeleteApprovalDefault)
	if err != nil {
		return err
	}

	entry.Changes = deleteChanges("approval-default", prev)

	if err := s.store.Settings().DeleteApprovalDefault(ctx, scope, prev, fence, entry); err != nil {
		return fmt.Errorf("delete the approval default: %w", err)
	}

	return nil
}

// ApprovalRules returns the approval rules stored at scope, ordered by ID.
// It returns none of a wider scope. It returns namespace.ErrNotFound when no
// namespace has the name of scope.
func (s *ConfigService) ApprovalRules(ctx context.Context, scope Scope) ([]ApprovalRule, error) {
	if err := requireScope(scope, useRead); err != nil {
		return nil, err
	}

	if err := s.requireNamespace(ctx, scope); err != nil {
		return nil, err
	}

	rules, err := s.store.ApprovalRules().List(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("list the approval rules: %w", err)
	}

	for i := range rules {
		if rules[i].Approvers, err = s.currentNames(ctx, rules[i].Approvers); err != nil {
			return nil, err
		}
	}

	return rules, nil
}

// ApprovalRule returns the approval rule id of scope, or ErrNotFound. It
// returns namespace.ErrNotFound when no namespace has the name of scope.
func (s *ConfigService) ApprovalRule(ctx context.Context, scope Scope, id ID) (ApprovalRule, error) {
	if err := requireScope(scope, useRead); err != nil {
		return ApprovalRule{}, err
	}

	if err := s.requireNamespace(ctx, scope); err != nil {
		return ApprovalRule{}, err
	}

	r, err := s.store.ApprovalRules().Get(ctx, scope, id)
	if err != nil {
		return ApprovalRule{}, fmt.Errorf("read the approval rule: %w", err)
	}

	if r.Approvers, err = s.currentNames(ctx, r.Approvers); err != nil {
		return ApprovalRule{}, err
	}

	return r, nil
}

// PutApprovalRule stores r at r.Scope and returns it with its new version.
// The version rules and the entry follow PutApprovalDefault. It returns
// ErrFinal when a wider scope holds a rule with the same ID, ErrInvalid when
// a narrower scope holds one, and ErrLimit above MaxApprovalRulesPerScope.
func (s *ConfigService) PutApprovalRule(
	ctx context.Context, r ApprovalRule, prev int64, e audit.Entry,
) (ApprovalRule, error) {
	if err := requireScope(r.Scope, useWrite); err != nil {
		return ApprovalRule{}, err
	}

	if err := r.Validate(); err != nil {
		return ApprovalRule{}, err
	}

	approvers, err := s.checkApprovers(ctx, RuleRequirement(r.ID), r.Approvers, r.Count, r.FreshAuth)
	if err != nil {
		return ApprovalRule{}, err
	}

	r.Approvers = approvers

	object := r.Scope.Key() + "/approval-rules/" + string(r.ID)

	fence, entry, err := s.prepare(ctx, r.Scope, e, object, writeSetApprovalRule)
	if err != nil {
		return ApprovalRule{}, err
	}

	entry.Changes = putChanges("approval-rule/"+string(r.ID), prev)

	version, err := s.store.ApprovalRules().Put(ctx, r, prev, fence, entry)
	if err != nil {
		return ApprovalRule{}, fmt.Errorf("store the approval rule: %w", err)
	}

	r.Version = version

	return r, nil
}

// DeleteApprovalRule removes ref.ID of ref.Scope when its version is
// ref.Version. It returns ErrNotFound for an unknown rule, ErrConflict for
// another version, and ErrInvalid when a stored gate names the rule.
func (s *ConfigService) DeleteApprovalRule(ctx context.Context, ref ObjectRef, e audit.Entry) error {
	if err := requireScope(ref.Scope, useWrite); err != nil {
		return err
	}

	object := ref.Scope.Key() + "/approval-rules/" + string(ref.ID)

	fence, entry, err := s.prepare(ctx, ref.Scope, e, object, writeDeleteApprovalRule)
	if err != nil {
		return err
	}

	entry.Changes = deleteChanges("approval-rule/"+string(ref.ID), ref.Version)

	if err := s.store.ApprovalRules().Delete(ctx, ref, fence, entry); err != nil {
		return fmt.Errorf("delete the approval rule: %w", err)
	}

	return nil
}

// requireScope refuses a scope that the use does not allow. A namespace, a
// collection and a unit pass for each use. The installation passes for the
// read and the write of a gate, an access limit, an approval rule and a path
// set, and fails for an approval default, which the installation holds none of. A
// blueprint, a profile, the empty scope and an unknown use fail. Defense in
// depth: the store refuses a scope that holds no configuration too, and the
// route builds the scope from its path only.
func requireScope(scope Scope, use scopeUse) error {
	switch scope.Level() {
	case LevelNamespace, LevelCollection, LevelUnit:
		if use == useRead || use == useWrite || use == useApprovalDefault {
			return nil
		}

		return fmt.Errorf("%w: the use of the scope is not known", ErrInvalid)
	case LevelInstallation:
		if use == useRead || use == useWrite {
			return nil
		}

		return fmt.Errorf("%w: the installation holds no approval default", ErrInvalid)
	case LevelBlueprint, LevelProfile:
		return fmt.Errorf("%w: a %s scope holds no configuration through this service", ErrInvalid, scope.Level())
	default:
		return fmt.Errorf("%w: the scope is empty", ErrInvalid)
	}
}

// Expect returns scope with the stable ID of the collection or the unit that has its name
// now as the expected ID of a write (see Scope.Expect). It returns scope unchanged for a
// scope of another level, and for a name that no object has: the write then answers as it
// does without an expected ID.
func (s *ConfigService) Expect(ctx context.Context, scope Scope) (Scope, error) {
	if scope.Level() != LevelCollection && scope.Level() != LevelUnit {
		return scope, nil
	}

	id, err := s.store.ObjectID(ctx, scope)
	if errors.Is(err, ErrNotFound) {
		return scope, nil
	}

	if err != nil {
		return Scope{}, fmt.Errorf("read the ID of %s: %w", scope, err)
	}

	return scope.Expect(id)
}

// requireNamespace returns an error that matches namespace.ErrNotFound when
// no namespace has the name of scope. A read of a namespace that does not
// exist then answers as a write does, not as a namespace with no
// configuration.
func (s *ConfigService) requireNamespace(ctx context.Context, scope Scope) error {
	if scope.Level() == LevelInstallation {
		// The installation belongs to no namespace.
		return nil
	}

	if _, err := s.ns.Get(ctx, scope.Namespace()); err != nil {
		return fmt.Errorf("read the namespace %q: %w", scope.Namespace(), err)
	}

	return nil
}

// prepare completes e for a write at scope and returns the fence of the
// write. A namespace, a collection and a unit take the fence of the
// namespace, and the entry has its namespace. The installation reads no
// namespace, takes the zero fence and writes the entry in audit.ServerScope.
// The action comes from the level of the scope, so a write at one level never
// has the name of another level. A level with no name for the write fails
// with ErrInvalid.
func (s *ConfigService) prepare(
	ctx context.Context, scope Scope, e audit.Entry, object string, write auditWrite,
) (namespace.Fence, audit.Entry, error) {
	names := write.names()

	var (
		fence  namespace.Fence
		ns     namespace.Name
		action string
	)

	switch scope.Level() {
	case LevelInstallation:
		fence, ns, action = namespace.Fence{Namespace: "", FailoverVersion: 0}, audit.ServerScope, names.installation
	case LevelNamespace, LevelCollection, LevelUnit:
		n, err := s.ns.Get(ctx, scope.Namespace())
		if err != nil {
			return namespace.Fence{}, audit.Entry{}, fmt.Errorf("read the namespace %q: %w", scope.Namespace(), err)
		}

		fence, ns, action = n.Fence(), n.Name, names.namespace
	case LevelBlueprint, LevelProfile:
		return namespace.Fence{}, audit.Entry{}, fmt.Errorf("%w: a %s scope takes no write", ErrInvalid, scope.Level())
	default:
		return namespace.Fence{}, audit.Entry{}, fmt.Errorf("%w: the scope is empty", ErrInvalid)
	}

	if action == "" {
		return namespace.Fence{}, audit.Entry{}, fmt.Errorf(
			"%w: a %s scope takes no such write",
			ErrInvalid,
			scope.Level(),
		)
	}

	e.At = s.now()
	e.Namespace = ns
	e.Object = object
	e.Action = action
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess
	e.Changes = nil

	return fence, e, nil
}

// putChanges returns the audit changes of a write from version prev to the
// next one. A prev of 0 means a new object, so the change has no old value.
func putChanges(key string, prev int64) []audit.Change {
	var old *string

	if prev > 0 {
		v := strconv.FormatInt(prev, 10)
		old = &v
	}

	return []audit.Change{{
		Key: key + ".version", Old: old, New: strconv.FormatInt(prev+1, 10), Layer: "", TakesEffect: "",
	}}
}

// deleteChanges returns the audit changes of a delete of version prev.
func deleteChanges(key string, prev int64) []audit.Change {
	old := strconv.FormatInt(prev, 10)

	return []audit.Change{{Key: key + ".version", Old: &old, New: "deleted", Layer: "", TakesEffect: ""}}
}
