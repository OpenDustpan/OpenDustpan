package dustpan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// principalGetter reads a principal by its stable ID: the one that a notification
// operation names, or the starter of a job.
// *principal.Service implements it.
type principalGetter interface {
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
}

// namespaceGetter reads the namespace that a notification names.
// *namespace.Service implements it.
type namespaceGetter interface {
	Get(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// denialWriter writes the audit entry of one refusal of the reader. The
// wiring of the reader adapts the shared denial limiter to this interface.
type denialWriter interface {
	Deny(ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object, reason string) error
}

// notifyReader is the production notify.Reader. It decides by the stable ID
// of the principal and by the live namespace of the scope of the notification.
// The display name is a label for people and the object of a grant, never the
// stored key of a notification.
type notifyReader struct {
	units      inventory.Reader
	principals principalGetter
	namespaces namespaceGetter
	authz      identity.Authorizer
	denials    denialWriter
}

// The reasons of a refusal of the reader.
const (
	reasonUnknownPrincipal  = "the principal of the notification is unknown"
	reasonDisabledPrincipal = "the principal of the notification is disabled"
	reasonNamespacePort     = "the namespace service cannot decide"
	reasonNamespaceGone     = "the notification names a namespace that is gone"
	reasonScopeIDMismatch   = "the scope ID is not the ID of the live namespace"
	reasonNoGrant           = "the principal holds no grant for the action"
	reasonAddress           = "an IP allowlist refuses the check, because the server has no client address"
	reasonUnitScope         = "the unit of the notification is not in its namespace"
	reasonUnitNoID          = "the notification has no ID of its unit"
	reasonLockObject        = "the notification of a lock names no object"
	reasonCollectionScope   = "the collection of the notification is not in its namespace"
	reasonCollectionNoID    = "the notification has no ID of its collection"
	reasonJobNoUnit         = "the notification of a job names no unit"
	reasonAuthorizer        = "the authorizer cannot decide"
)

var (
	// errRefused tells CanRead that check wrote the denial entry and refused.
	errRefused = errors.New("the reader refused the notification")
	// errRefusedAddress is errRefused for a refusal of an IP allowlist.
	errRefusedAddress = fmt.Errorf("%w: an IP allowlist refused the server", errRefused)
	// errNilPrincipalService reports the nil service that newNotifyReader
	// refuses.
	errNilPrincipalService = errors.New("notify reader: the principal service is nil")
	// errNilNamespaceGetter reports the nil namespace getter that
	// newNotifyReader refuses.
	errNilNamespaceGetter = errors.New("notify reader: the namespace getter is nil")
	// errNilAuthorizer reports the nil authorizer that newNotifyReader
	// refuses.
	errNilAuthorizer = errors.New("notify reader: the authorizer is nil")
	// errNilDenialWriter reports the nil denial writer that newNotifyReader
	// refuses.
	errNilDenialWriter = errors.New("notify reader: the denial writer is nil")
)

// newNotifyReader returns the reader over its four required ports. It returns
// an error when any argument is nil: a reader without a denial writer would
// record no refusal, and one without a namespace getter could authorize a
// scope whose ID is no longer live.
func newNotifyReader(
	principals *principal.Service, namespaces namespaceGetter, authz identity.Authorizer, denials denialWriter,
) (*notifyReader, error) {
	if principals == nil {
		return nil, errNilPrincipalService
	}

	if namespaces == nil {
		return nil, errNilNamespaceGetter
	}

	if authz == nil {
		return nil, errNilAuthorizer
	}

	if denials == nil {
		return nil, errNilDenialWriter
	}

	return &notifyReader{
		units:      nil,
		principals: principals, namespaces: namespaces, authz: authz, denials: denials,
	}, nil
}

// CanRead implements notify.Reader. It reads the principal by its stable ID.
// An unknown or a disabled principal gives false and no error. A namespace
// scope is read by its name before any authorizer call, and a scope whose ID
// differs from the live ID is refused. For each action of notify.ScopeActions
// it checks the object of the scope, for a unit notification each action of
// notify.UnitActions on the unit, and for a notification about a collection
// the read action on the collection. An authorizer answer that wraps identity.ErrDenied gives
// false and no error; any other error, and any error of the namespace getter
// or of the denial writer, gives false and the error, so the caller sends
// nothing. Each refusal writes one denial entry.
func (r *notifyReader) CanRead(ctx context.Context, id string, n notify.Notification) (bool, error) {
	if n.Type == "trigger.delivery-delayed" {
		return r.canReadDelayed(ctx, id, n)
	}

	who, live, err := r.readScope(ctx, id, n)
	if errors.Is(err, errRefused) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	refused, err := r.checkUnit(ctx, n, who, live.Name)
	if err != nil || refused {
		return false, err
	}

	err = r.checkCollection(ctx, n, who, live.Name)
	if errors.Is(err, errRefused) {
		return false, nil
	}

	return err == nil, err
}

// ScopeRefusal implements notify.Reader. It makes the checks of CanRead for a
// notification about the subscriptions of the scope, which needs the read
// action and the action to manage notifications (notify.ScopeActions).
func (r *notifyReader) ScopeRefusal(ctx context.Context, id string, scope notify.Scope) (string, error) {
	_, _, err := r.readScope(ctx, id, notify.Notification{
		ID: "", Type: notify.SubscriptionSuspended, Scope: scope, Object: notify.NotificationsObject(scope),
		ObjectID: "", Subject: "", Agent: "", Severity: notify.SeverityWarning, Summary: "", Links: nil,
		Attributes: nil, Recipients: nil, DedupeKey: "", At: time.Time{}, Sequence: 0,
	})

	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, errRefusedAddress):
		return notify.ReasonCreatorAddress, nil
	case errors.Is(err, errRefused):
		return notify.ReasonCreatorAccess, nil
	default:
		return "", err
	}
}

// readScope makes the checks of n that need no unit: the principal, the live
// namespace and each action on the scope. It returns errRefused after a refusal
// that wrote its denial entry.
func (r *notifyReader) readScope(
	ctx context.Context, id string, n notify.Notification,
) (identity.Principal, namespace.Namespace, error) {
	who, refused, err := r.readerPrincipal(ctx, id, n)
	if err == nil && refused {
		err = errRefused
	}

	if err != nil {
		return who, noNamespace(), err
	}

	live, refused, err := r.liveNamespace(ctx, who, n)
	if err == nil && refused {
		err = errRefused
	}

	if err != nil {
		return who, noNamespace(), err
	}

	return who, live, r.checkScope(ctx, n, who, scopeObject(n, live))
}

// readerPrincipal reads the principal of id. It returns refused true after
// one denial entry for an unknown or a disabled principal.
func (r *notifyReader) readerPrincipal(
	ctx context.Context, id string, n notify.Notification,
) (identity.Principal, bool, error) {
	p, err := r.principals.GetPrincipal(ctx, id)
	who := principalIdentity(p)
	who.Subject = id

	switch {
	case errors.Is(err, principal.ErrNotFound):
		return identity.Principal{}, true, r.deny(ctx, who, n, notify.ActionRead, reasonUnknownPrincipal)
	case err != nil:
		return identity.Principal{}, false, fmt.Errorf("read the principal %s: %w", id, err)
	case !p.DisabledAt.IsZero():
		who = principalIdentity(p)
		return identity.Principal{}, true, r.deny(ctx, who, n, notify.ActionRead, reasonDisabledPrincipal)
	default:
		return principalIdentity(p), false, nil
	}
}

// principalIdentity builds the authorization principal of p as the sign-in
// path does. Grants hold no right of an administrator from the principal
// record, so Admin and the temporary flags stay false.
func principalIdentity(p principal.Principal) identity.Principal {
	return identity.Principal{
		Subject: p.Subject, DisplayName: p.DisplayName, Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.Kind(p.Kind),
		Credential: identity.CredentialAccessToken, JobID: "",
	}
}

// liveNamespace reads the namespace that the name of the scope names and
// compares its ID with the ID that the notification carries. A namespace
// deleted and made again under the same name has a new ID, so a principal of
// the new namespace reaches none of the notifications of the old one.
//
// Defense in depth: the store keys every notification row by the ID and the
// route compares the ID again. This check stays so that a scope built by
// another caller cannot take the grants of a live namespace with the same
// name; it does not rely on the store or on the service that built the scope.
func (r *notifyReader) liveNamespace(
	ctx context.Context, who identity.Principal, n notify.Notification,
) (namespace.Namespace, bool, error) {
	if n.Scope.IsServer() {
		return noNamespace(), false, nil
	}

	ns, err := r.namespaces.Get(ctx, n.Scope.Name())

	switch {
	case errors.Is(err, namespace.ErrNotFound):
		return noNamespace(), true, r.deny(ctx, who, n, notify.ActionRead, reasonNamespaceGone)
	case err != nil:
		if denyErr := r.deny(ctx, who, n, notify.ActionRead, reasonNamespacePort); denyErr != nil {
			return noNamespace(), false, fmt.Errorf("get namespace %q: %w: %w", n.Scope.Name(), err, denyErr)
		}

		return noNamespace(), false, fmt.Errorf("get namespace %q: %w", n.Scope.Name(), err)
	case ns.ID != n.Scope.ID():
		return noNamespace(), true, r.deny(ctx, who, n, notify.ActionRead, reasonScopeIDMismatch)
	default:
		return ns, false, nil
	}
}

// checkScope authorizes every action of the scope of n. It returns the error of
// the first action that check does not allow.
func (r *notifyReader) checkScope(
	ctx context.Context, n notify.Notification, who identity.Principal, object identity.Object,
) error {
	for _, action := range notify.ScopeActions(n) {
		if err := r.check(ctx, who, n, identity.Action(action), object); err != nil {
			return err
		}
	}

	return nil
}

// checkUnit authorizes each action of notify.UnitActions on the unit of a unit
// notification. It refuses the notification of a job that names no unit: nothing
// then says whose jobs the principal must be able to read.
func (r *notifyReader) checkUnit(
	ctx context.Context, n notify.Notification, who identity.Principal, ns namespace.Name,
) (bool, error) {
	unit, isUnit := parseUnit(n.Object)
	if !isUnit && n.AboutJob() {
		return true, r.deny(ctx, who, n, identity.ActionJobRead, reasonJobNoUnit)
	}

	if !isUnit {
		return false, nil
	}

	if unit.Namespace() != ns {
		denyErr := r.deny(ctx, who, n, identity.ActionUnitRead, reasonUnitScope)
		if denyErr != nil {
			return false, denyErr
		}

		return true, nil
	}

	// The name in the notification is the name at the time of the event. A new
	// unit can have that name today, and its grants say nothing about the unit
	// of the event. So the check uses the stable ID, and it refuses a
	// notification that has none.
	if n.ObjectID == "" {
		return true, r.deny(ctx, who, n, identity.ActionUnitRead, reasonUnitNoID)
	}

	for _, action := range notify.UnitActions(n) {
		err := r.check(ctx, who, n, identity.Action(action), unit.WithUnitID(n.ObjectID))
		if errors.Is(err, errRefused) {
			return true, nil
		}

		if err != nil {
			return false, err
		}
	}

	return false, nil
}

// checkCollection authorizes the read action on the collection of a notification
// about a collection. It refuses the notification of a lock whose object is not
// a reference. It returns nil for any other notification, and errRefused after a
// refusal that wrote its denial entry.
func (r *notifyReader) checkCollection(
	ctx context.Context, n notify.Notification, who identity.Principal, ns namespace.Name,
) error {
	object, ok := parseObject(n.Object)

	var reason string

	switch {
	case !ok && n.Type == notify.LockHeldTooLong:
		// Defense in depth: the lock check refuses such an object too. This check
		// stays, because nothing then says what the principal must be able to read.
		reason = reasonLockObject
	case !object.IsCollection():
		return nil
	case object.Namespace() != ns:
		// Defense in depth: the lock check writes no notification about an object
		// of another namespace. This check stays, because the reader decides for
		// each stored notification.
		reason = reasonCollectionScope
	case n.ObjectID == "":
		// A new collection can have the name of a deleted one, and its grants say
		// nothing about the collection of the event. So the check uses the stable
		// ID, as for a unit.
		reason = reasonCollectionNoID
	default:
		return r.check(ctx, who, n, identity.ActionCollectionRead, object.WithCollectionID(n.ObjectID))
	}

	if err := r.deny(ctx, who, n, identity.ActionCollectionRead, reason); err != nil {
		return err
	}

	return errRefused
}

// parseObject returns the object of the reference s, and false when s is not the
// reference of an object, for example "notifications:acme".
func parseObject(s string) (identity.Object, bool) {
	object, err := identity.ParseObject(s)

	return object, err == nil
}

// parseUnit returns the unit object of object, and false when object is not
// the reference of a unit.
func parseUnit(object string) (identity.Object, bool) {
	unit, err := identity.ParseObject(object)
	if err != nil || !unit.IsUnit() {
		return identity.Object{}, false
	}

	return unit, true
}

// check authorizes action on object. It returns a refusal after one denial
// entry, and an error after one denial entry when the authorizer cannot
// decide.
func (r *notifyReader) check(
	ctx context.Context, who identity.Principal, n notify.Notification, action identity.Action, object identity.Object,
) error {
	err := r.authz.Authorize(ctx, who, action, object)

	switch {
	case err == nil:
		return nil
	case errors.Is(err, ipallow.ErrAddressNotAllowed):
		// This error also matches identity.ErrDenied, so this case is first. The
		// principal can hold the grant, so the entry names the allowlist.
		d := denial{action: action, object: object, reason: reasonAddress}
		if denyErr := r.writeDenial(ctx, who, n, d); denyErr != nil {
			return denyErr
		}

		return errRefusedAddress
	case errors.Is(err, identity.ErrDenied):
		d := denial{action: action, object: object, reason: reasonNoGrant}
		if denyErr := r.writeDenial(ctx, who, n, d); denyErr != nil {
			return denyErr
		}

		return errRefused
	default:
		d := denial{action: action, object: object, reason: reasonAuthorizer}
		if denyErr := r.writeDenial(ctx, who, n, d); denyErr != nil {
			return fmt.Errorf("%w: %w", err, denyErr)
		}

		return fmt.Errorf("authorize %s on %s: %w", action, object, err)
	}
}

// deny writes one denial entry whose object is the notification itself. The
// reader uses it before it has resolved the object of an action.
func (r *notifyReader) deny(
	ctx context.Context, who identity.Principal, n notify.Notification, action identity.Action, reason string,
) error {
	object, err := identity.ParseObject(n.Object)
	if err != nil {
		object = notificationObject(n)
	}

	return r.writeDenial(ctx, who, n, denial{action: action, object: object, reason: reason})
}

// denial names one refused operation of the reader.
type denial struct {
	action identity.Action
	object identity.Object
	reason string
}

// writeDenial writes one denial entry through the denial writer and returns
// its error, which the caller returns as its own.
func (r *notifyReader) writeDenial(
	ctx context.Context, who identity.Principal, n notify.Notification, d denial,
) error {
	object := d.object
	if object.String() == "" {
		object = notificationObject(n)
	}

	if err := r.denials.Deny(ctx, who, d.action, object, d.reason); err != nil {
		return fmt.Errorf("write denial entry: %w", err)
	}

	return nil
}

// notificationObject returns the object of n when no action object was
// resolved. The server scope has its own object; a namespace scope uses the
// name that the notification carries as a label.
func notificationObject(n notify.Notification) identity.Object {
	if n.Scope.IsServer() {
		return identity.ServerObject()
	}

	return identity.NamespaceObject(n.Scope.Name())
}

// noNamespace is the empty result of a scope that needs no namespace.
func noNamespace() namespace.Namespace {
	return namespace.Namespace{
		CreatedAt: time.Time{}, ID: "", Name: "", PrimaryInstallation: "", FailoverVersion: 0,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
}

// scopeObject returns the authorization object of the scope of n: the
// installation for the server scope, and the live name of the namespace for
// a namespace scope. The ID of the scope is never an authorization object.
func scopeObject(n notify.Notification, live namespace.Namespace) identity.Object {
	if n.Scope.IsServer() {
		return identity.ServerObject()
	}

	return identity.NamespaceObject(live.Name)
}
