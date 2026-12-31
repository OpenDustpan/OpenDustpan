// Package subscriptionsvc implements the use cases of notification
// subscriptions and of their deliveries for the HTTP adapter: create,
// replace, delete, read, read the history and send again. It adds the
// fence, the time, the IDs and the audit entry to the calls of
// notify.Subscriptions and notify.Deliveries.
package subscriptionsvc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// ErrMissingDependency reports a Config without a required port.
var ErrMissingDependency = errors.New("missing dependency")

// ErrSinkNotInNamespace reports a subscription that names a sink which the
// namespace does not hold. The text never says whether another namespace
// holds a sink of that ID.
var ErrSinkNotInNamespace = errors.New("the namespace holds no notification destination with this ID")

// ErrObjectNotInNamespace reports a filter entry that names a unit or a
// collection which the namespace does not hold: the ID is unknown, the entity
// is deleted, or it is in another namespace. The text never says which.
var ErrObjectNotInNamespace = errors.New("the namespace holds no unit or collection with this ID")

// ErrObjectNotReadable reports a filter entry that names a unit or a
// collection which the caller cannot read. The HTTP adapter answers it as
// ErrObjectNotInNamespace, so the answer does not tell that the entity exists.
var ErrObjectNotReadable = errors.New("the caller cannot read a unit or a collection of the filter")

// ErrNotRedeliverable reports a delivery that cannot be sent again now: it is
// pending, or its subscription no longer sends it.
var ErrNotRedeliverable = errors.New("the delivery cannot be sent again")

// ErrRedeliverTooSoon reports a delivery that stopped less than the retry
// policy waits, so a person cannot send it again yet. The error keeps the
// wait of the store in its chain.
var ErrRedeliverTooSoon = errors.New("the delivery stopped too recently")

// ErrRedeliverLimit reports a delivery that has no manual redeliveries left.
var ErrRedeliverLimit = errors.New("the delivery has no redeliveries left")

// MaxHistory is the most deliveries that one read of the history reaches. A
// page that would end after this count has no next page.
const MaxHistory = 1000

// ReasonPerson is the reason of a subscription that a person suspended.
const ReasonPerson = "a person suspended the subscription"

// Action names of the audit entries.
const (
	actionCreate    = "subscription:create"
	actionUpdate    = "subscription:update"
	actionDelete    = "subscription:delete"
	actionRedeliver = "delivery:redeliver"
)

// Namespaces reads the namespace that a write fences. namespace.Service
// implements it.
type Namespaces interface {
	Get(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
	WritableHere(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// Config holds the dependencies of a Service. All fields except Now are
// required.
type Config struct {
	Subscriptions notify.Subscriptions
	Deliveries    notify.Deliveries
	Namespaces    Namespaces
	// Objects reads the units and the collections that a filter names.
	Objects notify.FilterObjects
	// Authorizer decides whether a writer can name a unit or a collection in
	// a filter, and whether a reader sees its reference.
	Authorizer identity.Authorizer
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// Service implements the use cases of subscriptions and deliveries.
type Service struct {
	subs       notify.Subscriptions
	deliveries notify.Deliveries
	namespaces Namespaces
	objects    notify.FilterObjects
	authz      identity.Authorizer
	now        func() time.Time
}

// NewService returns a Service. It returns ErrMissingDependency when a port is
// missing.
func NewService(cfg Config) (*Service, error) {
	if cfg.Subscriptions == nil || cfg.Deliveries == nil || cfg.Namespaces == nil || cfg.Objects == nil ||
		cfg.Authorizer == nil {
		return nil, fmt.Errorf("%w: subscriptions, deliveries, namespaces, filter objects and authorizer",
			ErrMissingDependency)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &Service{
		subs: cfg.Subscriptions, deliveries: cfg.Deliveries, namespaces: cfg.Namespaces, objects: cfg.Objects,
		authz: cfg.Authorizer, now: now,
	}, nil
}

// Caller is the principal who calls a use case. PrincipalID is the stable ID
// of the stored principal record of the caller: a subscription keeps it as its
// creator, and the dispatcher reads the principal by it. By is the template of
// the audit entry: the caller fills where the request came from, and the
// service fills the action, the object and the time.
type Caller struct {
	Principal   identity.Principal
	PrincipalID string
	By          audit.Entry
}

// New describes a subscription to make. It starts active.
type New struct {
	Sink   string
	Filter notify.Filter
}

// Change describes a replace. Version is the version that the caller read. A
// suspended subscription becomes active when State is active: this is the
// resume of a person.
type Change struct {
	Version int64
	Sink    string
	Filter  notify.Filter
	State   notify.SubscriptionState
}

// Create makes a subscription in ns. It returns notify.ErrInvalid,
// ErrSinkNotInNamespace, ErrObjectNotInNamespace, ErrObjectNotReadable,
// namespace.ErrNotFound or
// namespace.ErrFenced.
func (s *Service) Create(ctx context.Context, c *Caller, ns namespace.Name, in New) (notify.Subscription, error) {
	scope, err := s.scope(ctx, ns)
	if err != nil {
		return notify.Subscription{}, err
	}

	filter, err := s.resolveFilter(ctx, c.Principal, scope, in.Filter)
	if err != nil {
		return notify.Subscription{}, fmt.Errorf("create subscription: %w", err)
	}

	sub := notify.Subscription{
		ID: ident.NewID(notify.SubscriptionIDPrefix), Scope: scope, Sink: in.Sink, Filter: filter,
		State: notify.SubscriptionStateActive, Reason: "", CreatedBy: c.PrincipalID, Version: 0,
	}

	// Defense in depth: the store validates the subscription again, and the
	// handler checks the body. This check stays so that a refused write costs
	// no read of the sinks. The scope read above has to come first: the
	// subscription cannot carry a valid scope before the service resolves the
	// namespace ID.
	if err = sub.Validate(); err != nil {
		return notify.Subscription{}, fmt.Errorf("create subscription: %w", err)
	}

	checkErr := s.checkSink(ctx, scope, in.Sink)
	if checkErr != nil {
		return notify.Subscription{}, checkErr
	}

	fence, err := s.fence(ctx, ns)
	if err != nil {
		return notify.Subscription{}, err
	}

	if err = s.subs.PutSubscription(ctx, sub, fence, s.entry(c, ns, actionCreate, sub.ID)); err != nil {
		// A new subscription has no stored row, so a store that answers
		// notify.ErrNotFound says that the sink left the namespace after the check.
		if errors.Is(err, notify.ErrNotFound) {
			return notify.Subscription{}, fmt.Errorf("create subscription: %w", ErrSinkNotInNamespace)
		}

		return notify.Subscription{}, fmt.Errorf("create subscription: %w", err)
	}

	sub.Version = 1

	return sub, nil
}

// Replace changes the subscription id in ns. It returns notify.ErrNotFound,
// notify.ErrInvalid, notify.ErrConflict, ErrSinkNotInNamespace,
// ErrObjectNotInNamespace, ErrObjectNotReadable, namespace.ErrNotFound or
// namespace.ErrFenced.
func (s *Service) Replace(
	ctx context.Context, c *Caller, ns namespace.Name, id string, ch Change,
) (notify.Subscription, error) {
	old, err := s.storedOne(ctx, ns, id)
	if err != nil {
		return notify.Subscription{}, err
	}

	filter, err := s.resolveFilter(ctx, c.Principal, old.Scope, ch.Filter)
	if err != nil {
		return notify.Subscription{}, fmt.Errorf("replace subscription: %w", err)
	}

	next := old
	next.Version, next.Sink, next.Filter, next.State = ch.Version, ch.Sink, filter, ch.State
	next.CreatedBy = c.PrincipalID

	switch ch.State {
	case notify.SubscriptionStateActive:
		next.Reason = ""
	case notify.SubscriptionStateSuspended:
		next.Reason = old.Reason
		if old.State == notify.SubscriptionStateActive {
			next.Reason = ReasonPerson
		}
	default:
		return notify.Subscription{}, fmt.Errorf(
			"replace subscription: %w: unknown state %q",
			notify.ErrInvalid,
			ch.State,
		)
	}

	// Defense in depth: see Create.
	if err = next.Validate(); err != nil {
		return notify.Subscription{}, fmt.Errorf("replace subscription: %w", err)
	}

	if sinkErr := s.checkSink(ctx, old.Scope, next.Sink); sinkErr != nil {
		return notify.Subscription{}, sinkErr
	}

	fence, err := s.fence(ctx, ns)
	if err != nil {
		return notify.Subscription{}, err
	}

	if err = s.subs.PutSubscription(ctx, next, fence, s.entry(c, ns, actionUpdate, id)); err != nil {
		return notify.Subscription{}, fmt.Errorf("replace subscription: %w", err)
	}

	next.Version++

	return next, nil
}

// Delete removes the subscription id in ns with its pending deliveries. It
// returns notify.ErrNotFound.
func (s *Service) Delete(ctx context.Context, c *Caller, ns namespace.Name, id string) error {
	fence, err := s.fence(ctx, ns)
	if err != nil {
		return err
	}

	if err = s.subs.DeleteSubscription(ctx, id, fence, s.entry(c, ns, actionDelete, id)); err != nil {
		return fmt.Errorf("delete subscription: %w", err)
	}

	return nil
}

// List returns the subscriptions of ns, ordered by ID, as viewer sees them:
// an object entry shows the current reference of its unit or collection only
// when viewer can read that unit or collection.
func (s *Service) List(
	ctx context.Context, viewer identity.Principal, ns namespace.Name,
) ([]notify.Subscription, error) {
	subs, err := s.stored(ctx, ns)
	if err != nil {
		return nil, err
	}

	for i := range subs {
		if subs[i].Filter, err = s.showFilter(ctx, viewer, subs[i].Scope, subs[i].Filter); err != nil {
			return nil, fmt.Errorf("list subscriptions: %w", err)
		}
	}

	return subs, nil
}

// Get returns the subscription id of ns as viewer sees it (see List), or
// notify.ErrNotFound.
func (s *Service) Get(
	ctx context.Context, viewer identity.Principal, ns namespace.Name, id string,
) (notify.Subscription, error) {
	sub, err := s.storedOne(ctx, ns, id)
	if err != nil {
		return notify.Subscription{}, err
	}

	if sub.Filter, err = s.showFilter(ctx, viewer, sub.Scope, sub.Filter); err != nil {
		return notify.Subscription{}, fmt.Errorf("get subscription %s: %w", id, err)
	}

	return sub, nil
}

// Page is one page of the history of a subscription. More says that a later
// page exists.
type Page struct {
	Deliveries []notify.Delivery
	More       bool
}

// HistoryRequest names one page of the history of a subscription. After is
// the last delivery of the page before, or nil for the first page. Size is
// the largest number of deliveries on the page.
type HistoryRequest struct {
	After *notify.DeliveryCursor
	Size  int
}

// History returns at most req.Size deliveries of the subscription id in ns,
// newest first, after req.After. A nil cursor starts at the newest delivery.
// It returns notify.ErrNotFound for a subscription that ns does not hold. A
// page that would reach past MaxHistory deliveries is cut at that count and
// has no next page. The position of the cursor comes from the store, never
// from the caller, so a cursor cannot reach past MaxHistory.
func (s *Service) History(
	ctx context.Context, ns namespace.Name, id string, req HistoryRequest,
) (Page, error) {
	sub, err := s.storedOne(ctx, ns, id)
	if err != nil {
		return Page{}, err
	}

	if req.Size <= 0 {
		return Page{Deliveries: nil, More: false}, nil
	}

	read := 0

	if req.After != nil {
		count, countErr := s.deliveries.CountBefore(ctx, sub.Scope, id, req.After, MaxHistory)
		if countErr != nil {
			return Page{}, fmt.Errorf("history of %s: %w", id, countErr)
		}

		if count >= MaxHistory {
			return Page{Deliveries: nil, More: false}, nil
		}

		read = count
	}

	size := min(req.Size, MaxHistory-read)

	// One more row than the page says whether a next page exists.
	all, err := s.deliveries.History(ctx, sub.Scope, id, req.After, size+1)
	if err != nil {
		return Page{}, fmt.Errorf("history of %s: %w", id, err)
	}

	more := len(all) > size && read+size < MaxHistory

	return Page{Deliveries: all[:min(size, len(all))], More: more}, nil
}

// Redeliver makes the stopped delivery id pending again. It returns
// notify.ErrNotFound, ErrNotRedeliverable, ErrRedeliverTooSoon,
// ErrRedeliverLimit, namespace.ErrNotFound or namespace.ErrFenced.
func (s *Service) Redeliver(
	ctx context.Context, c *Caller, ns namespace.Name, id string,
) (notify.Delivery, notify.Sink, error) {
	var (
		none   notify.Delivery
		noSink notify.Sink
	)

	fence, err := s.fence(ctx, ns)
	if err != nil {
		return none, noSink, err
	}

	d, sink, err := s.deliveries.Redeliver(ctx, id, s.now().UTC(), fence, s.entry(c, ns, actionRedeliver, id))
	switch {
	case errors.Is(err, notify.ErrRedeliverLimit):
		// The adapter records this refusal through the denial limiter.
		return none, noSink, fmt.Errorf("redeliver %s: %w", id, errors.Join(ErrRedeliverLimit, err))
	case errors.Is(err, notify.ErrConflict):
		return none, noSink, fmt.Errorf("redeliver %s: %w", id, errors.Join(ErrNotRedeliverable, err))
	case errors.Is(err, notify.ErrTooSoon):
		return none, noSink, fmt.Errorf("redeliver %s: %w", id, errors.Join(ErrRedeliverTooSoon, err))
	case err != nil:
		return none, noSink, fmt.Errorf("redeliver %s: %w", id, err)
	default:
		return d, sink, nil
	}
}

// stored returns the stored subscriptions of ns, ordered by ID, with no
// reference read again.
func (s *Service) stored(ctx context.Context, ns namespace.Name) ([]notify.Subscription, error) {
	scope, err := s.scope(ctx, ns)
	if err != nil {
		return nil, err
	}

	subs, err := s.subs.Subscriptions(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("list subscriptions: %w", err)
	}

	return subs, nil
}

// storedOne returns the stored subscription id of ns, or notify.ErrNotFound.
func (s *Service) storedOne(ctx context.Context, ns namespace.Name, id string) (notify.Subscription, error) {
	subs, err := s.stored(ctx, ns)
	if err != nil {
		return notify.Subscription{}, err
	}

	for i := range subs {
		if subs[i].ID == id {
			return subs[i], nil
		}
	}

	return notify.Subscription{}, fmt.Errorf("get subscription %s: %w", id, notify.ErrNotFound)
}

// resolveFilter returns f with the reference of each unit entry and each
// collection entry of scope, read by its stable ID. It returns notify.ErrInvalid
// for a filter that Filter.Validate refuses, ErrObjectNotInNamespace for an
// entry whose ID the namespace of scope does not hold, and
// ErrObjectNotReadable for an entry whose unit or collection who cannot read.
// The reference of the caller never stays: only the store gives it.
//
// Defense in depth: the handler builds each entry with notify.NewObjectEntry,
// and the store reads each ID with the namespace ID of the scope. This check
// stays so that a new caller cannot store an ID of another namespace, or an ID
// of a unit that no longer exists.
func (s *Service) resolveFilter(
	ctx context.Context, who identity.Principal, scope notify.Scope, f notify.Filter,
) (notify.Filter, error) {
	if err := f.Validate(); err != nil {
		return notify.Filter{}, err
	}

	out := f
	out.Objects = make([]notify.ObjectEntry, 0, len(f.Objects))

	for _, e := range f.Objects {
		ref, err := s.reference(ctx, scope, e)
		if errors.Is(err, notify.ErrNotFound) {
			return notify.Filter{}, fmt.Errorf("filter %s entry %s: %w", e.Kind(), e.ID(), ErrObjectNotInNamespace)
		}

		if err != nil {
			return notify.Filter{}, err
		}

		readable, err := s.canRead(ctx, who, scope, e, ref)
		if err != nil {
			return notify.Filter{}, err
		}

		if !readable {
			return notify.Filter{}, fmt.Errorf("filter %s entry %s: %w", e.Kind(), e.ID(), ErrObjectNotReadable)
		}

		if e, err = e.WithReference(ref); err != nil {
			return notify.Filter{}, err
		}

		out.Objects = append(out.Objects, e)
	}

	if len(out.Objects) == 0 {
		out.Objects = nil
	}

	return out, nil
}

// showFilter returns f with the current reference of each entry, so a rename
// shows the new name. An entry whose unit or collection the namespace no
// longer holds is marked missing: it matches nothing. An entry whose unit or
// collection viewer cannot read shows no reference, also not the stored one.
// It writes to a copy of the entries, so the stored filter does not change.
func (s *Service) showFilter(
	ctx context.Context, viewer identity.Principal, scope notify.Scope, f notify.Filter,
) (notify.Filter, error) {
	f.Objects = slices.Clone(f.Objects)

	for i, e := range f.Objects {
		ref, err := s.reference(ctx, scope, e)
		if err == nil {
			var readable bool

			if readable, err = s.canRead(ctx, viewer, scope, e, ref); err == nil && !readable {
				ref = ""
			}
		}

		switch {
		case errors.Is(err, notify.ErrNotFound):
			f.Objects[i] = e.AsMissing()
		case err != nil:
			return notify.Filter{}, err
		default:
			shown, refErr := e.WithReference(ref)
			if refErr != nil {
				return notify.Filter{}, refErr
			}

			f.Objects[i] = shown
		}
	}

	return f, nil
}

// reference returns the reference of the entity of e in scope, or "" for a
// settings entry. It returns notify.ErrNotFound when the namespace holds no
// such entity.
func (s *Service) reference(ctx context.Context, scope notify.Scope, e notify.ObjectEntry) (string, error) {
	ref, err := s.objects.FilterReference(ctx, scope, e)
	if err != nil {
		return "", fmt.Errorf("read the %s entry %s: %w", e.Kind(), e.ID(), err)
	}

	return ref, nil
}

// canRead reports whether who can read the unit or the collection of the entry
// e, whose current reference in scope is ref: ActionUnitRead on the unit, or
// ActionCollectionRead on the collection, with the stable ID of the entry. A
// settings entry needs no more than the action of the route. A reference that
// does not parse as the object of the entry kind, or that names another
// namespace, gives false: the check fails closed. An authorizer error that is
// not a denial is returned.
//
// Defense in depth: the dispatcher checks that the creator can read each
// notification before it sends it. This check stays so that a filter never
// shows or stores the name of a unit or a collection that its writer or its
// reader cannot read, whatever the dispatcher does.
func (s *Service) canRead(
	ctx context.Context, who identity.Principal, scope notify.Scope, e notify.ObjectEntry, ref string,
) (bool, error) {
	if e.Kind() == notify.EntrySettings {
		return true, nil
	}

	action, obj, ok := entryObject(e, ref)
	if !ok || obj.Namespace() != scope.Name() {
		return false, nil
	}

	err := identity.Probe(ctx, s.authz, who, action, obj)

	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, identity.ErrDenied):
		return false, nil
	default:
		return false, fmt.Errorf("authorize the %s entry %s: %w", e.Kind(), e.ID(), err)
	}
}

// entryObject returns the read action and the object of the unit or the
// collection entry e, whose current reference is ref, with the stable ID of
// the entry. ok is false for a reference that does not parse as the object of
// the entry kind, and for any other kind.
func entryObject(e notify.ObjectEntry, ref string) (identity.Action, identity.Object, bool) {
	parsed, err := identity.ParseObject(ref)
	if err != nil {
		return "", identity.Object{}, false
	}

	switch {
	case e.Kind() == notify.EntryUnit && parsed.IsUnit():
		return identity.ActionUnitRead, parsed.WithUnitID(e.ID()), true
	case e.Kind() == notify.EntryCollection && parsed.IsCollection():
		return identity.ActionCollectionRead, parsed.WithCollectionID(e.ID()), true
	default:
		return "", identity.Object{}, false
	}
}

// checkSink returns ErrSinkNotInNamespace when ns holds no sink with the ID.
//
// Defense in depth: the store checks the scope of the sink in the transaction
// of the write. This check stays so that the refusal has its own error, and so
// that a store that skips its check cannot take a sink of another namespace
// from this service.
func (s *Service) checkSink(ctx context.Context, scope notify.Scope, sink string) error {
	all, err := s.subs.Sinks(ctx, scope)
	if err != nil {
		return fmt.Errorf("list sinks: %w", err)
	}

	for i := range all {
		if all[i].ID == sink {
			return nil
		}
	}

	return fmt.Errorf("subscription sink %s: %w", sink, ErrSinkNotInNamespace)
}

// scope reads the namespace ns and returns its scope: the stable ID is the
// key of each row, and the name is the label that a person reads. A
// namespace whose row carries no ID refuses here: no port method sees a
// scope without an ID, so no row of another namespace can take its place.
func (s *Service) scope(ctx context.Context, ns namespace.Name) (notify.Scope, error) {
	n, err := s.namespaces.Get(ctx, ns)
	if err != nil {
		return notify.Scope{}, fmt.Errorf("read namespace %s: %w", ns, err)
	}

	scope := notify.NewNamespaceScope(n.ID, n.Name)
	if err := scope.Validate(); err != nil {
		return notify.Scope{}, fmt.Errorf("read namespace %s: %w", ns, err)
	}

	return scope, nil
}

func (s *Service) fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error) {
	n, err := s.namespaces.WritableHere(ctx, ns)
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("read namespace %s: %w", ns, err)
	}

	return n.Fence(), nil
}

// entry makes the audit entry of one write. It names the object by ID and
// holds no filter text.
func (s *Service) entry(c *Caller, ns namespace.Name, action, id string) audit.Entry {
	e := c.By
	e.At = s.now().UTC()
	e.Namespace = ns
	e.Subject = c.Principal.Subject
	e.TokenID = c.Principal.TokenID
	e.Action = action
	e.Object = identity.NamespaceObject(ns).String()
	e.ObjectID = id
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess
	e.PrincipalKind = auditKind(c.Principal)

	return e
}

// auditKind returns the audit principal kind of p, or no kind for a kind that
// the audit log does not know.
func auditKind(p identity.Principal) string {
	switch p.Kind {
	case identity.KindPerson:
		return audit.PrincipalKindPerson
	case identity.KindService:
		return audit.PrincipalKindService
	case identity.KindWorkload:
		return audit.PrincipalKindWorkload
	case identity.KindAgent:
		return audit.PrincipalKindAgent
	default:
		return ""
	}
}
