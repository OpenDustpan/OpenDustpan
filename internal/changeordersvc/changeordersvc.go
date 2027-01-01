// Package changeordersvc is the service of change orders: it creates, reads,
// lists and closes a change order for a caller, and expires the idle ones.
// It checks the actions of the caller on each unit, the rules of agents and
// the author, builds the audit entries, and calls the store, which appends
// the entries in the transaction of its write. The ports stay in package
// changeorder.
//
// The service does not rely on the HTTP handler: it checks each action again
// at the point of use.
package changeordersvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrMissingDependency reports a Config without a required dependency.
var ErrMissingDependency = errors.New("missing dependency")

// maxUnitIDLength bounds a unit ID of a request. A longer value is no unit
// ID.
const maxUnitIDLength = 128

// Namespaces reads the namespaces of the installation. The namespace service
// implements it.
type Namespaces interface {
	// Get returns the namespace name, or namespace.ErrNotFound.
	Get(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// Units finds a live unit by its stable ID. The inventory reader implements
// it.
type Units interface {
	// GetUnit returns the live unit with the stable ID unitID, or
	// coreinventory.ErrUnitNotFound.
	GetUnit(ctx context.Context, unitID string) (coreinventory.Entry, error)
}

// People finds the stored principal of a caller.
type People interface {
	// GetPrincipalBySubject returns the principal that exists with the
	// subject, or principal.ErrNotFound.
	GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error)
}

// Denials writes the audit entry of a refusal of the service: the action,
// the object and the outcome denied. The server gives the same writer as the
// HTTP adapters, so the entry has the same shape and the same bound.
type Denials interface {
	// Deny writes the entry of the refusal of action on obj for p. reason
	// says why, in a short sentence with no text of the request.
	Deny(ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object, reason string)
	// Undecided writes the entry of a check of action on obj for p that failed
	// with err, which is not a refusal. The writer gives the reason from the
	// class of err, so an outage reads the same in each API. The entry never
	// holds the text of err.
	Undecided(ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object, err error)
}

// Config holds the dependencies of a Service. Each field except Now and
// Logger is required.
type Config struct {
	Store      changeorder.Store
	Namespaces Namespaces
	Units      Units
	People     People
	Authorizer identity.Authorizer
	Denials    Denials
	// Now is the clock. Nil means time.Now.
	Now    func() time.Time
	Logger *slog.Logger
}

// Service is the service of change orders.
type Service struct {
	store      changeorder.Store
	namespaces Namespaces
	units      Units
	people     People
	authz      identity.Authorizer
	denials    Denials
	now        func() time.Time
	logger     *slog.Logger
}

// NewService returns the Service of cfg, or ErrMissingDependency.
func NewService(cfg Config) (*Service, error) {
	switch {
	case cfg.Store == nil:
		return nil, fmt.Errorf("%w: change order store", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return nil, fmt.Errorf("%w: namespaces", ErrMissingDependency)
	case cfg.Units == nil:
		return nil, fmt.Errorf("%w: units", ErrMissingDependency)
	case cfg.People == nil:
		return nil, fmt.Errorf("%w: people", ErrMissingDependency)
	case cfg.Authorizer == nil:
		return nil, fmt.Errorf("%w: authorizer", ErrMissingDependency)
	case cfg.Denials == nil:
		return nil, fmt.Errorf("%w: denials", ErrMissingDependency)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &Service{
		store: cfg.Store, namespaces: cfg.Namespaces, units: cfg.Units, people: cfg.People,
		authz: cfg.Authorizer, denials: cfg.Denials, now: now, logger: logger,
	}, nil
}

// CreateInput holds the fields of a create request.
type CreateInput struct {
	// Title has 1 to changeorder.MaxTitle characters.
	Title string
	// Description has at most changeorder.MaxDescription bytes.
	Description string
	// Units holds the stable IDs of 1 to changeorder.MaxUnits units of the
	// namespace.
	Units []string
}

// CloseInput holds the fields of a close request.
type CloseInput struct {
	// Reason says why the author closes the change order. It goes to the
	// audit log.
	Reason string
	// Version is the version of the change order that the author read.
	Version int64
}

// ListResult is one page of a list for one caller.
type ListResult struct {
	// Orders holds the change orders of the page that the caller can read on
	// each unit.
	Orders []changeorder.Order
	// NextPageToken reads the next page, or is empty on the last page.
	NextPageToken string
	// LeftOut counts the change orders of the page that the caller cannot
	// read.
	LeftOut int
}

// The reasons of the denial entries of the service.
const (
	reasonNoAction  = "the caller has no grant of the action on the object"
	reasonAgent     = "an agent cannot do this on a change order"
	reasonNotAuthor = "the caller is not an author of the change order"
	reasonNoRecord  = "the caller has no stored principal"
)

// UnitNotUsable returns the one error of the unit at index i of a create
// that is unknown, of another namespace, deleted, or that the caller cannot
// read with changeorder:read. The HTTP handler answers the same error, so the
// answer never tells which case it is.
func UnitNotUsable(i int) error {
	return fmt.Errorf("%w: units[%d] is not a unit of this namespace that you can read", changeorder.ErrInvalid, i)
}

// inScope reports whether scope holds each unit of o. A unit that the scope
// holds only through a collection is not in it: identity.Scope.Contains
// fails closed for it.
func inScope(scope identity.Scope, o changeorder.Order) bool {
	units := o.Current().Units()
	if len(units) == 0 {
		return false
	}

	for i := range units {
		if !scope.Contains(units[i]) {
			return false
		}
	}

	return true
}

// checkReason checks a close reason: a reason that is not empty, that the
// audit log takes as the reason of an entry, and that the domain takes. It
// refuses a reason and does not change it.
func checkReason(reason string) error {
	if reason == "" {
		return changeorder.ErrReasonRequired
	}

	if err := audit.ValidateReason(reason); err != nil {
		return fmt.Errorf("%w: reason: at most %d characters on one line, with no control or hidden character",
			changeorder.ErrInvalid, audit.MaxReasonLen)
	}

	return nil
}

// Create creates a change order in planning with revision 1 in the namespace
// ns for p. It checks, in this order: the fields, the namespace, the stored
// principal of p, the agent rule, changeorder:read on each unit, and then
// changeorder:author on each unit. A unit that is unknown, of another
// namespace, or that p cannot read gives changeorder.ErrInvalid with the same
// message and its index, so a create never tells that a unit exists. A
// missing changeorder:author gives an error that wraps identity.ErrDenied and
// names the action. The store appends the audit entry in the transaction of
// the create.
func (s *Service) Create(
	ctx context.Context, p identity.Principal, ns namespace.Name, in CreateInput,
) (changeorder.Order, error) {
	if len(in.Units) == 0 || len(in.Units) > changeorder.MaxUnits {
		return changeorder.Order{}, fmt.Errorf("%w: units: %d units, want 1 to %d",
			changeorder.ErrInvalid, len(in.Units), changeorder.MaxUnits)
	}

	n, err := s.readNamespace(ctx, p, ns, namespace.ErrNotFound)
	if err != nil {
		return changeorder.Order{}, err
	}

	nsObj := identity.NamespaceObject(n.Name)

	actor, err := s.actor(ctx, p)
	if errors.Is(err, principal.ErrNotFound) {
		s.denials.Deny(ctx, p, identity.ActionChangeOrderAuthor, nsObj, reasonNoRecord)

		return changeorder.Order{}, fmt.Errorf(
			"%w: creator: the caller has no stored principal",
			changeorder.ErrInvalid,
		)
	}

	if err != nil {
		return changeorder.Order{}, err
	}

	if err = changeorder.CheckAgent(changeorder.MethodCreate, actor); err != nil {
		s.denials.Deny(ctx, p, identity.ActionChangeOrderAuthor, nsObj, reasonAgent)

		return changeorder.Order{}, err
	}

	units, err := s.readableUnits(ctx, p, n.Name, in.Units)
	if err != nil {
		return changeorder.Order{}, err
	}

	if authErr := s.authorizeEach(ctx, p, identity.ActionChangeOrderAuthor, units); authErr != nil {
		return changeorder.Order{}, authErr
	}

	o, err := changeorder.NewOrder(changeorder.Input{
		Namespace: n.Name, Title: in.Title, Description: in.Description, Creator: actor, Units: units,
	}, s.now())
	if err != nil {
		return changeorder.Order{}, err
	}

	entry := s.createEntry(ctx, p, actor, o)

	out, err := s.store.CreateChangeOrder(ctx, o,
		changeorder.Fenced{Fence: n.Fence(), Entries: []audit.Entry{entry}})
	if err != nil {
		return changeorder.Order{}, fmt.Errorf("create change order: %w", err)
	}

	return out, nil
}

// Get returns the change order id of the namespace ns for p. An ID that is
// not valid, an unknown ID, a change order of another namespace, and a change
// order with a unit that p cannot read with changeorder:read give
// changeorder.ErrNotFound alike.
func (s *Service) Get(
	ctx context.Context, p identity.Principal, ns namespace.Name, id changeorder.ID,
) (changeorder.Order, error) {
	_, o, err := s.readable(ctx, p, ns, id)
	if err != nil {
		return changeorder.Order{}, err
	}

	return o, nil
}

// List returns one page of the change orders of q.Namespace that p can read
// with changeorder:read on each unit, and counts the others in LeftOut. The
// store pages, so a page can hold fewer items than its size. A unit filter
// on a unit that p cannot read gives an empty result with LeftOut 0 and no
// next page token, and writes one denial entry, so the count never tells
// that change orders of that unit exist.
func (s *Service) List(ctx context.Context, p identity.Principal, q changeorder.Filter) (ListResult, error) {
	empty := ListResult{Orders: []changeorder.Order{}, NextPageToken: "", LeftOut: 0}

	if _, err := q.Check(); err != nil {
		return empty, err
	}

	n, err := s.readNamespace(ctx, p, q.Namespace, namespace.ErrNotFound)
	if err != nil {
		return empty, err
	}

	if q.Unit != "" {
		readable, unitErr := s.unitFilterReadable(ctx, p, n.Name, q.Unit)
		if unitErr != nil || !readable {
			return empty, unitErr
		}
	}

	page, err := s.store.ListChangeOrders(ctx, q)
	if err != nil {
		return empty, fmt.Errorf("list change orders: %w", err)
	}

	orders, err := s.readableOrders(ctx, p, n.Name, page.Orders)
	if err != nil {
		return empty, err
	}

	return ListResult{
		Orders: orders, NextPageToken: page.NextPageToken, LeftOut: len(page.Orders) - len(orders),
	}, nil
}

// Close ends the change order id of the namespace ns closed for p with the
// reason, when its version is version. It checks namespace:read and
// changeorder:read on each unit (a refusal gives changeorder.ErrNotFound),
// the stored principal of p, the agent rule, changeorder:author on each unit
// (a refusal wraps identity.ErrDenied), the reason, and the author, before
// the store runs. The store appends the audit entry in the transaction of the
// close.
func (s *Service) Close(
	ctx context.Context, p identity.Principal, ns namespace.Name, id changeorder.ID, in CloseInput,
) (changeorder.Order, error) {
	reason, version := in.Reason, in.Version

	n, o, err := s.readable(ctx, p, ns, id)
	if err != nil {
		return changeorder.Order{}, err
	}

	nsObj := identity.NamespaceObject(n.Name)

	actor, err := s.actor(ctx, p)
	if errors.Is(err, principal.ErrNotFound) {
		s.denials.Deny(ctx, p, identity.ActionChangeOrderAuthor, nsObj, reasonNoRecord)

		return changeorder.Order{}, fmt.Errorf("%w: the caller has no stored principal", changeorder.ErrNotAuthor)
	}

	if err != nil {
		return changeorder.Order{}, err
	}

	if err = changeorder.CheckAgent(changeorder.MethodClose, actor); err != nil {
		s.denials.Deny(ctx, p, identity.ActionChangeOrderAuthor, nsObj, reasonAgent)

		return changeorder.Order{}, err
	}

	if authErr := s.authorizeEach(ctx, p, identity.ActionChangeOrderAuthor, o.Current().Units()); authErr != nil {
		return changeorder.Order{}, authErr
	}

	if reasonErr := checkReason(reason); reasonErr != nil {
		return changeorder.Order{}, reasonErr
	}

	closure := changeorder.Closure{By: actor, Reason: reason, At: s.now()}

	// The domain value decides the author, the reason and the state before
	// the store runs, so a refusal writes its denial entry here. The store
	// runs the same checks again in its transaction.
	if _, err = o.Close(closure); err != nil {
		if errors.Is(err, changeorder.ErrNotAuthor) {
			s.denials.Deny(ctx, p, identity.ActionChangeOrderAuthor, nsObj, reasonNotAuthor)
		}

		return changeorder.Order{}, err
	}

	if o.Version() != version {
		return changeorder.Order{}, fmt.Errorf(
			"%w: version %d, current %d",
			changeorder.ErrConflict,
			version,
			o.Version(),
		)
	}

	entry := s.closeEntry(ctx, p, actor, o, reason)

	out, err := s.store.CloseChangeOrder(ctx, id, closure, version,
		changeorder.Fenced{Fence: n.Fence(), Entries: []audit.Entry{entry}})
	if err != nil {
		return changeorder.Order{}, fmt.Errorf("close change order: %w", err)
	}

	return out, nil
}

// PrincipalID returns the stable ID of the stored principal of p, or "" for
// a caller with no stored principal. The HTTP handler keys the
// Idempotency-Key of a caller by it, so a new principal with the same subject
// cannot replay an answer.
func (s *Service) PrincipalID(ctx context.Context, p identity.Principal) string {
	a, err := s.actor(ctx, p)
	if err != nil {
		return ""
	}

	return a.PrincipalID
}

// readableUnits resolves each unit ID to its unit reference in ns, and
// checks changeorder:read on each one, in the order of the IDs. It stops at
// the first unit that fails.
func (s *Service) readableUnits(
	ctx context.Context, p identity.Principal, ns namespace.Name, ids []string,
) ([]identity.Object, error) {
	units := make([]identity.Object, 0, len(ids))

	for i, id := range ids {
		obj, found, err := s.resolveUnit(ctx, ns, id)
		if err != nil {
			return nil, err
		}

		if !found {
			// The ID names no live unit of ns. A unit that the caller
			// cannot read gives the same answer, below.
			return nil, UnitNotUsable(i)
		}

		err = s.authz.Authorize(ctx, p, identity.ActionChangeOrderRead, obj)
		if errors.Is(err, identity.ErrDenied) {
			s.denials.Deny(ctx, p, identity.ActionChangeOrderRead, obj, reasonNoAction)

			return nil, UnitNotUsable(i)
		}

		if err != nil {
			s.denials.Undecided(ctx, p, identity.ActionChangeOrderRead, obj, err)

			return nil, fmt.Errorf("authorize %s: %w", identity.ActionChangeOrderRead, err)
		}

		units = append(units, obj)
	}

	return units, nil
}

// resolveUnit returns the unit reference of the live unit id of ns, with its
// stable ID, and true. It returns false, and no error, for an ID that is not
// valid, an unknown unit, a deleted unit, a unit of another namespace and a
// unit with no valid reference.
func (s *Service) resolveUnit(ctx context.Context, ns namespace.Name, id string) (identity.Object, bool, error) {
	if !ident.Valid(id, maxUnitIDLength) {
		return identity.Object{}, false, nil
	}

	entry, err := s.units.GetUnit(ctx, id)
	if errors.Is(err, coreinventory.ErrUnitNotFound) {
		return identity.Object{}, false, nil
	}

	if err != nil {
		return identity.Object{}, false, fmt.Errorf("get unit: %w", err)
	}

	// Defense in depth: the unit ID is unique in the installation, and the
	// store checks the namespace of each unit again in its transaction. This
	// check stays so that a unit of another namespace never joins a change
	// order of ns, whatever a reader gives back.
	if entry.Namespace != ns || entry.UnitID != id {
		return identity.Object{}, false, nil
	}

	// A unit with no valid reference is no unit of ns.
	obj, objErr := identity.UnitObject(entry.Tool, ns, entry.Name)

	return obj.WithUnitID(id), objErr == nil, nil
}

// readable reads the namespace and the change order id, and checks
// namespace:read and changeorder:read on each unit for p.
func (s *Service) readable(
	ctx context.Context, p identity.Principal, ns namespace.Name, id changeorder.ID,
) (namespace.Namespace, changeorder.Order, error) {
	n, err := s.readNamespace(ctx, p, ns, changeorder.ErrNotFound)
	if err != nil {
		return namespace.Namespace{}, changeorder.Order{}, err
	}

	if _, err = changeorder.ParseID(id.String()); err != nil {
		return namespace.Namespace{}, changeorder.Order{}, changeorder.ErrNotFound
	}

	o, err := s.store.GetChangeOrder(ctx, id)
	if err != nil {
		return namespace.Namespace{}, changeorder.Order{}, fmt.Errorf("get change order: %w", err)
	}

	// Defense in depth: the handler reads the change order of the path
	// namespace too. This check stays so that a change order of another
	// namespace never answers under ns, whatever the caller may read there.
	if o.Namespace() != n.Name || o.ID() != id {
		return namespace.Namespace{}, changeorder.Order{}, changeorder.ErrNotFound
	}

	units := o.Current().Units()
	for i := range units {
		u := units[i]

		err = s.authz.Authorize(ctx, p, identity.ActionChangeOrderRead, u)
		if errors.Is(err, identity.ErrDenied) {
			s.denials.Deny(ctx, p, identity.ActionChangeOrderRead, u, reasonNoAction)

			return namespace.Namespace{}, changeorder.Order{}, changeorder.ErrNotFound
		}

		if err != nil {
			s.denials.Undecided(ctx, p, identity.ActionChangeOrderRead, u, err)

			return namespace.Namespace{}, changeorder.Order{}, fmt.Errorf(
				"authorize %s: %w", identity.ActionChangeOrderRead, err,
			)
		}
	}

	return n, o, nil
}

// readNamespace returns the namespace ns after it checks namespace:read for
// p. An unknown namespace and a refusal give notFound.
func (s *Service) readNamespace(
	ctx context.Context, p identity.Principal, ns namespace.Name, notFound error,
) (namespace.Namespace, error) {
	if _, err := namespace.ParseName(ns.String()); err != nil {
		return namespace.Namespace{}, notFound
	}

	n, err := s.namespaces.Get(ctx, ns)
	if errors.Is(err, namespace.ErrNotFound) {
		return namespace.Namespace{}, notFound
	}

	if err != nil {
		return namespace.Namespace{}, fmt.Errorf("get namespace: %w", err)
	}

	// Defense in depth: the handler checks namespace:read before the service
	// runs. This check stays so that a new caller of the service cannot skip
	// it.
	obj := identity.NamespaceObject(n.Name)

	err = s.authz.Authorize(ctx, p, identity.ActionNamespaceRead, obj)
	if errors.Is(err, identity.ErrDenied) {
		s.denials.Deny(ctx, p, identity.ActionNamespaceRead, obj, reasonNoAction)

		return namespace.Namespace{}, notFound
	}

	if err != nil {
		s.denials.Undecided(ctx, p, identity.ActionNamespaceRead, obj, err)

		return namespace.Namespace{}, fmt.Errorf("authorize %s: %w", identity.ActionNamespaceRead, err)
	}

	return n, nil
}

// unitFilterReadable reports whether p can read the unit of a unit filter.
// A unit that is unknown, of another namespace, or that p cannot read gives
// false and writes one denial entry with the unit as its object when the
// unit exists in ns, or the namespace when it does not.
func (s *Service) unitFilterReadable(
	ctx context.Context, p identity.Principal, ns namespace.Name, unitID string,
) (bool, error) {
	obj, found, err := s.resolveUnit(ctx, ns, unitID)
	if err != nil {
		return false, err
	}

	if !found {
		s.denials.Deny(ctx, p, identity.ActionChangeOrderRead, identity.NamespaceObject(ns), reasonNoAction)

		return false, nil
	}

	err = s.authz.Authorize(ctx, p, identity.ActionChangeOrderRead, obj)
	if errors.Is(err, identity.ErrDenied) {
		s.denials.Deny(ctx, p, identity.ActionChangeOrderRead, obj, reasonNoAction)

		return false, nil
	}

	if err != nil {
		s.denials.Undecided(ctx, p, identity.ActionChangeOrderRead, obj, err)

		return false, fmt.Errorf("authorize %s: %w", identity.ActionChangeOrderRead, err)
	}

	return true, nil
}

// readableOrders returns the change orders of orders that p can read with
// changeorder:read on each unit, under the grants and the access limits.
func (s *Service) readableOrders(
	ctx context.Context, p identity.Principal, ns namespace.Name, orders []changeorder.Order,
) ([]changeorder.Order, error) {
	scope, err := s.authz.ListObjects(ctx, p, identity.ActionChangeOrderRead)
	if err != nil {
		return nil, fmt.Errorf("list the scope of %s: %w", identity.ActionChangeOrderRead, err)
	}

	out := make([]changeorder.Order, 0, len(orders))

	for i := range orders {
		// Defense in depth: the store lists the namespace of the filter.
		// This check stays so that a change order of another namespace never
		// answers under this one, whatever a store gives back.
		if orders[i].Namespace() != ns || !inScope(scope, orders[i]) {
			continue
		}

		free, err := s.unlimited(ctx, p, orders[i])
		if err != nil {
			return nil, err
		}

		if free {
			out = append(out, orders[i])
		}
	}

	return out, nil
}

// unlimited reports whether no access limit refuses p the read of a unit of o. The
// scope of the authorizer holds what the grants give, so the list asks for the limits of
// each unit. A limit that the server cannot read is an error, never an allow. A change
// order outlives the purge of its unit. The server has no facts of that unit, so it
// cannot answer a limit for it, and the list leaves out this change order only.
func (s *Service) unlimited(ctx context.Context, p identity.Principal, o changeorder.Order) (bool, error) {
	units := o.Current().Units()
	for i := range units {
		err := gate.ProbeLimits(ctx, s.authz, p, identity.ActionChangeOrderRead, units[i])
		if errors.Is(err, identity.ErrDenied) {
			return false, nil
		}

		if errors.Is(err, coreinventory.ErrNotFound) {
			s.logger.WarnContext(ctx, "the list leaves out a change order: a unit of it no longer exists",
				slog.String("change_order", string(o.ID())), slog.String("unit_id", units[i].UnitID()))

			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("the access limits of a change order: %w", err)
		}
	}

	return true, nil
}

// authorizeEach checks action on each unit for p, in order, and stops at the
// first refusal. A refusal writes one denial entry and wraps
// identity.ErrDenied with the action.
func (s *Service) authorizeEach(
	ctx context.Context, p identity.Principal, action identity.Action, units []identity.Object,
) error {
	// Defense in depth: a change order always holds 1 unit or more. This
	// check stays so that an empty list never passes with no check.
	if len(units) == 0 {
		return fmt.Errorf("%w: no unit to authorize", changeorder.ErrInvalid)
	}

	for i := range units {
		u := units[i]

		err := s.authz.Authorize(ctx, p, action, u)
		if err == nil {
			continue
		}

		if errors.Is(err, identity.ErrDenied) {
			s.denials.Deny(ctx, p, action, u, reasonNoAction)
		} else {
			s.denials.Undecided(ctx, p, action, u, err)
		}

		return fmt.Errorf("authorize %s: %w", action, err)
	}

	return nil
}

// actor returns the actor of p: the stable ID and the kind of its stored
// principal. A caller whose request is of the kind agent is an agent, also
// when its stored principal has another kind, so the agent rule fails closed.
// It returns principal.ErrNotFound for a caller with no stored principal.
func (s *Service) actor(ctx context.Context, p identity.Principal) (changeorder.Actor, error) {
	if p.Subject == "" {
		return changeorder.Actor{}, principal.ErrNotFound
	}

	rec, err := s.people.GetPrincipalBySubject(ctx, p.Subject)
	if err != nil {
		if errors.Is(err, principal.ErrNotFound) {
			return changeorder.Actor{}, principal.ErrNotFound
		}

		return changeorder.Actor{}, fmt.Errorf("read the principal of the caller: %w", err)
	}

	// Defense in depth: the store answers the principal of the subject. This
	// check stays so that a record of another subject never acts for p.
	if rec.Subject != p.Subject || rec.ID == "" {
		return changeorder.Actor{}, principal.ErrNotFound
	}

	kind := identity.Kind(rec.Kind)
	if p.Kind == identity.KindAgent {
		kind = identity.KindAgent
	}

	return changeorder.Actor{PrincipalID: rec.ID, Subject: rec.Subject, Kind: kind, Agent: ""}, nil
}
