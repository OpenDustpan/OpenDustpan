package signinsvc_test

import (
	"context"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// accounts are the fake port of the service classification rules. By default
// each account is a person who signed in before, and no rule exists.
type accounts struct {
	err      error
	answer   *serviceclass.SignInResult
	rules    serviceclass.RuleSet
	created  []principal.Principal
	subjects []string
	attempts []serviceclass.Attempt
	entries  []audit.Entry
}

// NewSignInPerson implements signinsvc.Principals.
func (w *world) NewSignInPerson(in principal.SignInInput) (principal.Principal, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	p := w.principal
	p.Subject, p.Source, p.Kind = in.Subject, in.Source, principal.KindPerson

	return p, nil
}

func (w *world) CreateOnSignIn(
	_ context.Context, p principal.Principal, try serviceclass.Attempt, decide serviceclass.Decide, e audit.Entry,
) (serviceclass.SignInResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.accounts.created = append(w.accounts.created, p)

	return w.accounts.decide(p, false, try, decide, &e)
}

func (w *world) ClassifyOnSignIn(
	_ context.Context, subject string, try serviceclass.Attempt, decide serviceclass.Decide, e audit.Entry,
) (serviceclass.SignInResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.accounts.subjects = append(w.accounts.subjects, subject)

	return w.accounts.decide(w.principal, true, try, decide, &e)
}

// decide answers as a store does, with no write.
func (a *accounts) decide(
	record principal.Principal, signedIn bool, try serviceclass.Attempt, decide serviceclass.Decide, e *audit.Entry,
) (serviceclass.SignInResult, error) {
	var none serviceclass.SignInResult

	a.attempts = append(a.attempts, try)
	a.entries = append(a.entries, *e)

	if a.err != nil {
		return none, a.err
	}

	if a.answer != nil {
		return *a.answer, nil
	}

	p, err := serviceclass.NewPrincipal(serviceclass.Fields{
		Record: record, Classification: serviceclass.Classification{}, Username: "", OwnerID: "", SignedIn: signedIn,
	})
	if err != nil {
		return none, err
	}

	d, err := decide(try, a.rules, p)
	if err != nil {
		return none, err
	}

	return serviceclass.SignInResult{
		Principal: p, Decision: d, Ended: serviceclass.Ended{
			Agents: nil, Sessions: 0, Tokens: 0, Groups: 0, Grants: 0, Triggers: 0, RunningJobs: 0, WaitingJobs: 0,
		}, UsernameKept: false,
	}, nil
}
