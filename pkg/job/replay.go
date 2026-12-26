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

// replay returns the job that the idempotency key of a start with edits already
// names, and false when it names none. It runs after the authorization and
// before the planner, which reads the settings and the Git host: a retry gives
// the same job also while the Git host is down. It returns ErrKeyConflict when
// the key names the job of another request.
//
// Defense in depth: the store compares the key again in the transaction of the
// create. This lookup does not rely on it, and two requests at the same time
// need it.
func (s *service) replay(
	ctx context.Context, a Actor, origin startOrigin, unit identity.Object, req *StartRequest,
) (Job, bool, error) {
	var none, next Job

	if len(req.Edits) == 0 || req.IdempotencyKey == "" {
		return none, false, nil
	}

	first, found, err := s.store.JobOfKey(ctx, unit.Namespace(), scopedKey(a.Principal.Subject, req.IdempotencyKey))
	if err != nil {
		return none, false, fmt.Errorf("find the job of the idempotency key: %w", err)
	}

	if !found {
		return none, false, nil
	}

	next.Spec.Unit, next.Spec.Edits = unit, req.Edits
	next.RequestHash = requestHash(origin.source, req, origin.starterID)
	if !SameEditStart(&first, &next) {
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
	if err := s.authorize(s.freshAccess(ctx), a, &first.Spec, req); err != nil {
		return none, false, err
	}

	return first, true, nil
}
