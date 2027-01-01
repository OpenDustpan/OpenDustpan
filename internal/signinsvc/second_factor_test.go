package signinsvc_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// asked is the answer of a gate that asks for a second factor.
func asked() mfasvc.PendingSignIn {
	return mfasvc.PendingSignIn{ExpiresAt: testNow().Add(mfa.PendingLifetime), Cookie: "sealed", Needed: true}
}

// wantPending fails unless res, the result of a sign-in with no error, is a
// pending sign-in and no session started.
func wantPending(t *testing.T, w *world, res *signinsvc.Result) {
	t.Helper()

	if !res.Pending.Needed || res.Session.ID != "" || res.Secret.Reveal() != "" || len(w.starts) != 0 {
		t.Fatalf("result = needed %t, session %q, %d starts; want a pending sign-in and no session",
			res.Pending.Needed, res.Session.ID, len(w.starts))
	}
}

func TestLocalPasswordThatNeedsASecondFactorGivesNoSession(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.second = asked()

	req := localRequest()
	req.SecondFactorRequired = true
	req.Counts = []authgate.PasswordCount{{Name: "digest", Source: "192.0.2.1"}}

	res, err := w.service(t).CompleteLocal(t.Context(), req)
	if err != nil {
		t.Fatalf("sign in: %v", err)
	}

	wantPending(t, w, &res)

	f := w.firsts[0]
	if f.PersonID != "prn-1" || f.Generation != 7 || !f.SSOProviderExists ||
		!f.LocalPasswordSet || len(f.Counts) != 1 {
		t.Fatalf("first factor = %+v, want the person, the generation of the record and the counts", f)
	}
}

// TestLocalPasswordThatNeedsASecondFactorFailsClosed gives the service a gate
// that asks for no factor, for a password that must not be enough.
func TestLocalPasswordThatNeedsASecondFactorFailsClosed(t *testing.T) {
	t.Parallel()

	w := newWorld()
	req := localRequest()
	req.SecondFactorRequired = true

	_, err := w.service(t).CompleteLocal(t.Context(), req)
	if r := refusalOf(t, err); r.Reason != signinsvc.ReasonSecondFactor || r.Answer != signinsvc.AnswerFailed {
		t.Fatalf("refusal = %+v, want %q", r, signinsvc.ReasonSecondFactor)
	}

	if len(w.starts) != 0 || len(w.entries) != 1 {
		t.Fatalf("%d sessions and %d entries, want no session and 1 entry", len(w.starts), len(w.entries))
	}
}

// TestGateErrorGivesNoSession checks both password methods.
func TestGateErrorGivesNoSession(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.secondErr = mfa.ErrUnavailable

	if _, err := w.service(t).CompleteLocal(t.Context(), localRequest()); !errors.Is(err, mfa.ErrUnavailable) {
		t.Errorf("local password = %v, want ErrUnavailable", err)
	}

	h := newPasswordHarness(t, nil)
	h.w.secondErr = mfa.ErrUnavailable

	if _, err := h.signIn(t, "alice", "right"); !errors.Is(err, mfa.ErrUnavailable) {
		t.Errorf("directory password = %v, want ErrUnavailable", err)
	}

	if len(w.starts) != 0 || len(h.w.starts) != 0 {
		t.Errorf("sessions = %d and %d, want none", len(w.starts), len(h.w.starts))
	}
}

// TestDirectoryPasswordOfAnUnreadablePerson checks that a password whose person
// cannot be read gives the answer of the missing store, one denial and no
// session.
func TestDirectoryPasswordOfAnUnreadablePerson(t *testing.T) {
	t.Parallel()

	h := newPasswordHarness(t, nil)
	h.w.stateErr = errStoreStopped

	if _, err := h.signIn(t, "alice", "right"); !errors.Is(err, mfa.ErrUnavailable) {
		t.Errorf("sign-in = %v, want ErrUnavailable", err)
	}

	denials := 0

	for i := range h.w.entries {
		if h.w.entries[i].Action == mfasvc.ActionSecondFactorRefused &&
			h.w.entries[i].Outcome == audit.OutcomeDenied && !h.w.entries[i].At.IsZero() {
			denials++
		}
	}

	if denials != 1 || len(h.w.starts) != 0 || len(h.w.firsts) != 0 {
		t.Errorf("%d denials, %d sessions and %d gate calls, want 1 denial and no session",
			denials, len(h.w.starts), len(h.w.firsts))
	}
}

// TestDirectoryPasswordThatNeedsASecondFactor checks the facts that the gate
// gets, and that only a full sign-in clears the counts: a person who has the
// password and no factor stops at the lock.
func TestDirectoryPasswordThatNeedsASecondFactor(t *testing.T) {
	t.Parallel()

	h := newPasswordHarness(t, nil)
	h.w.second = asked()
	h.w.ssoErr = errDirectoryDown

	for range lockLimit {
		if len(h.w.firsts) == lockLimit-1 {
			break
		}

		res, err := h.signIn(t, "alice", "right")
		if err != nil {
			t.Fatalf("sign in: %v", err)
		}

		wantPending(t, h.w, &res)
	}

	checkDirectoryFirst(t, &h.w.firsts[0])

	h.failTimes(t, "alice", 1)

	if _, err := h.signIn(t, "alice", "right"); refusalReason(t, err) != signinsvc.ReasonNameLocked {
		t.Errorf("sign-in %d = %v, want the lock of the name", lockLimit+1, err)
	}
}

// checkDirectoryFirst fails unless f is the first factor of alice at the
// directory.
func checkDirectoryFirst(t *testing.T, f *mfasvc.FirstFactor) {
	t.Helper()

	if f.PersonID != "prn-1" || f.Provider != ldapID || f.Generation != 5 ||
		len(f.Counts) != 2 || f.Counts[0].Name == "" || f.Counts[0].Name == f.Counts[1].Name {
		t.Fatalf("first factor = %+v, want the person, the generation and the counts of the name and the person", f)
	}

	// The facts about the providers could not be read: the strict value counts.
	if !f.SSOProviderExists || !f.LocalPasswordSet {
		t.Errorf("facts = %t, %t; want the strict values after an error", f.SSOProviderExists, f.LocalPasswordSet)
	}
}

// TestSSOSignInAsksForNoSecondFactor checks that the gate gets no sign-in of a
// provider that is no password method.
func TestSSOSignInAsksForNoSecondFactor(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.second = asked()

	res, err := w.service(t).Complete(t.Context(), requestOf(oidcProvider(), oidcAssertion(), nil))
	if err != nil || res.Pending.Needed || len(w.starts) != 1 || len(w.firsts) != 0 {
		t.Fatalf("result = needed %t, %d sessions, %d gate calls, %v; want a session and no gate call",
			res.Pending.Needed, len(w.starts), len(w.firsts), err)
	}
}

func TestNewNeedsStatesForTheGate(t *testing.T) {
	t.Parallel()

	w := newWorld()

	_, err := signinsvc.New(signinsvc.Config{
		Bindings:       w,
		Principals:     w,
		Accounts:       w,
		Disabler:       w,
		Generations:    w,
		Sessions:       w,
		Audit:          w,
		TempAdmins:     w,
		Groups:         nil,
		Removals:       nil,
		States:         nil,
		SecondFactor:   w.gate(),
		NextToSSO:      nil,
		Locks:          nil,
		NameKeys:       nil,
		Logger:         slog.New(w.logs),
		OnAuditFailure: nil,
	})
	if !errors.Is(err, signinsvc.ErrMissingDependency) {
		t.Fatalf("New() = %v, want ErrMissingDependency", err)
	}
}

// TestClosedConnectionKeepsTheRefusals checks that a client that goes away
// cannot stop the entry of its refused sign-in.
func TestClosedConnectionKeepsTheRefusals(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	h := newPasswordHarness(t, nil)
	h.w.stateErr, h.w.onState = errStoreStopped, cancel

	_, err := h.svc.CompletePassword(ctx, &signinsvc.PasswordRequest{
		Entry: callerEntry(), Provider: ldapProvider(), Method: h.dir, UserName: "alice",
		Password: session.NewPassword("right"), SubjectFailureLimit: h.subjectLimit,
	})
	if !errors.Is(err, mfa.ErrUnavailable) || len(h.w.entries) != 1 {
		t.Errorf("unreadable person = %v with %d entries, want ErrUnavailable and 1", err, len(h.w.entries))
	}

	var none session.Assertion

	w := newWorld()

	_, err = w.service(t).Complete(ctx, requestOf(oidcProvider(), none, session.ErrReplay))
	if r := refusalOf(t, err); r.Reason != signinsvc.ReasonReplay || len(w.entries) != 1 {
		t.Errorf("replay = %q with %d entries, want 1", r.Reason, len(w.entries))
	}
}

// TestDirectoryBindingBeforeSecondFactor checks that a successful password
// from a replaced directory cannot start a second-factor challenge.
func TestDirectoryBindingBeforeSecondFactor(t *testing.T) {
	t.Parallel()

	h := newPasswordHarness(t, nil)
	h.w.second = asked()
	h.w.bindErr = session.ErrIssuerChanged

	res, err := h.signIn(t, "alice", "right")
	if refusalReason(t, err) != signinsvc.ReasonProviderBinding || res.Pending.Needed || len(h.w.firsts) != 0 {
		t.Fatalf("changed directory: %v, pending %t, %d second-factor calls", err, res.Pending.Needed, len(h.w.firsts))
	}

	checkReachedNoPerson(t, h.w)
	checkRefusedEntry(t, h.w, signinsvc.ReasonProviderBinding, ldapID, session.MethodLDAP)
}

func TestStoredDirectoryReachesSecondFactor(t *testing.T) {
	t.Parallel()

	h := newPasswordHarness(t, nil)
	h.w.second = asked()
	p := ldapProvider()
	p.Stored = sessiontest.NewDirectoryConfig(ldapID, "ldaps://dir.example.org").Used()
	res, err := h.svc.CompletePassword(t.Context(), &signinsvc.PasswordRequest{
		Entry: callerEntry(), Provider: p, Method: h.dir, UserName: "alice",
		Password: session.NewPassword("right"), SubjectFailureLimit: h.subjectLimit,
	})
	if err != nil {
		t.Fatal(err)
	}

	wantPending(t, h.w, &res)
	if len(h.w.firsts) != 1 || h.w.firsts[0].Stored != p.Stored {
		t.Fatal("the second factor did not get the stored provider of the password")
	}
}
