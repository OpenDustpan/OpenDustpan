package job

import "context"

type (
	FollowsService   = followsService
	FollowsClaim     = followsClaim
	FollowsAdmission = followsAdmission
)

func StartFollows(ctx context.Context, starter Starter, f FollowsAdmission) (Job, bool, error) {
	s, ok := starter.(*service)
	if !ok {
		return Job{}, false, ErrInvalid
	}
	var a Actor
	var req StartRequest
	return s.startRequest(ctx, a, req, &f)
}
