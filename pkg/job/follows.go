package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errFollowsUnavailable means that the server could not finish a check of an
// automatic start, for example because the database did not answer. The start
// is refused, but it is not a denial: the caller can try it again.
var errFollowsUnavailable = errors.New("the server cannot check the automatic start now")

// followsClaim identifies one delivery. Key must bind the upstream state
// version to this trigger. Unit includes the stable ID of the target.
type followsClaim struct {
	Kind    string
	Enabled bool
	Trigger TriggerRef
	Unit    identity.Object
	RunAsID string
	Key     string
	Reason  string
}

// followsService reports the result of reading and validating the stored
// principal. The reader must check the full record before setting Valid.
// Keep the principal store and its dependencies out of the launcher.
type followsService struct {
	ID         string
	Subject    string
	Namespace  namespace.Name
	Service    bool
	NonBuiltin bool
	Enabled    bool
	Valid      bool
}

// Only server composition can supply Read. It must read the current trigger
// for the event, verify the upstream edge and key, and get the principal by
// the stored ID. Never derive the result from a start request. Read returns an
// error that wraps identity.ErrDenied when the trigger or the principal does
// not exist. Any other error is an outage.
type followsAdmission struct {
	// Server composition must supply access.WithoutRequestCache. The job
	// service also runs outside HTTP, where no handler clears the cache.
	WithoutRequestCache func(context.Context) context.Context
	Subject             string
	Expected            followsClaim
	Read                func(context.Context) (followsClaim, followsService, error)
}

// Build a runner plan from the server selection. No other request fields
// or credentials can enter this path.
func (f *followsAdmission) plan() (Actor, StartRequest) {
	var a Actor
	a.Principal.Subject = f.Subject
	a.Principal.Kind = identity.KindService
	a.Principal.Credential = identity.CredentialServer
	var req StartRequest
	ref := f.Expected.Trigger
	req.Trigger = &ref
	req.Unit = f.Expected.Unit
	req.IdempotencyKey = f.Expected.Key
	req.Reason = f.Expected.Reason
	req.Source = SourceTrigger
	req.Operation = OperationPlan
	req.Executor = ExecutorRunner
	return a, req
}

// Defense in depth: the selection can change after the server resolves
// the actor. Check both directions of the principal mapping again.
func (f *followsAdmission) check(ctx context.Context) error {
	want := f.Expected
	// Defense in depth: no constructor of pkg/identity gives a unit ID to an
	// object that is not a unit. The kind check stays for a new constructor.
	if _, err := identity.ParsePrincipalObject(want.RunAsID); err != nil ||
		!want.Unit.IsUnit() || want.Unit.UnitID() == "" || want.Key == "" || want.Trigger.Validate() != nil {
		return identity.ErrDenied
	}
	got, p, err := f.Read(ctx)
	if err != nil {
		return fmt.Errorf("read the evidence: %w", err)
	}
	if got != want || got.Kind != "follows" || !got.Enabled {
		return identity.ErrDenied
	}
	return f.checkService(&p)
}

func (f *followsAdmission) checkService(p *followsService) error {
	want := f.Expected
	if p.ID != want.RunAsID || p.Subject != f.Subject || p.Namespace != want.Unit.Namespace() ||
		!p.Service || !p.NonBuiltin || !p.Enabled || !p.Valid {
		return identity.ErrDenied
	}
	return nil
}

func (s *service) admitFollows(ctx context.Context, a Actor, req *StartRequest, f *followsAdmission) error {
	if identity.IsNamespaceServiceSubject(f.Subject) {
		return identity.ErrDenied
	}
	if err := s.preAuthorize(ctx, a, req.Unit.WithUnitID(""), req); err != nil {
		return s.followsRefusal(ctx, f, err)
	}
	return s.verifyFollows(ctx, a, f)
}

func (s *service) verifyFollows(ctx context.Context, a Actor, f *followsAdmission) error {
	if err := f.check(ctx); err != nil {
		return s.followsRefusal(ctx, f, err)
	}
	id, err := s.starterIDOf(ctx, a)
	if err != nil {
		return s.followsRefusal(ctx, f, err)
	}
	if id != f.Expected.RunAsID {
		return identity.ErrDenied
	}
	return nil
}

// checkRefusal returns err for a start that a caller made, and the fixed error
// of followsRefusal for an automatic start.
func (s *service) checkRefusal(ctx context.Context, f *followsAdmission, err error) error {
	if f == nil {
		return err
	}
	return s.followsRefusal(ctx, f, err)
}

// followsRefusal returns the fixed error for a failed check. The text of err
// can hold driver text or name an object, so only the log gets it. Evidence that
// is not valid denies, and the log names it, because the server selected it. A
// canceled start is no failure of a check, so the log does not get it.
func (s *service) followsRefusal(ctx context.Context, f *followsAdmission, err error) error {
	switch {
	case errors.Is(err, identity.ErrDenied):
		return identity.ErrDenied
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%w: %w", errFollowsUnavailable, context.Canceled)
	}
	s.log.ErrorContext(ctx, "check an automatic start", slog.String("trigger", f.Expected.Trigger.ID),
		slog.String("error", err.Error()))
	if errors.Is(err, ErrInvalid) {
		return identity.ErrDenied
	}
	return errFollowsUnavailable
}

// codeRefusal returns err, the error of the commit of a start, for the caller. An
// automatic start gets the refusals whose text the server makes, so that it can tell a
// missing ref from an outage and knows the wait. A job that this server cannot run gives
// ErrUnsupported, and the log has the reason. Every other error goes through
// followsRefusal, because it can hold text of a driver or of a Git host.
func (s *service) codeRefusal(ctx context.Context, f *followsAdmission, err error) error {
	if f == nil {
		return err
	}
	if e, ok := errors.AsType[*RefNotFoundError](err); ok {
		return e
	}
	if e, ok := errors.AsType[*SourceUnavailableError](err); ok {
		return e
	}
	if e, ok := errors.AsType[*SourceLimitError](err); ok {
		return e
	}
	unsupported := errors.Is(err, ErrUnsupported)
	if errors.Is(err, ErrKeyConflict) {
		return ErrKeyConflict
	}
	err = s.followsRefusal(ctx, f, err)
	if unsupported {
		// A later start gets the same answer, so it is not an outage.
		return ErrUnsupported
	}
	return err
}

// A restored row can keep the original request hash after its owner or
// target changes. Do not return that job to the current service on replay.
func (f *followsAdmission) matches(j *Job) bool {
	return j.Source == SourceTrigger && j.StartedBy == f.Subject && j.StartedByID == f.Expected.RunAsID &&
		j.Trigger != nil && *j.Trigger == f.Expected.Trigger && j.Spec.Unit == f.Expected.Unit &&
		j.Spec.Operation == OperationPlan && j.Spec.Executor == ExecutorRunner
}
