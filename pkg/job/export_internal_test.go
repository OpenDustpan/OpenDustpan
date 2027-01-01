package job

import "context"

type (
	FollowsService   = followsService
	FollowsClaim     = followsClaim
	FollowsAdmission = followsAdmission
)

// ErrFollowsUnavailable is the error of a check that the server cannot finish.
var ErrFollowsUnavailable = errFollowsUnavailable

// CheckFollows runs the checks of the evidence alone.
func CheckFollows(ctx context.Context, f FollowsAdmission) error { return f.check(ctx) }

// TriggerRequestHash is the hash of an automatic start.
func TriggerRequestHash(req StartRequest, starterID string) string {
	return requestHash(SourceTrigger, &req, starterID)
}

func StartFollows(ctx context.Context, starter Starter, f FollowsAdmission) (Job, bool, error) {
	s, ok := starter.(*service)
	if !ok {
		return Job{}, false, ErrInvalid
	}
	var a Actor
	var req StartRequest
	return s.startRequest(ctx, a, req, &f)
}

var (
	ErrDeliveryProof   = errDeliveryProof
	ErrDeliveryLost    = errDeliveryLost
	ErrDeliveryExpired = errDeliveryExpired
)
