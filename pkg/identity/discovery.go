package identity

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrGrantsNotNamed reports an Authorizer that cannot name its grants, for
// example an Authorizer of an embedder that keeps none.
var ErrGrantsNotNamed = errors.New("identity: the authorizer does not name its grants")

// discoveryNamer is an Authorizer that names the grant which lets a principal
// discover a namespace.
type discoveryNamer interface {
	// DiscoveryGrantID returns the stable ID of one grant on a collection or on
	// a unit in ns that lets p discover ns, and the empty string when no such
	// grant exists. It returns an error that wraps ErrGrantsNotNamed when the
	// Authorizer names no grants, and any other error when the check failed.
	DiscoveryGrantID(ctx context.Context, p Principal, ns namespace.Name) (string, error)
}

// grantNamer is an Authorizer that names the grant which gives a principal an
// action.
type grantNamer interface {
	// GrantID returns the stable ID of one grant that gives p action on obj, and
	// the empty string when no grant gives it. It decides nothing: a caller asks
	// it only after Authorize allowed the action. Its errors are those of
	// DiscoveryGrantID.
	GrantID(ctx context.Context, p Principal, action Action, obj Object) (string, error)
}

var (
	_ discoveryNamer = SelfAllowed{Next: nil, Actions: nil}
	_ discoveryNamer = NamespaceServiceRule{Next: nil}
	_ discoveryNamer = JobTokenRule{Next: nil, Units: nil, UnitIDs: nil}
	_ grantNamer     = SelfAllowed{Next: nil, Actions: nil}
	_ grantNamer     = NamespaceServiceRule{Next: nil}
)

// GrantOf asks a for the grant that gives p action on obj. It returns
// ErrGrantsNotNamed when a names no grants. A decorator of an Authorizer uses it
// to pass the question on.
func GrantOf(ctx context.Context, a Authorizer, p Principal, action Action, obj Object) (string, error) {
	namer, ok := a.(grantNamer)
	if !ok {
		return "", ErrGrantsNotNamed
	}

	return namer.GrantID(ctx, p, action, obj)
}

// GrantID asks Next.
func (s SelfAllowed) GrantID(ctx context.Context, p Principal, action Action, obj Object) (string, error) {
	return GrantOf(ctx, s.Next, p, action, obj)
}

// GrantID names no grant for a principal with a reserved subject. It asks Next
// for every other principal.
func (r NamespaceServiceRule) GrantID(ctx context.Context, p Principal, action Action, obj Object) (string, error) {
	if IsNamespaceServiceSubject(p.Subject) {
		return "", nil
	}

	return GrantOf(ctx, r.Next, p, action, obj)
}

// DiscoveryGrantOf asks a for the grant that lets p discover ns. It returns
// ErrGrantsNotNamed when a names no grants. A decorator of an Authorizer
// uses it to pass the question on.
func DiscoveryGrantOf(ctx context.Context, a Authorizer, p Principal, ns namespace.Name) (string, error) {
	namer, ok := a.(discoveryNamer)
	if !ok {
		return "", ErrGrantsNotNamed
	}

	return namer.DiscoveryGrantID(ctx, p, ns)
}

// DiscoveryGrantID asks Next. A self action opens no namespace.
func (s SelfAllowed) DiscoveryGrantID(ctx context.Context, p Principal, ns namespace.Name) (string, error) {
	return DiscoveryGrantOf(ctx, s.Next, p, ns)
}

// DiscoveryGrantID names no grant for a principal with a reserved subject. It
// asks Next for every other principal.
func (r NamespaceServiceRule) DiscoveryGrantID(ctx context.Context, p Principal, ns namespace.Name) (string, error) {
	if IsNamespaceServiceSubject(p.Subject) {
		return "", nil
	}

	return DiscoveryGrantOf(ctx, r.Next, p, ns)
}

// DiscoveryGrantID names no grant for a job token, so no discovery route
// answers it. AuthorizeStartupRead decides the one read that a job token may
// make. It asks Next for every other principal.
func (r JobTokenRule) DiscoveryGrantID(ctx context.Context, p Principal, ns namespace.Name) (string, error) {
	if claimsJobToken(p) {
		return "", nil
	}

	return DiscoveryGrantOf(ctx, r.Next, p, ns)
}

// AuthorizeStartupRead decides the read of the entitlements of the organization
// ns that OpenTofu makes at its start with the job token p. The rule allows the
// read only for the namespace that holds the unit of the job, and only while the
// job is live. Next then decides with the grants of the person who started the
// job, as it does for each token of that person. So the rule adds no right.
//
// It returns the stable ID of the grant of the starter that allowed the read, or
// the empty string when the Authorizer names no grants. It returns an error that
// wraps ErrDenied for a refusal.
//
// Code rule: a job token can read the entitlements of the organization of its
// job, and of no other organization.
func (r JobTokenRule) AuthorizeStartupRead(ctx context.Context, p Principal, ns namespace.Name) (string, error) {
	obj := NamespaceObject(ns)
	denied := &DeniedError{Subject: p.Subject, Action: ActionNamespaceRead, Object: obj}

	unit, err := r.unitOfJob(ctx, p)

	switch {
	case jobTokenRefused(err):
		return "", denied
	case err != nil:
		return "", fmt.Errorf("read the unit of the job of the job token: %w", err)
	}

	if unit.Object().Namespace() != ns {
		return "", fmt.Errorf("%w: %w", ErrJobTokenOtherUnit, denied)
	}

	p = withoutElevation(p)

	err = r.Next.Authorize(ctx, p, ActionNamespaceRead, obj)
	if err == nil {
		return grantOrNone(GrantOf(ctx, r.Next, p, ActionNamespaceRead, obj))
	}

	if !errors.Is(err, ErrDenied) {
		return "", fmt.Errorf("authorize the start-up read: %w", err)
	}

	id, grantErr := DiscoveryGrantOf(ctx, r.Next, p, ns)

	switch {
	case errors.Is(grantErr, ErrGrantsNotNamed):
		// Next names no grants. The starter then needs the read of the unit of the
		// job, which only a grant that covers the unit gives.
		return "", r.Next.Authorize(ctx, p, ActionUnitRead, unit.Object())
	case grantErr != nil:
		return "", fmt.Errorf("name the grant of the start-up read: %w", grantErr)
	case id == "":
		// The refusal of Next stays the answer, because it names the cause, for
		// example a client address outside the IP allowlist.
		return "", err
	}

	return id, nil
}

// grantOrNone returns id, or the empty string for an Authorizer that names no
// grants. Each other error stays.
func grantOrNone(id string, err error) (string, error) {
	switch {
	case errors.Is(err, ErrGrantsNotNamed):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("name the grant of the start-up read: %w", err)
	}

	return id, nil
}
