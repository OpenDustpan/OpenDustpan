package serviceclasstest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
)

// lockWait is the time that a write gets while another transaction holds the
// lock of the rule writes. A write that takes the lock never ends in it.
const lockWait = 300 * time.Millisecond

// RunLock proves that each write waits for the lock of the rule writes. hold
// takes that lock in another transaction and returns its release. An adapter
// whose database has one writer at a time does not need it.
func RunLock(t *testing.T, h Harness, hold func(t *testing.T) (release func())) {
	t.Helper()
	addAccount(t, h, adminID, "corp:admin", alice)

	rule := newRule(t, ruleWrite(t, svcGlob, "", serviceclass.ExistingSkip, 0))
	writes := map[string]func(ctx context.Context) error{
		"a rule write": func(ctx context.Context) error {
			_, err := h.Store.CreateClassificationRule(ctx, rule, entry())

			return err
		},
		"a first sign-in": func(ctx context.Context) error {
			_, err := h.Store.CreateOnSignIn(
				ctx, person(personID, personSubject), attempt(svcName), serviceclass.DecideSignIn, entry(),
			)

			return err
		},
		"a rename": func(ctx context.Context) error {
			_, err := h.Store.ClassifyOnSignIn(
				ctx, "corp:admin", attempt("alicia"), serviceclass.DecideSignIn, entry(),
			)

			return err
		},
	}

	release := hold(t)

	for name, write := range writes {
		ctx, cancel := context.WithTimeout(t.Context(), lockWait)
		err := write(ctx)

		// The driver can report the end of the context in another form.
		if err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Errorf("%s with the lock held = %v, want a wait", name, err)
		}

		cancel()
	}

	signIn(t, h, "corp:admin", alice)
	release()

	for name, write := range writes {
		if err := write(t.Context()); err != nil {
			t.Errorf("%s after the release: %v", name, err)
		}
	}
}
