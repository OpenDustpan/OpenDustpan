package principal

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// The floors of the break-glass accounts of an installation.
const (
	// FloorDisable is the lowest number of enabled break-glass accounts that
	// a disable, a delete or a sweep may leave. A change that leaves no
	// enabled break-glass account is refused.
	FloorDisable = 1
	// FloorWorkingPaths is the lowest number of working break-glass accounts
	// that a change may leave when it lowers the count. A change that does
	// not lower the count is allowed, even below the floor, so that an
	// installation can recover.
	FloorWorkingPaths = 2
)

// WorkingBreakGlassCounter counts the working break-glass accounts.
type WorkingBreakGlassCounter interface {
	// CountWorkingBreakGlass returns the number of working break-glass
	// accounts at the time at. It returns ErrBreakGlassUnavailable when the
	// store cannot count.
	//
	// The count does not read the IP allowlists. It does not count network
	// reach: an allowlist can leave every break-glass person outside while
	// the count stays as it is.
	CountWorkingBreakGlass(ctx context.Context, at time.Time) (int64, error)

	// CountWorkingBreakGlassInNamespace returns the number of working
	// break-glass accounts of the namespace scope ns at the time at. The
	// scope holds the principals of ns and the grants on ns, and no
	// principal or grant of another scope. It returns ErrInvalid for an
	// empty ns: the installation uses CountWorkingBreakGlass. It returns
	// ErrBreakGlassUnavailable when the store cannot count.
	CountWorkingBreakGlassInNamespace(ctx context.Context, ns namespace.Name, at time.Time) (int64, error)
}

// HasCondition tells whether a grant has a condition. A grant with a condition
// never makes a break-glass account work.
type HasCondition bool

// WorkingGrantScope reports whether a grant can make a break-glass account
// work, and the scope that the grant counts for. A grant counts when it has no
// condition and it holds an administration role: the site administrator or the
// account administrator on the installation, or the admin role on a namespace.
// These are the grants that the count of working accounts reads. The scope is
// the empty namespace for the installation, and ns for a namespace. A revoke of
// any other grant never lowers the count, so no check runs for it.
func WorkingGrantScope(objectKind, role string, conditional HasCondition, ns namespace.Name) (namespace.Name, bool) {
	if conditional {
		return "", false
	}

	switch {
	case objectKind == "installation" && (role == "site-administrator" || role == "account-administrator"):
		return "", true
	case objectKind == "namespace" && role == "admin" && ns != "":
		return ns, true
	default:
		return "", false
	}
}
