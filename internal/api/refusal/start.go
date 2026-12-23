package refusal

import (
	"errors"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// StartTarget returns the action and the object of the audit entry of the
// refusal err of a job start on unit: the action and the object that the
// authorizer refused, for a *job.DeniedError, the start action of the planned
// job on its unit, for a *job.StartRefusalError, and else start on unit. start is
// the action that the route needs for this start, for example the start of a
// plan. Each route that starts a job uses it, so that one refusal gives one entry
// whatever the route.
func StartTarget(err error, start identity.Action, unit identity.Object) (identity.Action, identity.Object) {
	action, object := startRefused(err)
	if action == "" {
		return start, unit
	}

	// Defense in depth: the service checks the actions on the unit of the
	// request and on its namespace only, and plans the job on that unit. This
	// check stays so that a refusal that names an object of another namespace
	// never writes its entry into the audit log of that namespace.
	if object.Namespace() != unit.Namespace() {
		return start, unit
	}

	return action, object
}

// startRefused returns the action and the object that the typed refusal in err
// names, and an empty action when err holds none.
func startRefused(err error) (identity.Action, identity.Object) {
	if denied, ok := errors.AsType[*job.DeniedError](err); ok {
		return denied.Action, denied.Object
	}

	if refused, ok := errors.AsType[*job.StartRefusalError](err); ok {
		return refused.Action, refused.Object
	}

	return "", identity.Object{}
}
