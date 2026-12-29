package mfasvc_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// leavingRP cancels the context of the call when it checks a response, as a
// client that closes its connection at that moment does.
type leavingRP struct {
	mfa.RelyingParty

	leave context.CancelFunc
}

func (r leavingRP) VerifyAssertion(
	mfa.Ceremony, mfa.Person, mfa.Passkey, []byte, []byte,
) (mfa.Assertion, error) {
	r.leave()

	var none mfa.Assertion

	return none, mfa.ErrVerification
}

// breakGlassPeople answers that each person is a break-glass account, unless
// the context is done.
type breakGlassPeople struct{}

func (breakGlassPeople) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	var p principal.Principal

	p.ID, p.BreakGlass = id, true

	if err := ctx.Err(); err != nil {
		return p, fmt.Errorf("read the principal: %w", err)
	}

	return p, nil
}

// failureCount counts the failures of each name, unless the context is done.
type failureCount struct {
	authgate.NameLockCounter

	names map[string]int
}

func (c failureCount) AddNameFailure(ctx context.Context, f authgate.NameFailure) (authgate.NameLock, error) {
	var none authgate.NameLock

	if err := ctx.Err(); err != nil {
		return none, fmt.Errorf("count the failure: %w", err)
	}

	c.names[f.Name]++

	return none, nil
}

// gone returns a context that is done.
func gone(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	return ctx
}

// TestRefusalOfAClientThatLeft checks that a refusal writes its entry when the
// context of the request is done already.
func TestRefusalOfAClientThatLeft(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	_, err := f.svc.BeginAssertion(
		gone(t),
		anonymous(),
		mfa.CeremonySignIn,
		mfasvc.Binding{PersonID: "", PendingID: ""},
	)
	f.wantRefusal(t, "refusal of a client that left", err, mfa.ErrInvalid, mfasvc.ActionCeremonyRefused)

	if errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want no failed append", err)
	}
}

// TestFailedAssertionOfAClientThatLeaves closes the connection during the
// check of a response of a break-glass account. The refusal writes its entry,
// and the failure counts for the account.
func TestFailedAssertionOfAClientThatLeaves(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	cred, _ := f.register(t, alice, "laptop")
	response := f.assertion(t, fresh(), cred, same)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	svc := f.withRP(t, leavingRP{RelyingParty: counting(t, false), leave: cancel})
	count := failureCount{NameLockCounter: nil, names: map[string]int{}}
	svc.WatchBreakGlass(breakGlassPeople{}, count)

	st := fresh()
	_, err := svc.FinishAssertion(ctx, st.a, st.kind, st.b, response)
	f.wantRefusal(t, "client that leaves", err, mfa.ErrVerification, mfasvc.ActionCeremonyRefused)

	svc.CountGlassFailures(t.Context())
	if count.names[alice] != 1 {
		t.Fatalf("failures of the account = %d, want 1", count.names[alice])
	}
}

// TestSignInOfAClientThatLeft ends a sign-in with a bad signature for a client
// that left before the first read. The service still checks the response, so
// the failure is a failed check and no outage, and it counts for the account.
func TestSignInOfAClientThatLeft(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	cred, _ := f.register(t, alice, "laptop")
	response := f.assertion(t, signIn(), cred, same)

	svc := f.withRP(t, leavingRP{RelyingParty: counting(t, false), leave: func() {}})
	count := failureCount{NameLockCounter: nil, names: map[string]int{}}
	svc.WatchBreakGlass(breakGlassPeople{}, count)

	_, err := svc.FinishSignIn(gone(t), anonymous(), endOf(f.startOf(t, response), response))
	f.wantRefusal(t, "client that left", err, mfa.ErrVerification, mfasvc.ActionCeremonyRefused)

	svc.CountGlassFailures(t.Context())
	if errors.Is(err, mfa.ErrUnavailable) || count.names[alice] != 1 {
		t.Fatalf("err = %v, failures = %d, want a failed check and 1", err, count.names[alice])
	}
}

// TestSignInOutageIsNoFailureOfTheAccount ends a good sign-in while no store can
// record it. The outage does not count for the break-glass account, so it raises
// no false alert.
func TestSignInOutageIsNoFailureOfTheAccount(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	cred, _ := f.register(t, alice, "laptop")
	svc, _ := f.recording(t, counting(t, false), errReplayStore)
	count := failureCount{NameLockCounter: nil, names: map[string]int{}}
	svc.WatchBreakGlass(breakGlassPeople{}, count)

	_, err := f.finishOn(t, svc, signIn(), f.assertion(t, signIn(), cred, same))
	svc.CountGlassFailures(t.Context())
	if !errors.Is(err, mfa.ErrUnavailable) || count.names[alice] != 0 {
		t.Fatalf("err = %v, failures = %d, want an outage and 0", err, count.names[alice])
	}
}
