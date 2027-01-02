package job

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
)

// SameEditStart reports whether next is a retry of the start of first, for two
// jobs with edits that have one idempotency key. The request and the stable ID
// of the unit decide, and not the whole spec: the server resolves the base
// commit and the delivery at each start, so both can differ in a retry. The hash
// covers each field that the caller sent, with the values of the edits. It holds
// the name of the unit and not its ID, and a person can make a unit again with
// the same name, so the ID is compared too.
func SameEditStart(first, next *Job) bool {
	return len(first.Spec.Edits) > 0 && len(next.Spec.Edits) > 0 && next.RequestHash != "" &&
		first.RequestHash == next.RequestHash && first.Spec.Unit.UnitID() == next.Spec.Unit.UnitID()
}

// sameStart reports whether next is a retry of the start of first. The hash of the
// request and the stable ID of the unit decide. The settings of the unit and of
// its namespace can change between a start and its retry, so the spec does not.
func sameStart(first, next *Job) bool {
	if len(first.Spec.Edits) > 0 || len(next.Spec.Edits) > 0 {
		return SameEditStart(first, next)
	}

	return next.RequestHash != "" && first.RequestHash == next.RequestHash &&
		first.Spec.Unit.UnitID() == next.Spec.Unit.UnitID()
}

// replay returns the job that the idempotency key of a start already names, and
// false when it names none. It runs after the authorization and before the
// planner, which reads the settings and the Git host, and before the read of the
// execution settings: a retry gives the same job also while the Git host is down,
// or after the profile of the unit changed or went away. It returns
// ErrKeyConflict when the key names the job of another request.
//
// Defense in depth: the store compares the key again in the transaction of the
// create. This lookup does not rely on it, and two requests at the same time
// need it.
func (s *service) replay(
	ctx context.Context, a Actor, origin startOrigin, unit identity.Object, req *StartRequest,
) (Job, bool, error) {
	var none, next Job

	if req.IdempotencyKey == "" {
		return none, false, nil
	}

	// Defense in depth: the claim can end while the service reads
	// the grants. Check it before looking up the key and before using
	// the answer, including a miss that leads to the planner.
	if deliveryErr := s.checkDelivery(ctx, origin.follows); deliveryErr != nil {
		return none, false, deliveryErr
	}

	first, found, err := s.store.JobOfKey(ctx, unit.Namespace(), scopedKey(a.Principal.Subject, req.IdempotencyKey))
	if err != nil {
		return none, false, s.checkRefusal(ctx, origin.follows,
			fmt.Errorf("find the job of the idempotency key: %w", err))
	}

	if deliveryErr := s.checkDelivery(ctx, origin.follows); deliveryErr != nil {
		return none, false, deliveryErr
	}

	if !found {
		return none, false, nil
	}

	next.Spec.Unit, next.Spec.Edits = unit, req.Edits
	next.RequestHash = requestHash(origin.source, req, origin.starterID)
	if !sameStart(&first, &next) {
		return none, false, ErrKeyConflict
	}

	// A restored row can keep the hash of the request after its owner or its
	// target changed. Defense in depth: startRequest compares the job again, and
	// this check does not rely on it. It comes first, so the actions below are
	// those of a job of this trigger.
	if f := origin.follows; f != nil && !f.matches(&first) {
		return none, false, ErrKeyConflict
	}

	// The key and the hash hold the subject of the caller. A new principal with that
	// subject must not get the job of the old one.
	starterID, err := s.creationID(ctx, a, origin)
	if err != nil {
		return none, false, err
	}

	if first.StartedByID != starterID {
		return none, false, ErrKeyConflict
	}

	// Defense in depth: preAuthorize ran, and it accepts the start action of
	// any executor. This check asks for the actions of the job itself, so a
	// caller who lost them gets no answer with the job. The fresh access makes
	// it read the roles and the groups again, also when the request keeps old ones.
	if err := s.checkStartWrite(ctx, a, req, &first, origin); err != nil {
		return none, false, err
	}

	return first, true, nil
}
