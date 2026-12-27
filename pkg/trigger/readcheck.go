package trigger

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// OutputRead describes one read of the outputs of a source unit by a job that
// a trigger started. The handler of the read builds it from the job, and asks
// for the current grants at each read.
type OutputRead struct {
	// Namespace is the namespace of the job and of the trigger.
	Namespace namespace.Name
	// Trigger is the ID of the trigger that the job records.
	Trigger ID
	// Unit is the unit of the job. It must be the unit of the trigger.
	Unit graph.Unit
	// Source is the unit whose outputs the job reads.
	Source identity.Object
	// Secret is true when the read returns a secret output.
	Secret bool
	// Caller is the person who fired the trigger, for the job of a manual
	// fire, and nil for any other start. The read then needs the grants of
	// the caller as well as those of the last saver: the job gets the
	// intersection of both, so a caller without access to the source gains
	// none through the trigger.
	Caller *identity.Principal
}

// Causes of a refused read. The error text of a refusal repeats one of them.
var (
	errSourceNotUnit = errors.New("the source is not a unit")
	errOtherUnit     = errors.New("the trigger does not start the unit of the job")
)

// ErrReadGrant reports a read that the authorizer refused: one of the
// principals of the read does not hold a read action on the source now.
// An error of the authorizer that is not identity.ErrDenied does not wrap it.
var ErrReadGrant = errors.New("a grant for the read of the outputs is missing")

// OutputReadCheck decides check 2 of the read of an output for a job that a
// trigger started. Manual fires check the saver and caller. Automatic
// follows reads check only the bound service.
type OutputReadCheck struct {
	store      Store
	resolver   SaverResolver
	authorizer identity.Authorizer
}

// NewOutputReadCheck returns an OutputReadCheck over the ports. It returns an
// error that wraps ErrInvalid when a port is nil.
func NewOutputReadCheck(store Store, resolver SaverResolver, authorizer identity.Authorizer,
) (*OutputReadCheck, error) {
	if store == nil || resolver == nil || authorizer == nil {
		return nil, fmt.Errorf("%w: an output read check needs a store, a resolver and an authorizer", ErrInvalid)
	}

	return &OutputReadCheck{store: store, resolver: resolver, authorizer: authorizer}, nil
}

// CheckFollowsGrants checks only the current binding and read grants of
// an automatic follows starter. It does not prove how the job started,
// that its claim is live, or that a sharing rule allows the read.
func (c *OutputReadCheck) CheckFollowsGrants(
	ctx context.Context, in OutputRead, records runAsRecords, starterID, subject string,
) error {
	if !in.validFollowsRead() || !validStarter(records, starterID, subject) {
		return denyRead(in, ErrRunAs)
	}
	t, err := c.store.Get(ctx, in.Namespace, in.Trigger)
	if err != nil {
		return denyRead(in, err)
	}
	source := graph.Unit{Namespace: in.Namespace, Tool: in.Source.Tool(), ID: in.Source.UnitID()}
	if in.validateTrigger(&t) != nil || !t.Enabled || t.Kind != KindFollows || t.Source != source ||
		t.RunAsID != starterID {
		return denyRead(in, ErrRunAs)
	}
	return c.checkServiceRead(ctx, in, records, starterID, subject)
}

// Defense in depth: serviceActor and the comparison of the subject refuse the
// same inputs later. Reject an invalid starter ID or missing record store
// before reading the trigger.
func validStarter(records runAsRecords, id, subject string) bool {
	_, err := identity.ParsePrincipalObject(id)
	return err == nil && records != nil && subject != "" && !identity.IsNamespaceServiceSubject(subject)
}

// Defense in depth: validateTrigger compares the units with the trigger row
// later. This check stays so that a read of a damaged unit reference reads no
// trigger row, and so that no read with a caller uses the grants of a service.
func (in *OutputRead) validFollowsRead() bool {
	return in.Caller == nil && in.Trigger.Validate() == nil && in.Unit.Validate() == nil &&
		in.Source.IsUnit() && in.Source.Namespace() == in.Namespace && in.Unit.Namespace == in.Namespace &&
		in.Source.UnitID() != "" && in.Source.UnitID() != in.Unit.ID
}

// Allow returns nil when the read is allowed and an error that wraps
// identity.ErrDenied otherwise. A refusal also wraps the class of its cause:
// ErrNotFound for a trigger that is gone, ErrSaverGone for a saver that is
// gone or that another principal replaced, and ErrReadGrant for a read action
// that the saver or the caller does not hold. An error of a port wraps that
// error instead. It does not decide check 1 (the sharing rule
// of the source), which the caller applies as well.
func (c *OutputReadCheck) Allow(ctx context.Context, in OutputRead) error {
	if err := in.Trigger.Validate(); err != nil {
		return denyRead(in, err)
	}

	if !in.Source.IsUnit() || in.Source.UnitID() == "" {
		return denyRead(in, errSourceNotUnit)
	}

	t, err := c.store.Get(ctx, in.Namespace, in.Trigger)
	if err != nil {
		return denyRead(in, err)
	}

	if err = in.validateTrigger(&t); err != nil {
		return denyRead(in, err)
	}

	rec, err := c.resolver.Saver(ctx, t.LastSaver)
	if err != nil {
		return denyRead(in, err)
	}

	saver := rec.Principal

	// Defense in depth: the resolver answers a principal with the Admin flag
	// off. The flag is never rebuilt from a stored subject, so this line
	// stays against a resolver that sets it.
	saver.Admin = false

	if saver.Subject != t.LastSaver {
		return denyRead(in, fmt.Errorf("%w: %w", ErrSaverGone, errOtherSubject))
	}

	// Defense in depth: a subject that a new principal reuses does not carry
	// the reads of the principal that saved the trigger. The ID of the record
	// must match, whatever the resolver and the subject check say.
	if rec.ID != t.LastSaverID {
		return denyRead(in, fmt.Errorf("%w: %w", ErrSaverGone, errOtherPrincipal))
	}

	if err := c.authorize(ctx, saver, in); err != nil {
		return err
	}

	if in.Caller == nil {
		return nil
	}

	return c.authorize(ctx, *in.Caller, in)
}

func (in *OutputRead) validateTrigger(t *Trigger) error {
	// Defense in depth: the job records the trigger ID, and the ID alone must
	// not let a job borrow the grants of another trigger. The trigger must
	// start the unit of the job, in the namespace of the job.
	if t.ID != in.Trigger || t.Unit != in.Unit ||
		t.Unit.Namespace != in.Namespace || in.Source.Namespace() != in.Namespace {
		return errOtherUnit
	}

	// Defense in depth: reject a missing saver identity even if the store
	// and the resolver both return the same empty field.
	return t.Validate()
}

func (c *OutputReadCheck) checkServiceRead(
	ctx context.Context, in OutputRead, records runAsRecords, id, subject string,
) error {
	actor, err := serviceActor(ctx, records, in.Namespace, id)
	if err != nil {
		return denyRead(in, err)
	}
	if actor.Subject != subject {
		return denyRead(in, ErrRunAs)
	}
	if grantErr := c.authorize(access.WithoutRequestCache(ctx), actor, in); grantErr != nil {
		return grantErr
	}

	// Defense in depth: grants use the subject. Check the service by ID
	// again before the sharing rule lookup. These reads are separate. A
	// change between reads or after the last check can still escape detection.
	// The trigger is not read again, so a change of its service escapes too.
	current, err := serviceActor(ctx, records, in.Namespace, id)
	if err != nil {
		return denyRead(in, err)
	}
	if current.Subject != subject {
		return denyRead(in, ErrRunAs)
	}
	return nil
}

// authorize checks the read actions of in for p.
func (c *OutputReadCheck) authorize(ctx context.Context, p identity.Principal, in OutputRead) error {
	actions := []identity.Action{identity.ActionUnitReadOutputs}
	if in.Secret {
		actions = append(actions, identity.ActionUnitReadSecrets)
	}

	for _, action := range actions {
		err := c.authorizer.Authorize(ctx, p, action, in.Source)
		switch {
		case errors.Is(err, identity.ErrDenied):
			return denyRead(in, fmt.Errorf("%w: %w", ErrReadGrant, err))
		case err != nil:
			return denyRead(in, err)
		}
	}

	return nil
}

// denyRead returns the error of a refused read. It wraps identity.ErrDenied
// and the cause.
func denyRead(in OutputRead, cause error) error {
	return fmt.Errorf("%w: trigger %s: the read of the outputs of %s is refused: %w",
		identity.ErrDenied, quote(string(in.Trigger)), in.Source.String(), cause)
}
