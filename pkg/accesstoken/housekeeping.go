package accesstoken

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// ErrNoSweepPrincipal reports a scheduled sweep with no principal. A
// scheduled sweep has no default principal and no fallback.
var ErrNoSweepPrincipal = errors.New("the scheduled sweep has no principal")

// SweepScheduled runs the inactivity disable once on the schedule of the
// server, as the service principal p. It asks the Authorizer whether p may do
// server:manage-token-policy on the installation before it reads or changes a
// record. Each audit entry of the run names p.
//
// A denial, an authorizer that cannot decide and a Service with no Authorizer
// change nothing. Each of them writes one audit entry with the outcome denied
// that names p and the action, and returns an error that wraps
// identity.ErrDenied. A principal with no subject is ErrNoSweepPrincipal.
func (s *Service) SweepScheduled(ctx context.Context, p identity.Principal) (SweepResult, error) {
	if p.Subject == "" {
		return SweepResult{}, ErrNoSweepPrincipal
	}

	action := identity.ActionServerManageTokenPolicy

	if err := s.authorizeSweep(ctx, p, action); err != nil {
		reason := fmt.Sprintf("denied: %s may not %s", p.Subject, action)
		if !errors.Is(err, identity.ErrDenied) {
			reason = fmt.Sprintf("denied: the authorizer could not decide for %s and %s", p.Subject, action)
		}

		e := sweepEntryOf(p)
		e.Reason = reason

		refusal := fmt.Errorf("scheduled token sweep: %s may not %s: %w", p.Subject, action, identity.ErrDenied)

		entry := denied(e, s.Now(), identity.ServerObject().String())

		if _, appendErr := s.audit.AppendServer(ctx, entry); appendErr != nil {
			return SweepResult{}, fmt.Errorf("%w: write denial entry: %w", refusal, appendErr)
		}

		return SweepResult{}, refusal
	}

	return s.SweepInactive(ctx, sweepEntryOf(p))
}

// authorizeSweep asks the Authorizer whether p may do action on the
// installation. A Service with no Authorizer denies: no rule in code allows a
// scheduled sweep.
func (s *Service) authorizeSweep(ctx context.Context, p identity.Principal, action identity.Action) error {
	if s.authz == nil {
		return fmt.Errorf("no authorizer: %w", identity.ErrDenied)
	}

	if err := s.authz.Authorize(ctx, p, action, identity.ServerObject()); err != nil {
		return fmt.Errorf("authorize %s: %w", action, err)
	}

	return nil
}

// sweepEntryOf returns the audit entry of a scheduled sweep that p runs: the
// subject of p, the kind of principal service and the action
// server:manage-token-policy.
func sweepEntryOf(p identity.Principal) audit.Entry {
	e := SweepEntry()
	e.Subject = p.Subject
	e.PrincipalKind = audit.PrincipalKindService

	return e
}
