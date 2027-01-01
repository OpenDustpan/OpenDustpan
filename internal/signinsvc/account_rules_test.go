package signinsvc_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/internal/ldaptest"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestAccountRefusalsAreNeutral checks each error of the rules: the server
// refuses the account, the answer does not tell the person why, and the denied
// entry does.
func TestAccountRefusalsAreNeutral(t *testing.T) {
	t.Parallel()

	refused := &serviceclass.ClassifyError{
		Err: access.ErrLastSiteAdministrator, RuleID: "scr-one", PrincipalID: "prn-1",
	}

	for _, tc := range []struct {
		err         error
		cause, rule string
	}{
		{err: serviceclass.ErrUsernameUnknown, cause: signinsvc.CauseUsername, rule: ""},
		{err: serviceclass.ErrRulesUnread, cause: signinsvc.CauseRulesUnread, rule: ""},
		{err: serviceclass.ErrPrincipalUnread, cause: signinsvc.CauseRowUnread, rule: ""},
		{err: serviceclass.ErrNotClassifiable, cause: signinsvc.CauseUnclassified, rule: ""},
		{err: serviceclass.ErrPrincipalInvalid, cause: signinsvc.CauseInvalid, rule: ""},
		{err: serviceclass.ErrPrincipalNotFound, cause: signinsvc.CauseGone, rule: ""},
		{err: refused, cause: signinsvc.CauseLastAdmin, rule: "scr-one"},
	} {
		t.Run(tc.cause, func(t *testing.T) {
			t.Parallel()

			w := newWorld()
			w.accounts.err = fmt.Errorf("sign in: %w", tc.err)

			_, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), oidcAssertion(), nil))

			r := refusalOf(t, err)
			if r.Reason != signinsvc.ReasonNotTarget || r.Answer != signinsvc.AnswerRefused || !errors.Is(err, tc.err) {
				t.Errorf("refusal = %v, want the neutral reason and the error of the store", err)
			}

			checkRefusedEntry(t, w, signinsvc.ReasonNotTarget, "corp", session.MethodOIDC)

			e := &w.entries[0]
			if e.Outcome != audit.OutcomeDenied || changeOf(e, "cause") != tc.cause || changeOf(e, keyRule) != tc.rule {
				t.Errorf("entry = %s %+v, want denied with the cause %q and the rule %q",
					e.Outcome, e.Changes, tc.cause, tc.rule)
			}
		})
	}
}

// TestAccountStoreErrorIsNotARefusal checks that a store that does not answer
// the rules starts no session and is not a refusal of the person.
func TestAccountStoreErrorIsNotARefusal(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.accounts.err = errStoreStopped

	_, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), oidcAssertion(), nil))
	if !errors.Is(err, errStoreStopped) || signinsvc.IsRefusal(err) || len(w.starts) != 0 {
		t.Errorf("Complete() = %v with %d sessions, want the store error and no session", err, len(w.starts))
	}
}

// TestAccountAttempt checks what the rules and the audit log get: the username
// and the time of the sign-in, and the subject of the account.
func TestAccountAttempt(t *testing.T) {
	t.Parallel()

	w := newWorld()

	if _, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), oidcAssertion(), nil)); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	want := serviceclass.Attempt{At: testNow(), By: "system:sign-in", Username: "alice"}
	if len(w.accounts.attempts) != 1 || w.accounts.attempts[0] != want || w.accounts.subjects[0] != accountSubject {
		t.Errorf("attempts = %+v of %q, want %+v", w.accounts.attempts, w.accounts.subjects, want)
	}

	e := &w.accounts.entries[0]
	if e.Subject != accountSubject || e.Object != "principal:prn-1" || e.Namespace != audit.ServerScope ||
		!e.At.Equal(testNow()) || e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess {
		t.Errorf("entry = %+v, want a change of the principal by the account", e)
	}
}

// parallelAccounts is a store in which another sign-in makes the account just
// before this one does.
type parallelAccounts struct {
	signinsvc.Accounts

	before func()
}

func (p parallelAccounts) CreateOnSignIn(
	ctx context.Context, record principal.Principal, try serviceclass.Attempt, decide serviceclass.Decide,
	e audit.Entry,
) (serviceclass.SignInResult, error) {
	p.before()

	return p.Accounts.CreateOnSignIn(ctx, record, try, decide, e)
}

// TestParallelFirstSignIn checks a first sign-in that finds the account made by
// another one: the rules still decide.
func TestParallelFirstSignIn(t *testing.T) {
	t.Parallel()

	for username, want := range map[string]string{"alice": person, serviceName: service} {
		t.Run(username, func(t *testing.T) {
			t.Parallel()

			w := newStoreWorld(t)
			w.addRule(t)

			w.svc = w.serviceWith(t, parallelAccounts{Accounts: w.st, before: func() { w.addPerson(t, "") }})

			_, err := w.signIn(t, username)
			if signedIn := err == nil; signedIn != (want == person) {
				t.Errorf("sign-in = %v, want a session only for a person", err)
			}

			if got := w.account(t); got.kind != want || got.username != username {
				t.Errorf("stored account = %+v, want a %s with the username", got, want)
			}
		})
	}
}

// TestLDAPSignInDoesNotMatchTheTypedName checks a directory with no username
// attribute while a rule matches the typed name: the server refuses the new
// account, because it knows no username.
func TestLDAPSignInDoesNotMatchTheTypedName(t *testing.T) {
	t.Parallel()

	dir := ldaptest.Start(t)
	dir.AddUser(ldaptest.User{
		Attributes: map[string][]string{"entryUUID": {ldapUUID}}, UserName: serviceName, Password: "right",
	})

	w := newStoreWorld(t)
	w.addRule(t)

	method := newLDAPMethodWith(t, dir, func(c *ldapauth.Config) { c.UserNameAttribute = "" })

	_, err := w.svc.CompletePassword(t.Context(), &signinsvc.PasswordRequest{
		Entry: callerEntry(), Provider: ldapProvider(), Method: method, UserName: serviceName,
		Password: session.NewPassword("right"), SubjectFailureLimit: lockLimit,
	})
	if r := refusalOf(t, err); r.Reason != signinsvc.ReasonNotTarget {
		t.Errorf("refusal = %q, want %q", r.Reason, signinsvc.ReasonNotTarget)
	}

	entries := w.entries(t)
	if len(entries) == 0 {
		t.Fatal("the refusal has no audit entry")
	}

	if e := &entries[len(entries)-1]; changeOf(e, "cause") != signinsvc.CauseUsername ||
		e.Outcome != audit.OutcomeDenied {
		t.Errorf("last entry = %s %+v, want denied for an unknown username", e.Outcome, e.Changes)
	}

	const made = `SELECT subject FROM principals WHERE subject LIKE '` + ldapID + `:%'`
	if got := w.text(t, made); got != "" {
		t.Errorf("the refused sign-in made the principal %q", got)
	}

	// The text of the entries holds no password, and names the typed name
	// nowhere.
	for i := range entries {
		if text := fmt.Sprintf("%+v", entries[i]); strings.Contains(text, serviceName) {
			t.Errorf("an entry holds the typed name: %s", text)
		}
	}
}

// serviceWith returns the sign-in service of w with other accounts.
func (w storeWorld) serviceWith(t *testing.T, accountsPort signinsvc.Accounts) *signinsvc.Service {
	t.Helper()

	svc, err := signinsvc.New(signinsvc.Config{
		Bindings: &world{
			second:       mfasvc.PendingSignIn{ExpiresAt: time.Time{}, Cookie: "", Needed: false},
			secondErr:    nil,
			firsts:       nil,
			ssoNext:      false,
			ssoErr:       nil,
			stateErr:     nil,
			onState:      nil,
			mu:           sync.Mutex{},
			principalErr: nil,
			principal: principal.Principal{
				CreatedAt:   time.Time{},
				UpdatedAt:   time.Time{},
				DisabledAt:  time.Time{},
				ID:          "",
				Subject:     "",
				DisplayName: "",
				Kind:        "",
				Source:      "",
				Namespace:   "",
				GroupCount:  0,
				BreakGlass:  false,
			},
			tempAdmin:    false,
			tempAdminErr: nil,
			disableErr:   nil,
			startErr:     nil,
			auditErr:     nil,
			groupsErr:    nil,
			groupsResult: principal.GroupClaimResult{
				Added:     nil,
				Removed:   nil,
				Suspended: nil,
				Refused:   nil,
				Unmapped:  nil,
				NoMapping: false,
			},
			removalsErr:    nil,
			bindErr:        nil,
			withGroupsPort: false,
			withRemovals:   false,
			accounts: accounts{
				err:      nil,
				answer:   nil,
				rules:    serviceclass.RuleSet{Rules: nil, Unread: nil},
				created:  nil,
				subjects: nil,
				attempts: nil,
				entries:  nil,
			},
			signInInputs: nil,
			bound:        nil,
			checked:      nil,
			disabled:     nil,
			bumped:       nil,
			starts:       nil,
			startEntries: nil,
			entries:      nil,
			claims:       nil,
			claimEntries: nil,
			removals:     nil,
			removedIDs:   nil,
			auditFailed:  0,
			logs:         nil,
		},
		SecondFactor:   nil,
		NextToSSO:      nil,
		Principals:     w.principals,
		Accounts:       accountsPort,
		Disabler:       w.st,
		Generations:    w.st,
		Sessions:       w.sessions,
		Audit:          w.st,
		TempAdmins:     w.st,
		Groups:         nil,
		Removals:       nil,
		States:         w.st,
		Locks:          w.st,
		NameKeys:       w.st,
		Logger:         slog.New(slog.DiscardHandler),
		OnAuditFailure: nil,
	})
	if err != nil {
		t.Fatalf("sign-in service: %v", err)
	}

	return svc
}
