package mfasvc_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
)

// use is one replay record that the service wrote.
type use struct {
	at, until time.Time
	provider  string
	digest    session.TicketDigest
}

// recordingStore counts the writes of the passkey sign-ins. It refuses each
// replay record with refuse when refuse is not nil.
type recordingStore struct {
	mfa.PasskeyStore

	used       mfasvc.UsedResponses
	refuse     error
	uses       []use
	challenges int
	mu         sync.Mutex
}

func (r *recordingStore) CreateChallenge(ctx context.Context, c mfa.Challenge, d mfa.Digest) error {
	r.mu.Lock()
	r.challenges++
	r.mu.Unlock()

	if err := r.PasskeyStore.CreateChallenge(ctx, c, d); err != nil {
		return fmt.Errorf("create the challenge: %w", err)
	}

	return nil
}

// errNoDeadline is the answer to a write that could take forever.
var errNoDeadline = errors.New("the context has no deadline")

func (r *recordingStore) UseTicket(
	ctx context.Context, providerID string, d session.TicketDigest, at, until time.Time,
) error {
	r.mu.Lock()
	r.uses = append(r.uses, use{at: at, until: until, provider: providerID, digest: d})
	r.mu.Unlock()

	if r.refuse != nil {
		return r.refuse
	}

	// The end of a sign-in outlives its client, so it needs a time limit.
	if _, limited := ctx.Deadline(); !limited {
		return errNoDeadline
	}

	if err := r.used.UseTicket(ctx, providerID, d, at, until); err != nil {
		return fmt.Errorf("use the ticket: %w", err)
	}

	return nil
}

// recording returns a service over the store of f that records its writes.
func (f *fixture) recording(t *testing.T, rp mfa.RelyingParty, refuse error) (*mfasvc.Service, *recordingStore) {
	t.Helper()

	rec := &recordingStore{
		PasskeyStore: f.store, used: f.store, refuse: refuse, uses: nil, challenges: 0, mu: sync.Mutex{},
	}

	svc, err := mfasvc.New(mfasvc.Config{
		Store:       rec,
		Used:        rec,
		Principals:  f.store,
		Lanes:       nil,
		RP:          rp,
		Audit:       f.store,
		Now:         f.clock.now,
		Log:         nil,
		Authorizer:  nil,
		Reach:       nil,
		FreshWindow: testFreshWindow,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return svc, rec
}

// notUsed fails the test when the passkey of cred has a use.
func (f *fixture) notUsed(t *testing.T, credentialID []byte) {
	t.Helper()

	stored, err := f.store.PasskeyByCredentialID(t.Context(), credentialID)
	if err != nil || !stored.LastUsedAt.IsZero() {
		t.Fatalf("stored passkey = %+v, %v; want no use", stored, err)
	}
}

// TestSignInStartStoresNothing starts many sign-ins with no end. The service
// writes no challenge, no replay record and no audit entry.
func TestSignInStartStoresNothing(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc, rec := f.recording(t, counting(t, false), nil)
	seen := map[[signinchallenge.Size]byte]bool{}

	for range 50 {
		start, err := svc.BeginSignIn(t.Context(), anonymous())
		if err != nil {
			t.Fatalf("begin: %v", err)
		}

		c := start.Challenge
		if c.Kind != string(mfa.CeremonySignIn) || !c.CreatedAt.Equal(f.clock.now()) ||
			!c.ExpiresAt.Equal(f.clock.now().Add(mfa.ChallengeLifetime)) {
			t.Fatalf("start = %+v, want a sign-in of %s", c, mfa.ChallengeLifetime)
		}

		seen[c.Challenge] = true
	}

	if len(seen) != 50 {
		t.Fatalf("different challenges = %d, want 50", len(seen))
	}

	if rec.challenges != 0 || len(rec.uses) != 0 || len(f.entries(t, mfasvc.ActionCeremonyRefused)) != 0 {
		t.Fatalf("challenge rows = %d, replay records = %d, want none", rec.challenges, len(rec.uses))
	}
}

// TestSignInNeedsTheChallengeOfItsStart ends a sign-in with the response of
// another start. The service refuses it before the relying party checks it.
func TestSignInNeedsTheChallengeOfItsStart(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	cred, key := f.register(t, alice, "laptop")
	rp := counting(t, false)
	svc, rec := f.recording(t, rp, nil)

	f.begin(t, signIn())
	response := f.assertion(t, signIn(), cred, same)

	_, err := svc.FinishSignIn(t.Context(), anonymous(), endOf(f.started[0], response))
	f.wantRefusal(t, "response of another start", err, mfa.ErrNotFound, mfasvc.ActionCeremonyRefused)

	if n := rp.assertions.Load(); n != 0 || len(rec.uses) != 0 {
		t.Fatalf("checks of the response = %d, replay records = %d, want 0", n, len(rec.uses))
	}

	f.notUsed(t, key.CredentialID)
}

// lyingRP reports the challenge head for each response, whatever the response
// holds.
type lyingRP struct {
	mfa.RelyingParty

	head []byte
}

func (r lyingRP) Head(response []byte) (mfa.ResponseHead, error) {
	h, err := r.RelyingParty.Head(response)
	h.Challenge = r.head

	if err != nil {
		return h, fmt.Errorf("head: %w", err)
	}

	return h, nil
}

// TestSignInIsVerifiedWithTheChallengeOfTheCookie sends the check of the
// relying party a response of another start alone: the head of the response
// lies, so the comparison before it passes.
func TestSignInIsVerifiedWithTheChallengeOfTheCookie(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	cred, key := f.register(t, alice, "laptop")

	f.begin(t, signIn())
	response := f.assertion(t, signIn(), cred, same)
	start := f.started[0]
	svc, rec := f.recording(t, lyingRP{RelyingParty: counting(t, false), head: start.Challenge[:]}, nil)

	_, err := svc.FinishSignIn(t.Context(), anonymous(), endOf(start, response))
	f.wantRefusal(t, "response of another start", err, mfa.ErrVerification, mfasvc.ActionCeremonyRefused)

	if len(rec.uses) != 0 {
		t.Fatalf("replay records = %d, want 0", len(rec.uses))
	}

	f.notUsed(t, key.CredentialID)
}

// TestSignInRefusesAStartThatNoServerMakes changes the start of a good
// response: its end, its life and its kind.
func TestSignInRefusesAStartThatNoServerMakes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		change func(c *signinchallenge.Claims)
		want   error
		name   string
	}{
		{name: "at its end", want: mfa.ErrNotFound, change: func(c *signinchallenge.Claims) {
			c.CreatedAt, c.ExpiresAt = c.CreatedAt.Add(-mfa.ChallengeLifetime), c.CreatedAt
		}},
		{name: "no end", want: mfa.ErrNotFound, change: func(c *signinchallenge.Claims) {
			c.ExpiresAt = time.Time{}
		}},
		{name: "a longer life than a ceremony", want: mfa.ErrNotFound, change: func(c *signinchallenge.Claims) {
			c.ExpiresAt = c.ExpiresAt.Add(time.Millisecond)
		}},
		{name: "a fresh step", want: mfa.ErrWrongPerson, change: func(c *signinchallenge.Claims) {
			c.Kind = string(mfa.CeremonyFresh)
		}},
		{name: "no kind", want: mfa.ErrWrongPerson, change: func(c *signinchallenge.Claims) { c.Kind = "" }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			cred, key := f.register(t, alice, "laptop")
			svc, rec := f.recording(t, counting(t, false), nil)
			response := f.assertion(t, signIn(), cred, same)
			start := f.started[0]
			tc.change(&start)

			_, err := svc.FinishSignIn(t.Context(), anonymous(), endOf(start, response))
			f.wantRefusal(t, tc.name, err, tc.want, mfasvc.ActionCeremonyRefused)

			if len(rec.uses) != 0 {
				t.Fatalf("replay records = %d, want 0", len(rec.uses))
			}

			f.notUsed(t, key.CredentialID)
		})
	}
}

// TestFailedSignInWritesNoReplayRecord sends responses that fail a check, and
// then a good one for the same start. Only the good one writes a replay
// record, with the name that no provider can have and a time after the end of
// the start.
func TestFailedSignInWritesNoReplayRecord(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	cred, _ := f.register(t, alice, "laptop")
	svc, rec := f.recording(t, counting(t, false), nil)

	c, err := webauthntest.ChallengeOf(f.begin(t, signIn()))
	if err != nil {
		t.Fatalf("challenge: %v", err)
	}

	for name, ceremony := range map[string]webauthntest.Ceremony{
		"bad signature":        webauthntest.For(c).WithBadSignature(),
		"no user verification": webauthntest.For(c).WithFlags(webauthntest.FlagUserPresent),
		"another person":       webauthntest.For(c).WithUserHandle([]byte(bob)),
		"another origin":       webauthntest.For(c).WithOrigin("https://evil.example"),
	} {
		response, assertErr := f.auth.Assert(cred, ceremony)
		if assertErr != nil {
			t.Fatalf("assert: %v", assertErr)
		}

		if _, finishErr := f.finishOn(t, svc, signIn(), response); finishErr == nil {
			t.Fatalf("%s: the sign-in passed", name)
		}
	}

	if len(rec.uses) != 0 {
		t.Fatalf("replay records after failed responses = %d, want 0", len(rec.uses))
	}

	good, err := f.auth.Assert(cred, webauthntest.For(c))
	if err != nil {
		t.Fatalf("assert: %v", err)
	}

	if _, err := f.finishOn(t, svc, signIn(), good); err != nil {
		t.Fatalf("good response after failed ones: %v", err)
	}

	checkUse(t, rec.uses, mfa.DigestOf(c), f.started[0].ExpiresAt)
}

// checkUse fails the test unless uses is one replay record of the challenge
// with the digest want, kept after its end.
func checkUse(t *testing.T, uses []use, want mfa.Digest, end time.Time) {
	t.Helper()

	if len(uses) != 1 {
		t.Fatalf("replay records = %d, want 1", len(uses))
	}

	got := uses[0]
	if got.provider != signinchallenge.Records || session.ValidProviderID(got.provider) ||
		got.digest != session.TicketDigest(want) || !got.until.After(end) {
		t.Fatalf("replay record = %+v, want the digest of the challenge, kept after its end", got)
	}
}

// TestSignInResponseWorksOnce sends one good response to two services over one
// store, as two servers would, and to both at the same time. One use passes.
// The refusal of each other one is a security entry.
func TestSignInResponseWorksOnce(t *testing.T) {
	t.Parallel()

	const tries = 8

	f := newFixture(t)
	cred, _ := f.register(t, alice, "laptop")
	response := f.assertion(t, signIn(), cred, same)
	start := f.started[0]

	services := []*mfasvc.Service{f.withRP(t, counting(t, false)), f.withRP(t, counting(t, false))}
	errs := make([]error, tries)

	var wg sync.WaitGroup

	for i := range tries {
		wg.Go(func() {
			_, errs[i] = services[i%len(services)].FinishSignIn(t.Context(), anonymous(), endOf(start, response))
		})
	}

	wg.Wait()

	passed := 0

	for _, err := range errs {
		if err == nil {
			passed++

			continue
		}

		if !errors.Is(err, mfa.ErrVerification) || !errors.Is(err, session.ErrReplay) {
			t.Errorf("replay: err = %v, want ErrVerification with ErrReplay", err)
		}
	}

	if passed != 1 {
		t.Fatalf("ends that passed = %d, want 1", passed)
	}

	refused := f.entries(t, mfasvc.ActionCeremonyRefused)
	if len(refused) != tries-1 {
		t.Fatalf("refusal entries = %d, want %d", len(refused), tries-1)
	}

	for i := range refused {
		if refused[i].Kind != audit.KindSecurity || refused[i].Outcome != audit.OutcomeDenied {
			t.Fatalf("refusal entry = %+v, want a denied security entry", refused[i])
		}
	}
}

var errReplayStore = errors.New("replay store down")

// TestSignInFailsWhenTheReplayRecordCannotBeWritten checks that a good
// response gives no sign-in and no use of the passkey when nothing can record
// it.
func TestSignInFailsWhenTheReplayRecordCannotBeWritten(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	cred, key := f.register(t, alice, "laptop")
	svc, _ := f.recording(t, counting(t, false), errReplayStore)
	response := f.assertion(t, signIn(), cred, same)

	_, err := f.finishOn(t, svc, signIn(), response)
	if !errors.Is(err, mfa.ErrUnavailable) || !errors.Is(err, mfasvc.ErrNotRecorded) {
		t.Fatalf("sign-in with no replay store: err = %v, want ErrUnavailable with ErrNotRecorded", err)
	}

	f.notUsed(t, key.CredentialID)
}

// TestAssertionRefusesASignIn checks that the routes of a known person start
// and end no sign-in: its challenge would be a row for a caller with no
// account.
func TestAssertionRefusesASignIn(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	cred, _ := f.register(t, alice, "laptop")
	svc, rec := f.recording(t, counting(t, false), nil)

	_, err := svc.BeginAssertion(t.Context(), anonymous(), mfa.CeremonySignIn, signIn().b)
	f.wantRefusal(t, "begin of a sign-in", err, mfa.ErrInvalid, mfasvc.ActionCeremonyRefused)

	response := f.assertion(t, signIn(), cred, same)
	_, err = svc.FinishAssertion(t.Context(), anonymous(), mfa.CeremonySignIn, signIn().b, response)
	f.wantRefusal(t, "end of a sign-in", err, mfa.ErrInvalid, mfasvc.ActionCeremonyRefused)

	if rec.challenges != 0 || len(rec.uses) != 0 {
		t.Fatalf("challenge rows = %d, replay records = %d, want none", rec.challenges, len(rec.uses))
	}
}
