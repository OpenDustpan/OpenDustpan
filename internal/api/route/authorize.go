package route

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Checks are the checks that AuthorizeObject runs on one object of a route.
type Checks struct {
	// Namespace is the namespace object of the object that is checked. The
	// read of the namespace comes first.
	Namespace identity.Object
	// Reads are the read actions on the object. A refused read answers
	// NotFound.
	Reads []identity.Action
	// Actions are the other actions on the object. A refused action answers
	// its refusal.
	Actions []identity.Action
	// NotFound is the answer of a refused read, so that a caller without read
	// gets the answer of an unknown object. Each API passes its own not-found
	// error, which its error writer answers with its own code.
	NotFound error
	// RequireAction refuses an empty Actions list with errNoAction, which
	// answers 500, so that a route with no action never serves. Defense in
	// depth: the route test of each API refuses such a row too; this check
	// stays so that a caller that skips the route test fails closed.
	RequireAction bool
}

// AuthorizeObject checks the declared actions of a route for p on obj, at the
// point of use. It runs three groups of checks, in this order, and returns the
// first refusal:
//
//  1. read on c.Namespace;
//  2. each action of c.Reads on obj;
//  3. each action of c.Actions on obj.
//
// A refused read answers c.NotFound. A refused read on an address that the IP
// allowlist of the namespace refuses answers that refusal, which is 403, as on
// the other routes of the namespace. A refused action answers the refusal of
// the authorizer, wrapped with its action name.
//
// The helper does not change ctx or r. Each caller passes the context that it
// has at this point, so the checks see the same values as before the helper.
//
// Defense in depth: the caller checks the object before it calls the helper,
// and the route test of each API checks that each route declares its actions.
// The helper runs the checks anyway, for a caller that skips either one.
func (g Guard) AuthorizeObject(
	ctx context.Context,
	r *http.Request,
	p identity.Principal,
	obj identity.Object,
	c Checks,
) error {
	nsRead := identity.ActionNamespaceRead

	err := readRefusal(nsRead, g.Refusals.Authorize(ctx, r, p, nsRead, c.Namespace), c.NotFound)
	if err != nil {
		return err
	}

	return g.AuthorizeUnit(ctx, r, p, obj, c)
}

// AuthorizeUnit is AuthorizeObject without the read on c.Namespace. It is for a job
// token, which can read the unit of its job and no namespace. The caller first
// makes sure that the request names only what that token may know.
func (g Guard) AuthorizeUnit(
	ctx context.Context,
	r *http.Request,
	p identity.Principal,
	obj identity.Object,
	c Checks,
) error {
	var err error

	for _, action := range c.Reads {
		err = readRefusal(action, g.Refusals.Authorize(ctx, r, p, action, obj), c.NotFound)
		if err != nil {
			return err
		}
	}

	if c.RequireAction && len(c.Actions) == 0 {
		return errNoAction
	}

	for _, action := range c.Actions {
		if err = g.Refusals.Authorize(ctx, r, p, action, obj); err != nil {
			return fmt.Errorf("authorize %s: %w", action, err)
		}
	}

	return nil
}

// readRefusal maps the result of a read check. A refusal is notFound, except
// the refusal of an address that the IP allowlist refuses: that one keeps its
// own 403 code, and it names no object, so it does not tell whether the object
// exists. Any other error is wrapped with its action name. A denied read with
// no notFound answer keeps its denial: the read never passes when the caller
// forgot to set Checks.NotFound.
func readRefusal(action identity.Action, err, notFound error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ipallow.ErrAddressNotAllowed):
		return fmt.Errorf("authorize %s: %w", action, err)
	case errors.Is(err, identity.ErrDenied) && notFound != nil:
		return notFound
	default:
		return fmt.Errorf("authorize %s: %w", action, err)
	}
}

// CheckAddress refuses a client address that is outside the IP allowlist of
// the namespace in the path, before the resolver reads the target. The answer
// is the same 403 for a name that exists and for a name that does not exist,
// so it does not tell whether a namespace, a unit or another object exists.
// A request with no namespace in the path, or with a name that no namespace
// can have, continues: the resolver answers it.
//
// It runs two checks. First, Addresses checks the address with no policy, so
// that a principal without read on the namespace, for example one with a
// grant on a collection or a unit only, gets the same refusal. Then the
// authorizer decides read on the namespace: a policy refusal continues, so
// that the check of the route records it once. An address refusal and an
// error stop the request here, with one audit entry. Decide writes no entry,
// so this check records the refusal itself.
//
// Enforce calls it for its routes. An API with an enforcement wrapper of its
// own calls it after the sign-in and before its first lookup.
//
// Defense in depth: the authorizer checks the allowlist again on every action
// of the route, on the found object. This check stays so that the order of
// the lookup never decides the answer.
func (g Guard) CheckAddress(ctx context.Context, r *http.Request, p identity.Principal) error {
	name, parseErr := namespace.ParseName(r.PathValue("namespace"))
	if parseErr == nil {
		return g.CheckNamespaceAddress(ctx, r, p, name)
	}

	return nil
}

// CheckNamespaceAddress is the address check of CheckAddress for the namespace
// name. A route that takes its namespace from the query calls it before it
// asks the policy about the object.
func (g Guard) CheckNamespaceAddress(
	ctx context.Context, r *http.Request, p identity.Principal, name namespace.Name,
) error {
	action := identity.ActionNamespaceRead
	obj := identity.NamespaceObject(name)

	if g.Addresses != nil {
		if err := g.Addresses.CheckAddress(ctx, name); err != nil {
			g.Refusals.Record(ctx, r, p, refusal.Denial{
				Action: action, Object: obj, Reason: refusal.ReasonFor(err), ReasonWithin: nil, Window: 0,
			})

			return fmt.Errorf("check address: %w", err)
		}
	}

	// Defense in depth: the address check above asks no policy. This
	// decision stays so that a guard with no Addresses still refuses an
	// address that the allowlist gate of the authorizer refuses.
	err := g.Refusals.Decide(ctx, p, action, obj)
	if err == nil || (errors.Is(err, identity.ErrDenied) && !errors.Is(err, ipallow.ErrAddressNotAllowed)) {
		return nil
	}

	g.Refusals.Record(ctx, r, p, refusal.Denial{
		Action: action, Object: obj, Reason: refusal.ReasonFor(err), ReasonWithin: nil, Window: 0,
	})

	return fmt.Errorf("authorize %s: %w", action, err)
}
