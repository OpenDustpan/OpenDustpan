package postgres

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

var _ principal.WorkingBreakGlassCounter = (*Store)(nil)

// CountWorkingBreakGlass implements principal.WorkingBreakGlassCounter. The
// count reads the rows of the account at the time at.
func (s *Store) CountWorkingBreakGlass(ctx context.Context, at time.Time) (int64, error) {
	return countWorkingBreakGlass(ctx, s.queries, at)
}

// CountWorkingBreakGlassInNamespace implements
// principal.WorkingBreakGlassCounter. It returns ErrInvalid for an empty ns:
// CountWorkingBreakGlass holds the installation scope.
func (s *Store) CountWorkingBreakGlassInNamespace(ctx context.Context, ns namespace.Name, at time.Time) (int64, error) {
	// Defense in depth: the service does not ask for an empty scope. This
	// check stays so that a new caller cannot read the installation count
	// through the namespace port. It does not rely on the caller.
	if ns == "" {
		return 0, fmt.Errorf("count working break-glass accounts of a namespace: %w", principal.ErrInvalid)
	}

	return countWorkingBreakGlassInNamespace(ctx, s.queries, ns, at)
}

// swapReader reads the working break-glass accounts in the swap transaction.
// The swap changes the data of the transaction, so the side of a read is the
// time of the call: SideBefore runs before the swap and SideAfter after it.
type swapReader struct {
	q  *db.Queries
	at time.Time
}

var _ principal.SwapReader = swapReader{q: nil, at: time.Time{}}

// BreakGlassScopes implements principal.SwapReader.
func (r swapReader) BreakGlassScopes(ctx context.Context, _ principal.Side) ([]namespace.Name, error) {
	names, err := r.q.ListBreakGlassNamespaceScopes(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the namespaces of the break-glass accounts: %w: %w",
			principal.ErrBreakGlassUnavailable, err)
	}

	out := make([]namespace.Name, 0, len(names))
	for _, name := range names {
		out = append(out, namespace.Name(name))
	}

	return out, nil
}

// WorkingInScope implements principal.SwapReader.
func (r swapReader) WorkingInScope(ctx context.Context, _ principal.Side, ns namespace.Name) (int64, error) {
	return countWorkingBreakGlassInNamespace(ctx, r.q, ns, r.at)
}

// checkBreakGlassPasswords refuses data that holds a break-glass account with
// a local password. A restore writes the break-glass flag and the passwords
// from the backup, so it is a write that can put the flag on a person with a
// password. It reads with the queries of one transaction, and fails closed
// when the count cannot run.
func checkBreakGlassPasswords(ctx context.Context, q *db.Queries) error {
	n, err := q.CountBreakGlassWithPassword(ctx)
	if err != nil {
		return fmt.Errorf("count break-glass accounts with a password: %w: %w",
			principal.ErrBreakGlassUnavailable, err)
	}

	if n > 0 {
		return fmt.Errorf("restore holds %d break-glass accounts with a local password: %w",
			n, principal.ErrBreakGlassPassword)
	}

	return nil
}

// countWorkingBreakGlass counts the working break-glass accounts of the
// installation at the time at with the queries of one transaction.
func countWorkingBreakGlass(ctx context.Context, q *db.Queries, at time.Time) (int64, error) {
	return countWorkingBreakGlassInNamespace(ctx, q, "", at)
}

// countWorkingBreakGlassInNamespace counts the working break-glass accounts of
// the scope ns at the time at. An empty ns is the installation scope, which
// reads the grants on the installation object; a namespace reads the grants on
// its namespace object.
func countWorkingBreakGlassInNamespace(
	ctx context.Context, q *db.Queries, ns namespace.Name, at time.Time,
) (int64, error) {
	objectKind := grantObjectKindInstallation
	if ns != "" {
		objectKind = grantObjectKindNamespace
	}

	n, err := q.CountWorkingBreakGlassPrincipals(ctx, db.CountWorkingBreakGlassPrincipalsParams{
		Namespace:  string(ns),
		AtMs:       codec.Millis(at),
		ObjectKind: objectKind,
	})
	if err != nil {
		return 0, fmt.Errorf("count working break-glass accounts: %w: %w", principal.ErrBreakGlassUnavailable, err)
	}

	return n, nil
}

// The object kinds that the count reads, as the grants store them.
const (
	grantObjectKindInstallation = "installation"
	grantObjectKindNamespace    = "namespace"
)
