package access

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
)

// limitProber asks for the access limits alone. The gate service implements
// it. ProbeLimits returns nil when no limit refuses p the action on obj, and an
// error that wraps identity.ErrDenied for a refusal. It writes no record.
type limitProber interface {
	ProbeLimits(ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object) error
}

// errLimitNotRead is the answer of limitSnapshot to a question that nobody
// asked before the write.
var errLimitNotRead = errors.New("the access limit was not read before the write")

// SetAccessLimits gives s the access limits of the server. The gate service
// needs the authorizer of s, so the limits exist only after s. Call it before
// the server takes requests. A Service with no access limits asks for none.
func (s *Service) SetAccessLimits(limits limitProber) { s.accessLimits = limits }

// allowed asks for the grants of p and then for the access limits. A route
// authorizes its own action with the limits. This check is for each other
// action that the Service asks about: without it, a caller whom a limit holds
// back would count as a holder of the action.
func (s *Service) allowed(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if err := s.authz.Authorize(ctx, p, action, obj); err != nil {
		return err
	}

	if s.accessLimits == nil {
		return nil
	}

	return s.accessLimits.ProbeLimits(ctx, p, action, obj)
}

// installationLimit returns the refusal of the access limits for action on the
// installation, or nil. A check in a write transaction calls it before the
// transaction: the limits have their own connection.
func (s *Service) installationLimit(ctx context.Context, p identity.Principal, action identity.Action) error {
	if s.accessLimits == nil {
		return nil
	}

	return s.accessLimits.ProbeLimits(ctx, p, action, identity.ServerObject())
}

// snapshotLimits reads the limits that a check in a write transaction needs,
// before the transaction: the limits have their own connection. A limit that
// changes during the wait for the write is not visible to the check. It reads
// them for server:manage-access and for each action of more.
func (s *Service) snapshotLimits(ctx context.Context, caller identity.Principal, more ...identity.Action) {
	if s.accessLimits == nil {
		return
	}

	answers := map[identity.Action]error{}
	for _, action := range append([]identity.Action{identity.ActionServerManageAccess}, more...) {
		answers[action] = s.accessLimits.ProbeLimits(ctx, caller, action, identity.ServerObject())
	}

	s.accessLimits = limitSnapshot{subject: caller.Subject, answers: answers}
}

// limitSnapshot holds the answers of the access limits for one caller and some
// actions on the installation. It refuses each other question.
type limitSnapshot struct {
	answers map[identity.Action]error
	subject string
}

// ProbeLimits implements limitProber.
func (l limitSnapshot) ProbeLimits(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	answer, read := l.answers[action]
	if !read || p.Subject != l.subject || !obj.IsServer() {
		return fmt.Errorf("%w: %s on %q", errLimitNotRead, action, obj.String())
	}

	return answer
}
