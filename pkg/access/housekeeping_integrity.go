package access

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// CheckNamespaceHousekeeping checks the initial grants against the principal
// rows that read holds stable in the namespace creation transaction.
func CheckNamespaceHousekeeping(
	ctx context.Context,
	grants []Grant,
	read func(context.Context, string) (principal.Principal, error),
) error {
	// Defense in depth: neither the service that builds the grants nor a
	// check at installation can guarantee the identity of a stored row now.
	for i := range grants {
		if err := checkNamespaceGrant(ctx, &grants[i], read); err != nil {
			return err
		}
	}
	return nil
}

func checkNamespaceGrant(
	ctx context.Context,
	g *Grant,
	read func(context.Context, string) (principal.Principal, error),
) error {
	for _, p := range principal.HousekeepingPurposes() {
		if !p.ActsInsideNamespace() || p.NamespaceRole() != g.Role {
			continue
		}
		if g.Subject.Kind != SubjectPrincipal || g.Subject.ID != p.ID() {
			return &housekeepingError{id: p.ID(), cause: ErrInvalid}
		}
		row, err := read(ctx, p.ID())
		if err != nil && !errors.Is(err, principal.ErrNotFound) {
			return &housekeepingError{id: p.ID(), cause: errReadHousekeeping}
		}
		// A valid built-in for another purpose must not get this role.
		if err != nil || row.ID != p.ID() || !principal.IsBuiltinHousekeeping(row) {
			return &housekeepingError{id: p.ID(), cause: ErrInvalid}
		}
		return nil
	}
	if HousekeepingSubject(g.Subject) {
		return &housekeepingError{id: g.Subject.ID, cause: ErrInvalid}
	}
	return nil
}

var errReadHousekeeping = errors.New("cannot read the housekeeping principal")

// Only the ID from the closed list can reach the response or audit entry.
type housekeepingError struct {
	cause error
	id    string
}

func (e *housekeepingError) Error() string {
	if errors.Is(e.cause, errReadHousekeeping) {
		return e.cause.Error() + " " + e.id
	}
	return fmt.Sprintf("%s: housekeeping principal %s", e.cause, e.id)
}

func (e *housekeepingError) Unwrap() error { return e.cause }

// IsHousekeepingRefusal reports whether namespace creation refused the
// principal and handled its own denial instead of a lock failure.
func IsHousekeepingRefusal(err error) bool {
	_, ok := errors.AsType[*housekeepingError](err)
	return ok
}

func (s *Service) namespaceWriteError(ctx context.Context, e audit.Entry, err error) error {
	refusal, ok := errors.AsType[*housekeepingError](err)
	if !ok {
		return err
	}
	e = change(e, s.Now(), refusal.id)
	e.Outcome = audit.OutcomeDenied
	e.Reason = "invalid housekeeping principal"
	if errors.Is(err, errReadHousekeeping) {
		e.Reason = errReadHousekeeping.Error()
	}
	if _, appendErr := s.store.AppendServer(ctx, e); appendErr != nil {
		return fmt.Errorf("cannot record the namespace refusal: %w", refusal)
	}
	return refusal
}
