package signinsvc_test

import (
	"errors"
	"fmt"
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

// TestCompleteBindsOnlyAProviderOfTheConfiguration checks which providers ask
// for the record.
func TestCompleteBindsOnlyAProviderOfTheConfiguration(t *testing.T) {
	t.Parallel()

	for _, stored := range []bool{false, true} {
		w := newWorld()
		p := oidcProvider()
		p.Stored = stored

		if _, err := w.service(t).Complete(t.Context(), requestOf(p, oidcAssertion(), nil)); err != nil {
			t.Fatalf("Complete() with stored = %t: %v", stored, err)
		}

		want := 1
		if stored {
			want = 0
		}

		if len(w.bound) != want || (want == 1 && w.bound[0] != p.ID) {
			t.Fatalf("bound = %q with stored = %t, want %d", w.bound, stored, want)
		}
	}
}
