package signinsvc_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/session"
)

var errBindingStore = errors.New("the store is stopped")

// checkReachedNoPerson checks that the sign-in found, made, disabled and
// signed in no person.
func checkReachedNoPerson(t *testing.T, w *world) {
	t.Helper()

	if len(w.signInInputs)+len(w.disabled)+len(w.bumped)+len(w.starts) != 0 {
		t.Fatalf("the sign-in reached a person: %d lookups, %d disables, %d bumps, %d starts",
			len(w.signInInputs), len(w.disabled), len(w.bumped), len(w.starts))
	}
}

// TestCompleteRefusesAProviderThatDoesNotMatchItsRecord covers a restore that
// removed or replaced the record of a provider while the server runs: neither a
// sign-in nor a report of a disabled person reaches a person.
func TestCompleteRefusesAProviderThatDoesNotMatchItsRecord(t *testing.T) {
	t.Parallel()

	requests := map[string]*signinsvc.Request{
		"sign-in":           requestOf(oidcProvider(), oidcAssertion(), nil),
		"a disabled person": requestOf(oidcProvider(), disabledAssertion(), session.ErrSubjectDisabled),
	}

	for _, cause := range []error{
		session.ErrIssuerChanged, session.ErrBindingLost, session.ErrProviderHasPeople, session.ErrProviderNotFound,
		session.ErrDirectoryInUse,
	} {
		for name, req := range requests {
			t.Run(name+": "+cause.Error(), func(t *testing.T) {
				t.Parallel()

				w := newWorld()
				w.bindErr = fmt.Errorf("bind: %w", cause)

				_, err := w.service(t).Complete(t.Context(), req)
				if got := refusalOf(t, err); got.Reason != signinsvc.ReasonProviderBinding ||
					got.Answer != signinsvc.AnswerFailed {
					t.Fatalf("refusal = %+v, want %q", got, signinsvc.ReasonProviderBinding)
				}

				checkRefusalCause(t, err, cause)
				checkRefusedEntry(t, w, signinsvc.ReasonProviderBinding, "corp", session.MethodOIDC)
				checkReachedNoPerson(t, w)
			})
		}
	}
}

// TestCompleteStopsWhenTheRecordCannotBeRead covers a store that fails: the
// sign-in stops with the error and reaches no person.
func TestCompleteStopsWhenTheRecordCannotBeRead(t *testing.T) {
	t.Parallel()

	for _, req := range []*signinsvc.Request{
		requestOf(oidcProvider(), oidcAssertion(), nil),
		requestOf(oidcProvider(), disabledAssertion(), session.ErrSubjectDisabled),
	} {
		w := newWorld()
		w.bindErr = errBindingStore

		_, err := w.service(t).Complete(t.Context(), req)
		if !errors.Is(err, errBindingStore) || signinsvc.IsRefusal(err) {
			t.Fatalf("Complete() = %v, want the error of the store", err)
		}

		checkReachedNoPerson(t, w)
	}
}

// storedCorp returns the provider corp as the API keeps it.
func storedCorp(id string) *session.ProviderConfig {
	var p session.ProviderConfig

	p.ID, p.Mode, p.Issuer, p.Version = id, session.ModeOIDC, "https://idp.example", 3

	return p.Used()
}

// TestCompleteChecksEachKindOfProvider checks that a provider of the
// configuration asks for its record, and that a stored provider compares what the
// method used, before the sign-in reaches a person. The session of a stored
// provider gets the same value for the check in its transaction.
func TestCompleteChecksEachKindOfProvider(t *testing.T) {
	t.Parallel()

	for _, stored := range []*session.ProviderConfig{nil, storedCorp("corp")} {
		w := newWorld()
		p := oidcProvider()
		p.Stored = stored

		if _, err := w.service(t).Complete(t.Context(), requestOf(p, oidcAssertion(), nil)); err != nil {
			t.Fatalf("Complete() with stored = %v: %v", stored, err)
		}

		bound, checked := []string{p.ID}, []*session.ProviderConfig(nil)
		if stored != nil {
			bound, checked = nil, []*session.ProviderConfig{stored}
		}

		if !slices.Equal(w.bound, bound) || !slices.Equal(w.checked, checked) {
			t.Fatalf("bound = %q and checked = %v, want %q and %v", w.bound, w.checked, bound, checked)
		}

		if len(w.starts) != 1 || w.starts[0].Stored != stored {
			t.Fatalf("starts = %+v, want one with stored = %v", w.starts, stored)
		}
	}
}

// TestCompleteRefusesAStoredProviderThatChanged covers a change, a disable and a
// rebind between the read of the provider and the answer of the method, and a
// record that is lost or different: no person is reached.
func TestCompleteRefusesAStoredProviderThatChanged(t *testing.T) {
	t.Parallel()

	for cause, reason := range map[error]string{
		session.ErrProviderChanged:  signinsvc.ReasonProviderChanged,
		session.ErrProviderDisabled: signinsvc.ReasonProviderOff,
		session.ErrIssuerChanged:    signinsvc.ReasonProviderBinding,
		session.ErrBindingLost:      signinsvc.ReasonProviderBinding,
		session.ErrProviderNotFound: signinsvc.ReasonProviderBinding,
	} {
		p := oidcProvider()
		p.Stored = storedCorp("corp")

		for _, req := range []*signinsvc.Request{
			requestOf(p, oidcAssertion(), nil), requestOf(p, disabledAssertion(), session.ErrSubjectDisabled),
		} {
			w := newWorld()
			w.bindErr = fmt.Errorf("check: %w", cause)

			_, err := w.service(t).Complete(t.Context(), req)
			if got := refusalOf(t, err); got.Reason != reason || got.Answer != signinsvc.AnswerFailed {
				t.Fatalf("%v: refusal = %+v, want %q", cause, got, reason)
			}

			checkRefusedEntry(t, w, reason, "corp", session.MethodOIDC)
			checkReachedNoPerson(t, w)
		}
	}
}

// TestCompleteRefusesTheCheckOfAnotherProvider proves that the check of one stored
// provider lets nobody of another provider in.
func TestCompleteRefusesTheCheckOfAnotherProvider(t *testing.T) {
	t.Parallel()

	w := newWorld()
	p := oidcProvider()
	p.Stored = storedCorp("other")

	_, err := w.service(t).Complete(t.Context(), requestOf(p, oidcAssertion(), nil))
	if got := refusalOf(t, err); got.Reason != signinsvc.ReasonProviderBinding {
		t.Fatalf("refusal = %+v, want %q", got, signinsvc.ReasonProviderBinding)
	}

	checkReachedNoPerson(t, w)
}

// TestCompleteRefusesAChangeBeforeTheSession covers a rebind between the lookup of
// the person and the write of the session: the store refuses the session, and the
// sign-in is refused with an audit entry that names the person.
func TestCompleteRefusesAChangeBeforeTheSession(t *testing.T) {
	t.Parallel()

	for cause, reason := range map[error]string{
		session.ErrProviderChanged: signinsvc.ReasonProviderChanged,
		session.ErrIssuerChanged:   signinsvc.ReasonProviderBinding,
		session.ErrBindingLost:     signinsvc.ReasonProviderBinding,
	} {
		w := newWorld()
		w.startErr = fmt.Errorf("start: %w", cause)
		p := oidcProvider()
		p.Stored = storedCorp("corp")

		_, err := w.service(t).Complete(t.Context(), requestOf(p, oidcAssertion(), nil))
		if got := refusalOf(t, err); got.Reason != reason || got.Answer != signinsvc.AnswerFailed {
			t.Fatalf("%v: refusal = %+v, want %q", cause, got, reason)
		}

		checkRefusalCause(t, err, cause)
		checkRefusedEntry(t, w, reason, "corp", session.MethodOIDC)
		if w.entries[0].IDPSubject != "sub-1" {
			t.Error("the refusal lost the subject")
		}

	}
}

// TestCompleteChecksTheProviderWithTheGroups covers a rebind between the lookup of the
// person and the write of the memberships. The claims carry the check of the stored
// provider, a refusal of it starts no session, and reads that cannot compare a provider
// are refused.
func TestCompleteChecksTheProviderWithTheGroups(t *testing.T) {
	t.Parallel()

	w := newWorld()
	w.withGroupsPort, w.groupsErr = true, fmt.Errorf("apply: %w", session.ErrProviderChanged)

	p := oidcProvider()
	p.Stored = storedCorp("corp")

	a := oidcAssertion()
	a.GroupsPresent, a.Groups = true, []string{"admins"}

	_, err := w.service(t).Complete(t.Context(), requestOf(p, a, nil))
	if got := refusalOf(t, err); got.Reason != signinsvc.ReasonProviderChanged {
		t.Fatalf("refusal = %+v, want %q", got, signinsvc.ReasonProviderChanged)
	}

	if len(w.starts) != 0 {
		t.Errorf("starts = %+v, want none", w.starts)
	}

	if len(w.claims) != 1 || w.claims[0].SourceCheck == nil {
		t.Fatalf("claims = %+v, want one with the check of the provider", w.claims)
	}

	if err := w.claims[0].SourceCheck(t.Context(), nil); !errors.Is(err, signinsvc.ErrMissingDependency) {
		t.Errorf("check with other reads = %v, want ErrMissingDependency", err)
	}
}
