// Package jobcancel holds the rule that ends what the job token of a canceling job can
// do. Only the access limits of the server wrap this rule, and they take rights away, so
// no other rule can give a right back.
package jobcancel

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// JobAuthorizer is an authorizer that also decides the start-up reads of a job token,
// as identity.JobTokenRule does. The authorizer that wraps the rule asks it for these
// decisions. The field Rule.Next has this type, so the rule cannot hide them.
type JobAuthorizer interface {
	identity.Authorizer
	// AuthorizeStartupRead decides the read of the entitlements of the organization ns.
	// It returns the ID of the grant that allowed the read, or the empty string when no
	// grant is named. A refusal wraps identity.ErrDenied.
	AuthorizeStartupRead(ctx context.Context, p identity.Principal, ns namespace.Name) (string, error)
	// JobOrganization returns the namespace of the job of p, with the grant ID and the
	// errors of AuthorizeStartupRead.
	JobOrganization(ctx context.Context, p identity.Principal) (namespace.Name, string, error)
}

var _ JobAuthorizer = Rule{Next: nil, Jobs: nil}

// Reader answers whether a job is canceling, by the job ID of its job token.
type Reader interface {
	// Canceling reports whether a cancel of the job jobID waits for the end of
	// its process. It returns an error that wraps identity.ErrJobNotFound for a job that
	// does not exist, and another error for a store that cannot answer.
	Canceling(ctx context.Context, jobID string) (bool, error)
	// ApplyStepRuns reports whether the job jobID is in its apply phase and a step
	// of this phase runs. The errors are the ones of Canceling.
	ApplyStepRuns(ctx context.Context, jobID string) (bool, error)
}

// lastWriteKey is the context key of WithLastWrite.
type lastWriteKey struct{}

// WithLastWrite returns a context for a request that writes state under a lock
// that the caller holds, or that releases such a lock. With this
// mark, a canceling job may do these two things. The route table of an adapter says which
// routes they are. The service of the route still checks the lock.
func WithLastWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, lastWriteKey{}, true)
}

// isLastWrite reports whether ctx comes from WithLastWrite.
func isLastWrite(ctx context.Context) bool {
	marked, ok := ctx.Value(lastWriteKey{}).(bool)

	return ok && marked
}

// Rule ends what the job token of a canceling job can do. After a
// cancel the token writes the last state of its unit and releases its lock, so
// that no resource is left out of the state. While its apply step runs, it also
// encrypts values, because the state of a stack holds its secrets encrypted. Every
// other action is refused at once: a read, a start-up read of the tool, a new lock, the
// text of a secret, an output of another unit and a claim. The rule asks Next for the
// rest, and for every other principal.
//
// The rule fails closed: with no port, or with a port that cannot answer, it
// refuses each action of a job token.
type Rule struct {
	Next JobAuthorizer
	// Jobs answers whether the job of a job token is canceling.
	Jobs Reader
}

var _ identity.Authorizer = Rule{Next: nil, Jobs: nil}

// Authorize implements Authorizer.
func (r Rule) Authorize(ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object) error {
	canceling, err := r.canceling(ctx, p)
	if err != nil {
		return err
	}

	if canceling {
		last, lastErr := r.lastAction(ctx, p, action)
		if lastErr != nil {
			return lastErr
		}

		if !last {
			return denial(p, action, obj)
		}
	}

	return r.Next.Authorize(ctx, p, action, obj)
}

// ListObjects gives a canceling job nothing, and asks Next for every other
// principal.
func (r Rule) ListObjects(ctx context.Context, p identity.Principal, action identity.Action) (identity.Scope, error) {
	canceling, err := r.canceling(ctx, p)
	if err != nil {
		return emptyScope(), fmt.Errorf("list objects: %w", err)
	}

	if canceling {
		return emptyScope(), nil
	}

	return r.Next.ListObjects(ctx, p, action)
}

// AuthorizeStartupRead refuses a canceling job, and asks Next for every other principal.
func (r Rule) AuthorizeStartupRead(ctx context.Context, p identity.Principal, ns namespace.Name) (string, error) {
	err := r.refuseCanceling(ctx, p, identity.ActionNamespaceRead, identity.NamespaceObject(ns))
	if err != nil {
		return "", err
	}

	return r.Next.AuthorizeStartupRead(ctx, p, ns)
}

// JobOrganization refuses a canceling job, and asks Next for every other principal.
func (r Rule) JobOrganization(ctx context.Context, p identity.Principal) (namespace.Name, string, error) {
	err := r.refuseCanceling(ctx, p, identity.ActionCallerRead, identity.CallerObject())
	if err != nil {
		return "", "", err
	}

	return r.Next.JobOrganization(ctx, p)
}

// DiscoveryGrantID names no grant for a canceling job, and asks Next for every other
// principal.
func (r Rule) DiscoveryGrantID(ctx context.Context, p identity.Principal, ns namespace.Name) (string, error) {
	canceling, err := r.canceling(ctx, p)
	if err != nil || canceling {
		return "", err
	}

	return identity.DiscoveryGrantOf(ctx, r.Next, p, ns)
}

// ScopeExact reports whether the scope of Next is exact. The rule only makes the
// scope empty.
func (r Rule) ScopeExact() bool {
	return identity.HasExactScope(r.Next)
}

// lastAction reports whether the canceling job of p may still do action. Next checks that
// the object is the unit of the job.
func (r Rule) lastAction(ctx context.Context, p identity.Principal, action identity.Action) (bool, error) {
	if action == identity.ActionUnitWrite {
		return isLastWrite(ctx), nil
	}

	if action != identity.ActionUnitEncrypt {
		return false, nil
	}

	runs, err := r.Jobs.ApplyStepRuns(ctx, p.JobID)
	if errors.Is(err, identity.ErrJobNotFound) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("read the step of the job of the job token: %w", err)
	}

	return runs, nil
}

// refuseCanceling returns the denial of action on obj for the job token of a canceling
// job, and nil for every other principal.
func (r Rule) refuseCanceling(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	canceling, err := r.canceling(ctx, p)
	if err != nil {
		return err
	}

	if canceling {
		return denial(p, action, obj)
	}

	return nil
}

// denial returns the refusal of action on obj for the canceling job of p.
func denial(p identity.Principal, action identity.Action, obj identity.Object) error {
	return fmt.Errorf(
		"%w: %w", identity.ErrJobCanceling, &identity.DeniedError{Subject: p.Subject, Action: action, Object: obj},
	)
}

// canceling reports whether p is the job token of a canceling job. A job that does
// not exist is not canceling: Next refuses its token.
func (r Rule) canceling(ctx context.Context, p identity.Principal) (bool, error) {
	if !p.ClaimsJob() || p.JobID == "" {
		return false, nil
	}

	if r.Jobs == nil {
		return false, errNoReader
	}

	canceling, err := r.Jobs.Canceling(ctx, p.JobID)

	switch {
	case errors.Is(err, identity.ErrJobNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read the cancel of the job of the job token: %w", err)
	default:
		return canceling, nil
	}
}

// errNoReader reports a rule of canceling jobs with no port.
var errNoReader = errors.New("jobcancel: the rule of canceling jobs has no job port")

// emptyScope returns the scope that names no object.
func emptyScope() identity.Scope {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}
}
