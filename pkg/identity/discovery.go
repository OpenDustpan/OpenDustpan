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

// DiscoveryNamer is an Authorizer that names the grant which lets a principal
// discover a namespace.
type DiscoveryNamer interface {
	// DiscoveryGrantID returns the stable ID of one grant on a collection or on
	// a unit in ns that lets p discover ns, and the empty string when no such
	// grant exists. It returns an error that wraps ErrGrantsNotNamed when the
	// Authorizer names no grants, and any other error when the check failed.
	DiscoveryGrantID(ctx context.Context, p Principal, ns namespace.Name) (string, error)
}

// StartupReader is an Authorizer that decides the start-up read of a job token.
type StartupReader interface {
	// AuthorizeStartupRead decides the read of the entitlements of the
	// organization ns that OpenTofu makes at its start with the job token p. It
	// returns the stable ID of the grant of the starter that allowed the read,
	// or the empty string when the starter may read the namespace itself or when
	// the Authorizer names no grants. It returns an error that wraps ErrDenied
	// for a refusal.
	AuthorizeStartupRead(ctx context.Context, p Principal, ns namespace.Name) (string, error)
}

var (
	_ DiscoveryNamer = SelfAllowed{Next: nil, Actions: nil}
	_ DiscoveryNamer = NamespaceServiceRule{Next: nil}
	_ DiscoveryNamer = JobTokenRule{Next: nil, Units: nil, UnitIDs: nil}
	_ StartupReader  = JobTokenRule{Next: nil, Units: nil, UnitIDs: nil}
)

// DiscoveryGrantOf asks a for the grant that lets p discover ns. It returns
// ErrGrantsNotNamed when a is no DiscoveryNamer. A decorator of an Authorizer
// uses it to pass the question on.
func DiscoveryGrantOf(ctx context.Context, a Authorizer, p Principal, ns namespace.Name) (string, error) {
	namer, ok := a.(DiscoveryNamer)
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

// AuthorizeStartupRead implements StartupReader. The rule allows the read only
// for the namespace that holds the unit of the job, and only while the job is
// live. Next then decides with the grants of the person who started the job, as
// it does for each token of that person. So the rule adds no right.
//
// Code rule: a job token can read the entitlements of the organization of its
// job, and of no other organization.
func (r JobTokenRule) AuthorizeStartupRead(ctx context.Context, p Principal, ns namespace.Name) (string, error) {
	obj := NamespaceObject(ns)
	denied := &DeniedError{Subject: p.Subject, Action: ActionNamespaceRead, Object: obj}

	if !claimsJobToken(p) {
		return "", denied
	}

	unit, err := r.unitOfJob(ctx, p)

	switch {
	case jobTokenRefused(err):
		return "", denied
	case err != nil:
		return "", fmt.Errorf("read the unit of the job of the job token: %w", err)
	}

	if ns == "" || unit.Object().Namespace() != ns {
		return "", fmt.Errorf("%w: %w", ErrJobTokenOtherUnit, denied)
	}

	p = withoutElevation(p)

	err = r.Next.Authorize(ctx, p, ActionNamespaceRead, obj)
	if err == nil {
		return "", nil
	}

	if !errors.Is(err, ErrDenied) {
		return "", fmt.Errorf("authorize the start-up read: %w", err)
	}

	id, err := DiscoveryGrantOf(ctx, r.Next, p, ns)

	switch {
	case errors.Is(err, ErrGrantsNotNamed):
		// Next names no grants. The starter then needs the read of the unit of the
		// job, which only a grant that covers the unit gives.
		if unitErr := r.Next.Authorize(ctx, p, ActionUnitRead, unit.Object()); unitErr != nil {
			return "", unitErr
		}

		return "", nil
	case err != nil:
		return "", fmt.Errorf("name the grant of the start-up read: %w", err)
	case id == "":
		return "", denied
	}

	return id, nil
}
