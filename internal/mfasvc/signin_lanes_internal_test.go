package mfasvc

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/turngate"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
	"opendustpan.org/opendustpan/pkg/principal"
)

// fill takes n places of g for the source key, which must be free.
func fill(t *testing.T, g *turngate.Gate, key string, n int) {
	t.Helper()

	for i := range n {
		if _, err := g.Enter(ended(t), key); err != nil {
			t.Fatalf("place %d of %d: %v", i+1, n, err)
		}
	}
}

// ended returns a context that ended, so that Enter takes a free place or fails.
func ended(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	return ctx
}

// TestLanesHaveTheirPlaces takes each place of each gate. The next call waits.
func TestLanesHaveTheirPlaces(t *testing.T) {
	t.Parallel()

	const address, other = "192.0.2.1", "192.0.2.2"

	l := NewLanes(4)

	var person, glass signInKey

	glass.breakGlass = true

	fill(t, l.of(&glass), address, BreakGlassPlaces)
	fill(t, l.of(&person), address, l.CommonPlaces())
	fill(t, l.lookups, address, LookupsPerAddress)
	fill(t, l.lookups, other, Lookups-LookupsPerAddress)

	for _, tc := range []struct {
		gate *turngate.Gate
		name string
		key  string
	}{
		{name: "break-glass", gate: l.breakGlass, key: other},
		{name: "common", gate: l.common, key: other},
		{name: "lookups of one address", gate: l.lookups, key: address},
		{name: "lookups of all addresses", gate: l.lookups, key: "192.0.2.3"},
	} {
		if _, err := tc.gate.Enter(ended(t), tc.key); !errors.Is(err, turngate.ErrWaitEnded) {
			t.Errorf("%s: one call more = %v, want ErrWaitEnded", tc.name, err)
		}
	}
}

// TestFinishSignInWaitEnds ends a sign-in from an address whose lookups are all
// taken, with a client that waits without end. The service gives up after
// LaneWait, and reads and records nothing.
func TestFinishSignInWaitEnds(t *testing.T) {
	t.Parallel()

	const origin = "https://dustpan.example.com"

	rp, err := gowebauthn.New(origin)
	if err != nil {
		t.Fatalf("relying party: %v", err)
	}

	cred, err := webauthntest.NewCredential([]byte("prn-ana"), false)
	if err != nil {
		t.Fatalf("credential: %v", err)
	}

	synctest.Test(t, func(t *testing.T) {
		// The service has no store: a read panics and fails the test.
		s := &Service{
			store:       nil,
			used:        nil,
			rp:          rp,
			audit:       nil,
			now:         time.Now,
			log:         nil,
			authz:       nil,
			reach:       nil,
			freshWindow: nil,
			watch:       nil,
			principals:  nil,
			lanes:       NewLanes(1),
			glass:       newGlassHints(),
			failures:    newGlassFailures(),
			decoy:       nil, first: nil,
		}
		at := s.now()
		start := signinchallenge.Claims{
			CreatedAt: at, ExpiresAt: mfa.ChallengeExpiry(at), Kind: string(mfa.CeremonySignIn),
			Challenge: [signinchallenge.Size]byte{1},
		}

		response, err := webauthntest.New("dustpan.example.com", origin).
			Assert(cred, webauthntest.For(start.Challenge[:]))
		if err != nil {
			t.Fatalf("assert: %v", err)
		}

		var (
			entry audit.Entry
			actor Actor
		)

		entry.SourceIP = "192.0.2.1"
		actor.Entry = entry

		fill(t, s.lanes.lookups, entry.SourceIP, LookupsPerAddress)

		begin := s.now()

		_, err = s.FinishSignIn(t.Context(), actor, &SignInEnd{Start: start, Response: response, Spend: nil})
		if !errors.Is(err, ErrBusy) {
			t.Fatalf("err = %v, want ErrBusy", err)
		}

		if waited := s.now().Sub(begin); waited != LaneWait {
			t.Fatalf("waited %s, want %s", waited, LaneWait)
		}
	})
}

// oneKeyStore has one passkey for every credential ID.
type oneKeyStore struct {
	mfa.PasskeyStore
}

func (oneKeyStore) PasskeyByCredentialID(_ context.Context, id []byte) (mfa.Passkey, error) {
	var k mfa.Passkey

	k.ID, k.PersonID, k.CredentialID = "pky-1", "prn-1", id

	return k, nil
}

// onePerson has one person for every ID.
type onePerson struct{}

func (onePerson) ListPrincipals(
	context.Context, principal.Query, principal.Kind, principal.Source,
) ([]principal.Principal, int64, error) {
	return nil, 0, nil
}

func (onePerson) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	var p principal.Principal

	p.ID = id

	return p, nil
}

// slowRP refuses each response after one second, and keeps their order. A
// response is the name of its credential.
type slowRP struct {
	mfa.RelyingParty

	order []string
	mu    sync.Mutex
}

func (*slowRP) Head(response []byte) (mfa.ResponseHead, error) {
	return mfa.ResponseHead{
		Challenge: make([]byte, signinchallenge.Size), CredentialID: response, UserHandle: []byte("prn-1"),
	}, nil
}

func (r *slowRP) VerifyAssertion(_ mfa.Ceremony, _ mfa.Person, key mfa.Passkey, _, _ []byte) (mfa.Assertion, error) {
	var none mfa.Assertion

	r.mu.Lock()
	r.order = append(r.order, string(key.CredentialID))
	r.mu.Unlock()

	<-time.NewTimer(time.Second).C

	return none, mfa.ErrVerification
}

// TestAddressesTakeTurnsForTheChecks fills the one common place and its queue
// from one address. The end of another address, which came last, is the next.
func TestAddressesTakeTurnsForTheChecks(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		rp := &slowRP{RelyingParty: nil, order: nil, mu: sync.Mutex{}}
		s := &Service{
			store:       oneKeyStore{PasskeyStore: nil},
			used:        nil,
			rp:          rp,
			audit:       nil,
			now:         time.Now,
			log:         nil,
			authz:       nil,
			reach:       nil,
			freshWindow: nil,
			watch:       nil,
			principals:  onePerson{},
			lanes:       NewLanes(1),
			glass:       newGlassHints(), failures: newGlassFailures(),
			decoy: nil, first: nil,
		}
		at := s.now()

		var (
			none [signinchallenge.Size]byte
			done sync.WaitGroup
		)

		start := signinchallenge.Claims{
			CreatedAt: at, ExpiresAt: mfa.ChallengeExpiry(at), Kind: string(mfa.CeremonySignIn), Challenge: none,
		}

		for _, end := range []struct{ name, address string }{
			{"flood 1", "192.0.2.1"}, {"flood 2", "192.0.2.1"}, {"flood 3", "192.0.2.1"}, {"person", "192.0.2.2"},
		} {
			done.Go(func() {
				var actor Actor

				actor.Entry.SourceIP = end.address

				in := &SignInEnd{Start: start, Response: []byte(end.name), Spend: nil}

				got, err := s.FinishSignIn(t.Context(), actor, in)
				if !errors.Is(err, mfa.ErrVerification) || got.UserVerified {
					t.Errorf("%s: err = %v, want ErrVerification", end.name, err)
				}
			})
			synctest.Wait()
		}

		done.Wait()

		if want := []string{"flood 1", "flood 2", "person", "flood 3"}; !slices.Equal(rp.order, want) {
			t.Fatalf("order = %v, want %v", rp.order, want)
		}

		// An end that is done holds nothing, in the common queue and in the queue of
		// a known passkey.
		s.glass.add([]byte("known"))

		for range 2 {
			var actor Actor

			actor.Entry.SourceIP = "192.0.2.1"

			in := &SignInEnd{Start: start, Response: []byte("known"), Spend: nil}
			if _, err := s.FinishSignIn(t.Context(), actor, in); !errors.Is(err, mfa.ErrVerification) {
				t.Errorf("known passkey: err = %v, want ErrVerification", err)
			}
		}

		hold(t, s, WaitingPerAddress, func(int) string { return "192.0.2.1" })
	})
}
