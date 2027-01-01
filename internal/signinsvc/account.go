package signinsvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// classifiedBy is the actor of a classification that a sign-in makes.
const classifiedBy = "system:sign-in"

// Causes of a refused account, in the audit entry. The answer of the server
// never holds one: it has ReasonNotTarget for each of them, so that the text
// does not tell an anonymous caller that a rule or a classification exists.
const (
	CauseService      = "the principal is a service principal"
	CauseClassified   = "a service classification rule made the account a service principal"
	CauseUsername     = "the identity provider gave no username, and a service classification rule exists"
	CauseRulesUnread  = "the server cannot read a service classification rule"
	CauseRowUnread    = "the server cannot read the stored values of the account"
	CauseLastAdmin    = "the classification would leave no site administrator who can sign in"
	CauseUnclassified = "no rule may change the principal"
	CauseInvalid      = "the account is not a valid external principal"
	CauseGone         = "the principal of the account does not exist"
)

// Accounts keeps the accounts of the identity providers and runs the service
// classification rules on them. serviceclass.PrincipalStore documents the
// methods.
type Accounts interface {
	// CreateOnSignIn is serviceclass.PrincipalStore.CreateOnSignIn.
	CreateOnSignIn(
		ctx context.Context, p principal.Principal, try serviceclass.Attempt, decide serviceclass.Decide,
		e audit.Entry,
	) (serviceclass.SignInResult, error)
	// ClassifyOnSignIn is serviceclass.PrincipalStore.ClassifyOnSignIn.
	ClassifyOnSignIn(
		ctx context.Context, subject string, try serviceclass.Attempt, decide serviceclass.Decide, e audit.Entry,
	) (serviceclass.SignInResult, error)
}

// accountError is the cause of a refused account. Only the audit entry and the
// server log hold it.
type accountError struct {
	err         error
	cause       string
	ruleID      serviceclass.RuleID
	principalID string
}

// Error implements error.
func (e *accountError) Error() string { return e.cause }

// Unwrap returns the error of the store, or nil.
func (e *accountError) Unwrap() error { return e.err }

// accountChanges returns the changes that the audit entry of a refused sign-in
// gets from its cause: why the server refused the account, the principal and the
// rule. It returns nil for another cause.
func accountChanges(cause error) []audit.Change {
	refused, ok := errors.AsType[*accountError](cause)
	if !ok {
		return nil
	}

	changes := []audit.Change{change("cause", refused.cause)}
	if refused.principalID != "" {
		changes = append(changes, change("principal", refused.principalID))
	}

	if refused.ruleID != "" {
		changes = append(changes, change("classificationRule", string(refused.ruleID)))
	}

	return changes
}

// signInAccount finds or makes the principal of the account of req and runs the
// service classification rules on it. It returns the principal of a person, or
// the refusal, or the error of a store. e is the entry of the sign-in.
//
// The username of the account comes from the Assertion, so from the identity
// provider only.
func (s *Service) signInAccount(
	ctx context.Context, req *Request, e *audit.Entry, source principal.Source,
) (principal.Principal, *refusal, error) {
	var none serviceclass.SignInResult

	in := principal.SignInInput{Subject: e.Subject, Source: source, Names: req.Assertion.Names, Create: false}

	p, _, err := s.cfg.Principals.SignInPrincipal(ctx, *e, in)
	if errors.Is(err, principal.ErrNotFound) && req.Provider.AutoCreate {
		res, createErr := s.createAccount(ctx, req, e, in)
		if !errors.Is(createErr, principal.ErrAlreadyExists) {
			return s.accountResult(ctx, req, res, createErr)
		}

		// A parallel first sign-in of the same account made the principal.
		p, _, err = s.cfg.Principals.SignInPrincipal(ctx, *e, in)
	}

	// A service principal gets no session, but the store keeps its last
	// username, so that an administrator sees a rename.
	if err != nil && !enabledService(p, err) {
		return s.accountResult(ctx, req, none, err)
	}

	res, err := s.cfg.Accounts.ClassifyOnSignIn(
		ctx, e.Subject, s.attempt(req), serviceclass.DecideSignIn, s.accountEntry(e, p.ID),
	)

	return s.accountResult(ctx, req, res, err)
}

// enabledService reports whether err refused p only because it is a service
// principal.
func enabledService(p principal.Principal, err error) bool {
	return errors.Is(err, principal.ErrNotSignInTarget) && p.Kind == principal.KindService && p.DisabledAt.IsZero()
}

// createAccount stores the principal of a new account. The store decides the
// kind in the transaction of the insert, so the principal is never a person
// before a rule classifies it.
func (s *Service) createAccount(
	ctx context.Context, req *Request, e *audit.Entry, in principal.SignInInput,
) (serviceclass.SignInResult, error) {
	p, err := s.cfg.Principals.NewSignInPerson(in)
	if err != nil {
		return serviceclass.SignInResult{}, err
	}

	return s.cfg.Accounts.CreateOnSignIn(
		ctx, p, s.attempt(req), serviceclass.DecideSignIn, s.accountEntry(e, p.ID),
	)
}

// attempt returns the sign-in for the rules.
func (s *Service) attempt(req *Request) serviceclass.Attempt {
	return serviceclass.Attempt{At: s.cfg.Sessions.Now(), By: classifiedBy, Username: req.Assertion.UserName}
}

// accountEntry returns the audit entry of a change of the principal id that the
// sign-in with the entry e makes.
func (s *Service) accountEntry(e *audit.Entry, id string) audit.Entry {
	out := *e
	out.At = s.cfg.Sessions.Now()
	out.Namespace = audit.ServerScope
	out.Kind = audit.KindChange
	out.Outcome = audit.OutcomeSuccess
	out.Object = principal.Ref(id)

	return out
}

// accountResult returns the person of res, the refusal of the account, or the
// error err of a store. A result that is not a person is a refusal.
func (s *Service) accountResult(
	ctx context.Context, req *Request, res serviceclass.SignInResult, err error,
) (principal.Principal, *refusal, error) {
	var none principal.Principal

	subject := req.Assertion.Subject

	if err != nil {
		if refused := accountRefusal(err); refused != nil {
			return none, notTarget(subject, refused), nil
		}

		reason := principalRefusal(err)
		if reason == "" {
			return none, nil, fmt.Errorf("find the principal of a sign-in: %w", err)
		}

		if reason == ReasonTargetLookup {
			s.cfg.Logger.WarnContext(ctx, "sign-in refused: the read of the temporary administrators failed",
				slog.String("provider", req.Provider.ID), slog.String("cause", causeType(err)))
		}

		return none, principalRefusalOf(reason, subject, err), nil
	}

	f := res.Principal.Fields()

	// The decision and the stored kind must both say that the account is a
	// person. Fail closed on each other value, and on no value.
	if res.Decision.Outcome() != serviceclass.OutcomePerson || f.Record.Kind != principal.KindPerson {
		cause := CauseService
		if res.Decision.Outcome() == serviceclass.OutcomeClassified {
			cause = CauseClassified
		}

		return none, notTarget(subject, &accountError{
			err: nil, cause: cause, ruleID: f.Classification.RuleID(), principalID: f.Record.ID,
		}), nil
	}

	return f.Record, nil, nil
}

// notTarget returns the refusal of the account subject for the cause refused.
// The person sees ReasonNotTarget only.
func notTarget(subject string, refused *accountError) *refusal {
	return &refusal{reason: ReasonNotTarget, answer: AnswerRefused, idpSubject: subject, cause: refused}
}

// accountRefusal returns the cause of a refused account for the error err of
// the rules, or nil for another error.
func accountRefusal(err error) *accountError {
	out := &accountError{err: err, cause: "", ruleID: "", principalID: ""}

	if refused, ok := errors.AsType[*serviceclass.ClassifyError](err); ok {
		out.ruleID, out.principalID = refused.RuleID, refused.PrincipalID
	}

	for _, c := range []struct {
		err   error
		cause string
	}{
		{err: serviceclass.ErrUsernameUnknown, cause: CauseUsername},
		{err: serviceclass.ErrRulesUnread, cause: CauseRulesUnread},
		{err: serviceclass.ErrPrincipalUnread, cause: CauseRowUnread},
		{err: access.ErrLastSiteAdministrator, cause: CauseLastAdmin},
		{err: serviceclass.ErrNotClassifiable, cause: CauseUnclassified},
		{err: serviceclass.ErrPrincipalInvalid, cause: CauseInvalid},
		{err: serviceclass.ErrPrincipalNotFound, cause: CauseGone},
	} {
		if errors.Is(err, c.err) {
			out.cause = c.cause

			return out
		}
	}

	return nil
}
