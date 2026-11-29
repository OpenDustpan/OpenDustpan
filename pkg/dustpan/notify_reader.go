package dustpan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// principalGetter reads the principal that a notification operation names.
// *principal.Service implements it.
type principalGetter interface {
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
}

// notifyReader is the production notify.Reader. It decides by the stable ID
// of the principal and by the object of the scope of the notification. The
// display name of the scope is never an authorization object: a namespace
// that was deleted and made again under the same name has a new ID, and its
// principal reaches none of the notifications of the old one.
type notifyReader struct {
	principals principalGetter
	authz      identity.Authorizer
	// denial records a refusal. A nil writer records nothing; the wiring
	// sets it to the audit store.
	denial notify.DenialWriter
}

// The reasons of a refusal of the reader.
const (
	reasonUnknownPrincipal  = "the principal of the notification is unknown"
	reasonDisabledPrincipal = "the principal of the notification is disabled"
	reasonScopeNameGone     = "the notification names a namespace that is gone"
	reasonNoGrant           = "the principal holds no grant for the action"
	reasonUnitScope         = "the unit of the notification is not in its namespace"
	reasonAuthorizer        = "the authorizer cannot decide"
)

var (
	// errRefused tells CanRead that check wrote the denial entry and refused.
	errRefused = errors.New("the reader refused the notification")
	// errNilPrincipalService reports the nil service that newNotifyReader
	// refuses.
	errNilPrincipalService = errors.New("notify reader: the principal service is nil")
	// errNilAuthorizer reports the nil authorizer that newNotifyReader
	// refuses.
	errNilAuthorizer = errors.New("notify reader: the authorizer is nil")
)

// newNotifyReader returns the reader over principals and authz. It returns
// an error when either argument is nil.
func newNotifyReader(principals *principal.Service, authz identity.Authorizer) (*notifyReader, error) {
	if principals == nil {
		return nil, errNilPrincipalService
	}

	if authz == nil {
		return nil, errNilAuthorizer
	}

	return &notifyReader{principals: principals, authz: authz, denial: nil}, nil
}

// CanRead implements notify.Reader. It reads the principal by its stable ID.
// An unknown or a disabled principal gives false and no error. For each
// action of notify.ScopeActions(n) it checks the object of the scope, and for
// a unit notification the read action of the unit. An authorizer answer that
// wraps identity.ErrDenied gives false and no error; any other error gives
// false and the error, so the caller sends nothing. Each refusal writes one
// denial entry.
func (r *notifyReader) CanRead(ctx context.Context, id string, n notify.Notification) (bool, error) {
	p, refused, err := r.readerPrincipal(ctx, id, n)
	if err != nil || refused {
		return false, err
	}

	who := identity.Principal{
		Subject: p.Subject, DisplayName: p.DisplayName, Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.Kind(p.Kind),
		Credential: identity.CredentialAccessToken, JobID: "",
	}

	object := scopeObject(n)

	// Defense in depth: the store keys the row by the scope ID and the
	// conformance case refuses a row of a namespace that is gone. This check
	// stays so that the display name, which String falls back to the ID, is
	// never an authorization object for a namespace row.
	if object.String() == "" {
		return false, r.deny(ctx, n, denial{
			actor: p.Subject, action: notify.ActionRead, object: n.Object, reason: reasonScopeNameGone,
		})
	}

	refused, err = r.checkScope(ctx, n, who, object)
	if err != nil || refused {
		return false, err
	}

	refused, err = r.checkUnit(ctx, n, who)
	if err != nil || refused {
		return false, err
	}

	return true, nil
}

// readerPrincipal reads the principal of id. It returns refused true after
// one denial entry for an unknown or a disabled principal.
func (r *notifyReader) readerPrincipal(
	ctx context.Context, id string, n notify.Notification,
) (principal.Principal, bool, error) {
	p, err := r.principals.GetPrincipal(ctx, id)

	switch {
	case errors.Is(err, principal.ErrNotFound):
		return principal.Principal{}, true, r.deny(ctx, n, denial{
			actor: id, action: notify.ActionRead, object: n.Object, reason: reasonUnknownPrincipal,
		})
	case err != nil:
		return principal.Principal{}, false, fmt.Errorf("read the principal %s: %w", id, err)
	case !p.DisabledAt.IsZero():
		return principal.Principal{}, true, r.deny(ctx, n, denial{
			actor: p.Subject, action: notify.ActionRead, object: n.Object, reason: reasonDisabledPrincipal,
		})
	default:
		return p, false, nil
	}
}

// checkScope authorizes every action of the scope of n.
func (r *notifyReader) checkScope(
	ctx context.Context, n notify.Notification, who identity.Principal, object identity.Object,
) (bool, error) {
	for _, action := range notify.ScopeActions(n) {
		err := r.check(ctx, n, who, identity.Action(action), object)

		switch {
		case errors.Is(err, errRefused):
			return true, nil
		case err != nil:
			return false, err
		default:
			// The action is allowed.
		}
	}

	return false, nil
}

// checkUnit authorizes the read action of a unit notification.
func (r *notifyReader) checkUnit(
	ctx context.Context, n notify.Notification, who identity.Principal,
) (bool, error) {
	unit, isUnit := parseUnit(n.Object)
	if !isUnit {
		return false, nil
	}

	if unit.Namespace() != n.Scope.Name() {
		denyErr := r.deny(ctx, n, denial{
			actor: who.Subject, action: string(identity.ActionUnitRead), object: n.Object, reason: reasonUnitScope,
		})
		if denyErr != nil {
			return false, denyErr
		}

		return true, nil
	}

	checkErr := r.check(ctx, n, who, identity.ActionUnitRead, unit)
	if errors.Is(checkErr, errRefused) {
		return true, nil
	}

	return false, checkErr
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
	ctx context.Context, n notify.Notification, who identity.Principal, action identity.Action, object identity.Object,
) error {
	err := r.authz.Authorize(ctx, who, action, object)

	switch {
	case err == nil:
		return nil
	case errors.Is(err, identity.ErrDenied):
		denyErr := r.deny(ctx, n, denial{
			actor: who.Subject, action: string(action), object: object.String(), reason: reasonNoGrant,
		})
		if denyErr != nil {
			return denyErr
		}

		return errRefused
	default:
		denyErr := r.deny(ctx, n, denial{
			actor: who.Subject, action: string(action), object: object.String(), reason: reasonAuthorizer,
		})
		if denyErr != nil {
			return fmt.Errorf("%w: %w", err, denyErr)
		}

		return fmt.Errorf("authorize %s on %s: %w", action, object, err)
	}
}

// denial names one refused notification operation for its audit entry.
type denial struct {
	actor  string
	action string
	object string
	reason string
}

// deny writes the denial entry of a refused notification operation and
// returns its error, which the caller returns as its own.
func (r *notifyReader) deny(ctx context.Context, n notify.Notification, d denial) error {
	if r.denial == nil {
		return nil
	}

	object := d.object
	if object == "" {
		object = n.Scope.ID().String()
	}

	entry := notify.Denial{
		At:       time.Now().UTC(),
		Scope:    n.Scope,
		Actor:    d.actor,
		Action:   d.action,
		Object:   object,
		ObjectID: n.ObjectID,
		Reason:   d.reason,
	}.Entry()

	if err := r.denial(ctx, entry); err != nil {
		return fmt.Errorf("write denial entry: %w", err)
	}

	return nil
}

// scopeObject returns the authorization object of the scope of n: the
// installation for the server scope, and the namespace for a namespace
// scope. A namespace row whose namespace is gone has no name, and its object
// is empty.
func scopeObject(n notify.Notification) identity.Object {
	if n.Scope.IsServer() {
		return identity.ServerObject()
	}

	return identity.NamespaceObject(n.Scope.Name())
}
