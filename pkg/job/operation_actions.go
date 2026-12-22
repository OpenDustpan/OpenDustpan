package job

import (
	"context"
	"errors"

	"opendustpan.org/opendustpan/pkg/identity"
)

// Manual triggers and drift checks also use the API source. Keep their
// existing authorization sequence.
func directStart(source SourceKind, req *StartRequest) bool {
	return source == SourceAPI && req.Trigger == nil && req.Purpose == PurposeNone
}

// authorizeReference checks the name before the unit resolver can disclose
// a missing unit or a read failure. Never trust a caller's stable ID.
// Defense in depth: the HTTP handler checks the operation too. The service
// checks the resolved unit again before it reads the settings.
func (s *service) authorizeReference(ctx context.Context, a Actor, source SourceKind, req *StartRequest) error {
	if !directStart(source, req) {
		return nil
	}
	err := s.preAuthorize(ctx, a, req.Unit.WithUnitID(""), req)
	if denied, ok := errors.AsType[*DeniedError](err); ok {
		return &referenceDenialError{denied: denied}
	}
	return err
}

// Keep the same text as a missing unit. The audit recorder still needs
// the action and object of the denial.
type referenceDenialError struct{ denied *DeniedError }

func (*referenceDenialError) Error() string   { return identity.ErrDenied.Error() + ": " + errNoUnit }
func (e *referenceDenialError) Unwrap() error { return e.denied }

// A direct start binds the principal before the planner reads settings.
// An empty ID can be a valid result, so keep the binding separately.
type startOrigin struct {
	source    SourceKind
	starterID string
	bound     bool
}

func (s *service) startOrigin(
	ctx context.Context,
	a Actor,
	source SourceKind,
	unit identity.Object,
	req *StartRequest,
) (startOrigin, error) {
	if err := s.authorizeFields(ctx, a, unit, req); err != nil {
		return startOrigin{}, err
	}
	origin := startOrigin{source: source, starterID: "", bound: directStart(source, req)}
	if origin.bound {
		id, err := s.starterIDOf(ctx, a)
		if err != nil {
			return startOrigin{}, err
		}
		origin.starterID = id
	}
	return origin, nil
}

// Other sources keep the principal lookup at creation.
func (s *service) creationID(ctx context.Context, a Actor, origin startOrigin) (string, error) {
	if origin.bound {
		return origin.starterID, nil
	}
	return s.starterIDOf(ctx, a)
}

// checkStartWrite checks the current grants before each create, including
// the retry without dispatch. Defense in depth: the earlier checks protect
// reads. A grant can change while the policy runs.
func (s *service) checkStartWrite(ctx context.Context, a Actor, req *StartRequest, j *Job, origin startOrigin) error {
	if !origin.bound {
		return nil
	}
	// A new principal with the same subject must not authorize the job
	// of the old principal. A starter without a record keeps the empty ID.
	needs, err := StartRequirements(j.Spec, req.BreakGlass)
	if err != nil {
		return err
	}
	id, err := s.starterIDOf(ctx, a)
	if err != nil {
		return err
	}
	if id != j.StartedByID {
		return &identity.DeniedError{Subject: a.Principal.Subject, Action: needs[0].Action, Object: j.Spec.Unit}
	}
	needs = append(needs, RequestRequirements(req, j.Spec.Unit)...)
	return s.authorizeAll(ctx, a, needs)
}
