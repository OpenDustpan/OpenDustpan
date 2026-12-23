package mfasvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestSignInNumbers holds the numbers that the user documentation gives.
func TestSignInNumbers(t *testing.T) {
	t.Parallel()

	for name, n := range map[string][2]int{
		"lookups of one address":        {LookupsPerAddress, 8},
		"lookups":                       {Lookups, 16},
		"waiting ends of one address":   {WaitingPerAddress, 1000},
		"waiting ends":                  {Waiting, 4000},
		"seconds of a wait":             {int(LaneWait / time.Second), 5},
		"seconds between two loads":     {int(GlassReload / time.Second), 60},
		"places of break-glass passkey": {BreakGlassPlaces, 1},
	} {
		if n[0] != n[1] {
			t.Errorf("%s = %d, want %d", name, n[0], n[1])
		}
	}
}

// glassPerson makes every person a break-glass account.
type glassPerson struct {
	onePerson
}

func (glassPerson) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	var p principal.Principal

	p.ID, p.BreakGlass = id, true

	return p, nil
}

// guardService returns a service with one passkey for each credential ID. A check
// takes one second and fails.
func guardService(t *testing.T, people PrincipalRecords, known ...string) *Service {
	t.Helper()

	s := queueService(t, known...)
	s.log = slog.New(slog.DiscardHandler)
	s.store, s.principals = oneKeyStore{PasskeyStore: nil}, people
	s.rp = &slowRP{RelyingParty: nil, order: nil, mu: sync.Mutex{}}
	s.watch = &breakGlassWatch{principals: people, counter: nil}

	return s
}

// guardAddress is the address of endFrom.
const guardAddress = "192.0.2.1"

// endFrom ends a sign-in with the credential ID id from guardAddress.
func endFrom(ctx context.Context, s *Service, id string) error {
	var (
		actor Actor
		start signinchallenge.Claims
	)

	at := time.Now()
	actor.Entry.SourceIP = guardAddress
	start.CreatedAt, start.ExpiresAt, start.Kind = at, mfa.ChallengeExpiry(at), string(mfa.CeremonySignIn)

	_, err := s.FinishSignIn(ctx, actor, &SignInEnd{Start: start, Response: []byte(id), Spend: nil})

	return err
}

// TestLookupEndsBeforeTheCheck fills the common lane, so that an end waits there.
// It holds no lookup, so the lookups of a flood do not wait for the checks.
func TestLookupEndsBeforeTheCheck(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := guardService(t, onePerson{})
		fill(t, s.lanes.common, "192.0.2.9", s.lanes.CommonPlaces())

		done := make(chan error, 1)

		go func() { done <- endFrom(t.Context(), s, "any") }()

		synctest.Wait()

		if n := s.lanes.lookups.Held(); n != 0 {
			t.Errorf("lookups held in the wait for the check = %d, want 0", n)
		}

		if err := <-done; !errors.Is(err, ErrBusy) {
			t.Errorf("err = %v, want ErrBusy", err)
		}
	})
}

// TestBusyLaneIsNoFailureOfTheAccount ends the sign-in of a break-glass passkey
// while its lane is full. Nothing was checked, so no failure waits for the count.
// A failed check then leaves one.
func TestBusyLaneIsNoFailureOfTheAccount(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := guardService(t, glassPerson{onePerson: onePerson{}}, "glass")

		leave, err := s.lanes.breakGlass.Enter(t.Context(), "192.0.2.9")
		if err != nil {
			t.Fatalf("fill the lane: %v", err)
		}

		if err = endFrom(t.Context(), s, "glass"); !errors.Is(err, ErrBusy) {
			t.Fatalf("err = %v, want ErrBusy", err)
		}

		if got := s.failures.take(); len(got) != 0 {
			t.Errorf("failures after a full lane = %+v, want none", got)
		}

		leave()

		if err = endFrom(t.Context(), s, "glass"); !errors.Is(err, mfa.ErrVerification) {
			t.Fatalf("err = %v, want ErrVerification", err)
		}

		if got := s.failures.take(); len(got) != 1 {
			t.Errorf("failures after a failed check = %+v, want one person", got)
		}
	})
}

// TestWaitEndsWithTheClient lets a client go away while its end waits. The end
// stops at once, in each queue, and holds nothing.
func TestWaitEndsWithTheClient(t *testing.T) {
	t.Parallel()

	for _, id := range []string{"glass", "unknown"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				s := guardService(t, onePerson{}, "glass")
				fill(t, s.lanes.lookups, guardAddress, LookupsPerAddress)

				first, err := s.enterQueue(t.Context(), []byte("glass"), "192.0.2.9")
				if err != nil {
					t.Fatalf("fill the queue of the passkey: %v", err)
				}
				defer first.done()

				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)

				go func() { done <- endFrom(ctx, s, id) }()

				synctest.Wait()

				begin := time.Now()

				cancel()

				if err = <-done; !errors.Is(err, ErrBusy) || time.Since(begin) != 0 {
					t.Errorf("err = %v after %s, want ErrBusy at once", err, time.Since(begin))
				}

				hold(t, s, WaitingPerAddress, func(int) string { return guardAddress })
			})
		})
	}
}

// stuckPeople has a list that does not answer.
type stuckPeople struct {
	onePerson
}

func (stuckPeople) ListPrincipals(
	ctx context.Context, _ principal.Query, _ principal.Kind, _ principal.Source,
) ([]principal.Principal, int64, error) {
	<-ctx.Done()

	return nil, 0, fmt.Errorf("list: %w", ctx.Err())
}

// TestLoadOfGlassHintsEnds checks that a load from a store that does not answer
// ends, so that the next load can run.
func TestLoadOfGlassHintsEnds(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		s := guardService(t, stuckPeople{onePerson: onePerson{}})
		begin := time.Now()

		if err := s.loadGlassHints(t.Context()); !errors.Is(err, context.DeadlineExceeded) ||
			time.Since(begin) != glassLoadTimeout {
			t.Errorf("load = %v after %s, want a deadline after %s", err, time.Since(begin), glassLoadTimeout)
		}
	})
}
