package dustpan

import (
	"context"
	"errors"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

const (
	reasonDelayedUnit      = "the notification does not identify two live units"
	reasonDelayedInventory = "the inventory cannot decide"
	reasonDelayedPrincipal = "the principal service cannot decide"
	// A follows trigger stores graph unit IDs of at most 100 bytes.
	delayedIDLimit = 100
)

var errDelayedRead = errors.New("cannot check access to the notification")

// canReadDelayed keeps both units out of errors and denials. Use the server
// audit log until the namespace name and ID agree with the live namespace.
func (r *notifyReader) canReadDelayed(ctx context.Context, id string, n notify.Notification) (bool, error) {
	var who identity.Principal

	// The recorder skips an empty subject. Never copy a malformed ID into the log.
	who.Subject = principal.Ref("")

	scope := identity.ServerObject()
	refuse := func(reason string) (bool, error) {
		return r.refuseDelayed(ctx, who, scope, notify.ActionRead, reason)
	}

	if !principal.ValidID(id) {
		return refuse(reasonUnknownPrincipal)
	}

	who.Subject = id
	p, err := r.principals.GetPrincipal(ctx, id)

	switch {
	case errors.Is(err, principal.ErrNotFound):
		return refuse(reasonUnknownPrincipal)
	case err != nil:
		return refuse(reasonDelayedPrincipal)
	case p.ID != id || p.Validate() != nil:
		return refuse(reasonUnknownPrincipal)
	}

	who = principalIdentity(p)
	if !p.DisabledAt.IsZero() {
		return refuse(reasonDisabledPrincipal)
	}

	// Defense in depth: a restored grant must not extend a service
	// principal beyond its own namespace.
	if p.Namespace != "" && p.Namespace != n.Scope.Name() {
		return refuse(reasonNoGrant)
	}

	return r.delayedScope(ctx, who, n)
}

func (r *notifyReader) delayedScope(
	ctx context.Context, who identity.Principal, n notify.Notification,
) (bool, error) {
	scope := identity.ServerObject()
	refuse := func(reason string) (bool, error) {
		return r.refuseDelayed(ctx, who, scope, notify.ActionRead, reason)
	}

	if n.Scope.IsServer() || n.Scope.Name() == "" || n.Scope.Validate() != nil {
		return refuse(reasonNamespaceGone)
	}

	live, err := r.namespaces.Get(ctx, n.Scope.Name())

	switch {
	case errors.Is(err, namespace.ErrNotFound):
		return refuse(reasonNamespaceGone)
	case err != nil:
		return refuse(reasonNamespacePort)
	case live.ID != n.Scope.ID() || live.Name != n.Scope.Name():
		return refuse(reasonScopeIDMismatch)
	}

	scope = identity.NamespaceObject(live.Name)
	if ok, checkErr := r.allowDelayed(ctx, who, scope, scope, notify.ActionRead); !ok {
		return false, checkErr
	}

	return r.delayedUnits(ctx, who, scope, n)
}

// Defense in depth: a restored notification can bypass trigger validation.
// The old target name is a label. Authorize the live reference by ID.
// Do not look up the private source until the target check succeeds.
func (r *notifyReader) delayedUnits(
	ctx context.Context, who identity.Principal, scope identity.Object, n notify.Notification,
) (bool, error) {
	target, ok := parseUnit(n.Object)
	if !ok || target.Namespace() != scope.Namespace() {
		return r.refuseDelayed(ctx, who, scope, identity.ActionUnitRead, reasonDelayedUnit)
	}

	if allowed, err := r.delayedUnit(ctx, who, scope, n.ObjectID, target.Tool()); !allowed {
		return false, err
	}

	source := n.Attributes["sourceUnitId"]
	if source == n.ObjectID {
		return r.refuseDelayed(ctx, who, scope, identity.ActionUnitRead, reasonDelayedUnit)
	}

	return r.delayedUnit(ctx, who, scope, source, "")
}

func (r *notifyReader) delayedUnit(
	ctx context.Context, who identity.Principal, scope identity.Object, id, tool string,
) (bool, error) {
	refuse := func(reason string) (bool, error) {
		return r.refuseDelayed(ctx, who, scope, identity.ActionUnitRead, reason)
	}

	if !ident.Valid(id, delayedIDLimit) {
		return refuse(reasonDelayedUnit)
	}

	if r.units == nil {
		return refuse(reasonDelayedInventory)
	}

	e, err := r.units.GetUnit(ctx, id)

	switch {
	case errors.Is(err, inventory.ErrUnitNotFound):
		return refuse(reasonDelayedUnit)
	case err != nil:
		return refuse(reasonDelayedInventory)
	// Defense in depth: GetUnit searches by ID alone. Check the returned
	// identity even when the adapter promises a live row.
	case e.UnitID != id || e.Namespace != scope.Namespace() || (tool != "" && e.Tool != tool):
		return refuse(reasonDelayedUnit)
	}

	obj, err := identity.UnitObject(e.Tool, e.Namespace, e.Name)
	if err != nil {
		return refuse(reasonDelayedUnit)
	}

	return r.allowDelayed(ctx, who, scope, obj.WithUnitID(id), identity.ActionUnitRead)
}

func (r *notifyReader) allowDelayed(
	ctx context.Context, who identity.Principal, scope, obj identity.Object, action identity.Action,
) (bool, error) {
	err := r.authz.Authorize(ctx, who, action, obj)

	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, ipallow.ErrAddressNotAllowed):
		return r.refuseDelayed(ctx, who, scope, action, reasonAddress)
	case errors.Is(err, identity.ErrDenied):
		return r.refuseDelayed(ctx, who, scope, action, reasonNoGrant)
	default:
		return r.refuseDelayed(ctx, who, scope, action, reasonAuthorizer)
	}
}

func (r *notifyReader) refuseDelayed(
	ctx context.Context, who identity.Principal, scope identity.Object,
	action identity.Action, reason string,
) (bool, error) {
	if err := r.denials.Deny(ctx, who, action, scope, reason); err != nil {
		return false, errDelayedRead
	}

	// A dependency failure must stop this attempt. Do not return an error
	// that contains a principal, a unit or any text from a store.
	switch reason {
	case reasonDelayedPrincipal, reasonNamespacePort, reasonDelayedInventory, reasonAuthorizer:
		return false, errDelayedRead
	default:
		return false, nil
	}
}
