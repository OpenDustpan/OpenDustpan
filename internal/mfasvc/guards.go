package mfasvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
)

// guards holds the checks of a caller that changes the factors of another
// person, and the entry of each refusal. The services of this package share
// them.
type guards struct {
	audit Auditor
	now   func() time.Time
	log   *slog.Logger
	// authz decides the action of the route on the installation. Nil means
	// that only an administrator passes the check of the action.
	authz identity.Authorizer
	// reach reads the reaches that checkTargetReach compares. Nil refuses.
	reach *access.ReachConfig
	// freshWindow returns the freshness window. Nil means a window of 0.
	freshWindow func(ctx context.Context) time.Duration
}

// checkManagePrincipals refuses a caller that does not hold
// server:manage-principals on the installation. The refusal entry has the
// action refused. With no Authorizer wired, only an administrator of the
// identity layer passes. A caller with no principal record refuses. This
// fails closed.
func (s *guards) checkManagePrincipals(ctx context.Context, a *Actor, refused, object string) error {
	return s.checkAction(ctx, a, identity.ActionServerManagePrincipals, refused, object)
}

// checkAction refuses a caller that does not hold action on the installation,
// with the rules of checkManagePrincipals.
func (s *guards) checkAction(ctx context.Context, a *Actor, action identity.Action, refused, object string) error {
	// Defense in depth: the HTTP handler always sets the caller of a change of
	// a break-glass account. This check stays so that a new caller with no
	// principal record is refused and never reaches the authorizer.
	if a.Caller == nil {
		return s.refuse(ctx, a.Entry, on(refused, object), "the caller does not hold the action",
			fmt.Errorf("%w: the caller has no principal record", identity.ErrDenied))
	}

	if s.authz == nil {
		// Defense in depth: the Config keeps the Authorizer optional, so a
		// Service can be built without one. This check stays so that such a
		// Service lets only an administrator rotate a break-glass passkey.
		if a.Caller.Admin {
			return nil
		}

		return s.refuse(ctx, a.Entry, on(refused, object), "the caller does not hold the action",
			fmt.Errorf("%w: only an administrator makes this change "+
				"when the service cannot check the action", identity.ErrDenied))
	}

	err := s.authz.Authorize(ctx, *a.Caller, action, identity.ServerObject())
	if err != nil {
		return s.refuse(ctx, a.Entry, on(refused, object), "the caller does not hold the action",
			fmt.Errorf("%w: %s does not hold %s on the installation: %w",
				identity.ErrDenied, a.Caller.Subject, action, err))
	}

	return nil
}

// checkFreshSignIn refuses a caller whose console session has no sign-in in
// the window: a zero time, a sign-in older than the window, and a sign-in
// after now all refuse, and so does an actor whose fresh step did not count
// (Actor.Fresh), for example a sign-in with a recovery code. The HTTP adapter checks the same session; this check
// does not rely on it. The window is the fresh-authentication window of the session
// policy, passed through Config.FreshWindow; no second window exists. With no
// window wired, or a window of 0, no sign-in is fresh: this fails closed. The
// refusal entry has the action refused.
func (s *guards) checkFreshSignIn(ctx context.Context, a *Actor, refused, object string) error {
	var window time.Duration
	if s.freshWindow != nil {
		window = s.freshWindow(ctx)
	}

	if a.Fresh && sessionauth.Fresh(s.now(), a.SignedInAt, window) {
		return nil
	}

	return s.refuse(ctx, a.Entry, on(refused, object), "no fresh sign-in",
		fmt.Errorf("%w: the sign-in of the console session of the caller is missing or older than %s",
			identity.ErrDenied, window))
}

// checkTargetReach returns nil only when the reach of the caller covers the
// reach of the person personID, as Service.checkReach of the local user
// service does for a reset. A rotation hands the caller the account at its
// next sign-in, so the caller must already hold what the person holds. An
// empty ID, a caller with no principal, no reach config and a reach that
// cannot be read refuse with mfa.ErrOutsideReach. Each refusal writes one
// denial entry through refuse. If that write fails, the error still holds
// mfa.ErrOutsideReach, so the rotation is refused.
func (s *guards) checkTargetReach(ctx context.Context, a *Actor, refused, object, personID string) error {
	const cause = "the reach of the caller does not cover the reach of the person"

	err := s.coverReach(ctx, a.PrincipalID, personID)
	if err == nil {
		return nil
	}

	return s.refuse(ctx, a.Entry, on(refused, object), cause, err)
}

// coverReach compares the reach of the principal holder with the reach of the
// principal target. It wraps each failure in mfa.ErrOutsideReach.
func (s *guards) coverReach(ctx context.Context, holder, target string) error {
	// Defense in depth: RotatePasskey and the HTTP adapter refuse an empty ID
	// and a caller with no principal. These checks stay so that a new caller
	// cannot reach a reach read with an empty ID, and they do not rely on them.
	// No exported method reaches this check alone, because RotatePasskey
	// refuses both empty IDs first, so its test calls coverReach directly.
	if holder == "" || target == "" {
		return fmt.Errorf("%w: the caller or the person has no principal ID", mfa.ErrOutsideReach)
	}

	if s.reach == nil {
		return fmt.Errorf("%w: the service has no reach config", mfa.ErrOutsideReach)
	}

	callerReach, err := access.ReachOf(ctx, *s.reach, holder)
	if err != nil {
		return fmt.Errorf("%w: read the reach of the caller: %w", mfa.ErrOutsideReach, err)
	}

	personReach, err := access.TargetReachOf(ctx, *s.reach, target)
	if err != nil {
		return fmt.Errorf("%w: read the reach of the person: %w", mfa.ErrOutsideReach, err)
	}

	missing, err := callerReach.Missing(ctx, personReach)
	if err != nil {
		return fmt.Errorf("%w: compare the reaches: %w", mfa.ErrOutsideReach, err)
	}

	if len(missing) > 0 {
		return access.WithBreakGlassHint(ctx, mfa.ErrOutsideReach, callerReach, personReach, missing)
	}

	return nil
}

// entry returns the entry of base of the action on object at the time of the
// service, with the kind and the outcome.
func (s *guards) entry(base audit.Entry, action, object string, kind audit.Kind, outcome audit.Outcome) audit.Entry {
	e := base
	e.At = s.now()
	e.Namespace = audit.ServerScope
	e.Kind = kind
	e.Outcome = outcome
	e.Action = action
	e.Object = object

	return e
}

// target is the action and the object of an audit entry.
type target struct {
	action string
	object string
}

// on returns the target of action on object.
func on(action, object string) target {
	return target{action: action, object: object}
}

// denyTimeout is the longest time that the append of a refusal takes.
const denyTimeout = 5 * time.Second

// finishTimeout is the longest time that the checks of the end of a sign-in
// take. It applies also to a client that waits.
const finishTimeout = 10 * time.Second

// refuse appends the entry of a refusal of the target with the cause, and
// returns err. A refusal that shows a check of a response or of the owner of
// a ceremony is a security entry. A refused append joins its error to err:
// the refusal changed nothing, and the caller still refuses.
func (s *guards) refuse(ctx context.Context, base audit.Entry, tg target, cause string, err error) error {
	outcome := audit.OutcomeDenied
	if errors.Is(err, mfa.ErrUnavailable) {
		outcome = audit.OutcomeFailure
	}

	kind := audit.KindChange
	if errors.Is(err, mfa.ErrVerification) || errors.Is(err, mfa.ErrWrongPerson) ||
		errors.Is(err, mfa.ErrSuspended) {
		kind = audit.KindSecurity
	}

	e := s.entry(base, tg.action, tg.object, kind, outcome)
	e.Changes = []audit.Change{{Key: causeKey, Old: nil, New: cause, Layer: "", TakesEffect: ""}}

	// A client that goes away cannot stop the entry of its own refusal.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), denyTimeout)
	defer cancel()

	if errors.Is(err, access.ErrLastSiteAdministrator) {
		// The provider and the settings routes write the same reason, so one
		// search finds each refusal of the rule.
		e.Reason = errcode.AccessLastSiteAdministrator
	}

	if _, appendErr := s.audit.AppendServer(ctx, e); appendErr != nil {
		s.log.ErrorContext(ctx, "append the audit entry of a passkey refusal", slog.String("action", tg.action),
			slog.String("error", appendErr.Error()))

		return errors.Join(err, fmt.Errorf("append the audit entry of a refusal: %w", appendErr))
	}

	return err
}

// refuseNilActor appends the denial entry of a call with a nil Actor for the
// refused action, and returns ErrMissingActor. With no Actor there is no
// caller and no request data, so the entry has the subject of the server and
// the API channel. A refused append is joined to ErrMissingActor, so the
// caller still refuses.
func (s *guards) refuseNilActor(ctx context.Context, refused string) error {
	base := audit.Entry{
		At: time.Time{}, Namespace: audit.ServerScope, Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: "", Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "",
		UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeDenied,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "",
		JobID: "", Reason: "", Origin: nil,
	}

	return s.refuse(ctx, base, on(refused, unknownObject), "no actor", ErrMissingActor)
}
