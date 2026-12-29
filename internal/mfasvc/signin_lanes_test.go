package mfasvc_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
	"opendustpan.org/opendustpan/pkg/principal"
)

// call is one signature check that the relying party ran.
type call struct {
	err error
	key mfa.Passkey
}

// watchedRP is the real adapter. It keeps each signature check. With a gate, the
// check of each credential but free tells arrived and waits for the gate.
type watchedRP struct {
	mfa.RelyingParty

	arrived chan struct{}
	gate    chan struct{}
	free    []byte
	calls   []call
	mu      sync.Mutex
}

func (r *watchedRP) VerifyAssertion(
	k mfa.Ceremony, owner mfa.Person, key mfa.Passkey, c, response []byte,
) (mfa.Assertion, error) {
	if r.gate != nil && !bytes.Equal(key.CredentialID, r.free) {
		r.arrived <- struct{}{}
		<-r.gate
	}

	got, err := r.RelyingParty.VerifyAssertion(k, owner, key, c, response)

	r.mu.Lock()
	r.calls = append(r.calls, call{err: err, key: key})
	r.mu.Unlock()

	return got, err
}

func watched(t *testing.T) *watchedRP {
	t.Helper()

	rp, err := gowebauthn.New(externalURL)
	if err != nil {
		t.Fatalf("relying party: %v", err)
	}

	return &watchedRP{RelyingParty: rp, arrived: nil, gate: nil, free: nil, calls: nil, mu: sync.Mutex{}}
}

// glassKey makes the break-glass person ana with a passkey.
func (f *fixture) glassKey(t *testing.T) *webauthntest.Credential {
	t.Helper()

	const ana = "prn-ana"

	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: ana, Subject: "break-glass:ana",
		DisplayName: ana, Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
		BreakGlass: true,
	}
	if err := f.store.CreatePrincipal(t.Context(), p, base(at, principal.Ref(ana))); err != nil {
		t.Fatalf("create %s: %v", ana, err)
	}

	cred, _ := f.register(t, ana, "glass")

	return cred
}

// refusedCheck is an end that the service refuses after one signature check. decoy
// says that the check runs against the key of no person.
type refusedCheck struct {
	cred   *webauthntest.Credential
	change func(webauthntest.Ceremony) webauthntest.Ceremony
	want   error
	name   string
	cause  string
	decoy  bool
}

// suspendedKey registers a passkey of bob and suspends it with a counter that
// does not grow.
func (f *fixture) suspendedKey(t *testing.T) (*webauthntest.Credential, mfa.Passkey) {
	t.Helper()

	cred, key := f.register(t, bob, "phone")

	if _, err := f.finish(t, signIn(), f.assertion(t, signIn(), cred, counter(10))); err != nil {
		t.Fatalf("sign-in with counter 10: %v", err)
	}

	_, err := f.finish(t, signIn(), f.assertion(t, signIn(), cred, counter(7)))
	if !errors.Is(err, mfa.ErrCounterRegressed) {
		t.Fatalf("sign-in with counter 7: %v, want ErrCounterRegressed", err)
	}

	return cred, key
}

// unknownKey returns a credential of alice that the store does not hold.
func unknownKey(t *testing.T) *webauthntest.Credential {
	t.Helper()

	cred, err := webauthntest.NewCredential([]byte(alice), false)
	if err != nil {
		t.Fatalf("credential: %v", err)
	}

	return cred
}

// TestSignInCheckTakesTheSameWork refuses a response of each kind that names no
// good passkey. Each one runs one signature check. A response of an unknown
// credential, a known credential with a wrong person and a suspended passkey run
// it against the decoy, whose signature check is the step that fails.
func TestSignInCheckTakesTheSameWork(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	known, knownKey := f.register(t, alice, "laptop")
	suspended, suspendedKey := f.suspendedKey(t)

	// The cases share the audit log of the fixture, so they run one by one.
	for _, tc := range []refusedCheck{
		{
			name: "unknown", cred: unknownKey(t), change: same, want: mfa.ErrNotFound, cause: "unknown passkey",
			decoy: true,
		},
		{
			name: "bad signature", cred: known, change: webauthntest.Ceremony.WithBadSignature,
			want: mfa.ErrVerification, cause: "response failed a check", decoy: false,
		},
		{
			name: "another person", cred: known, want: mfa.ErrWrongPerson, cause: "passkey of another person",
			change: func(c webauthntest.Ceremony) webauthntest.Ceremony { return c.WithUserHandle([]byte(bob)) },
			decoy:  true,
		},
		{
			name: "suspended", cred: suspended, change: counter(50), want: mfa.ErrSuspended,
			cause: "passkey is suspended", decoy: true,
		},
	} {
		f.checkRefused(t, &tc, knownKey.PublicKey, suspendedKey.PublicKey)
	}
}

// checkRefused runs the end tc and checks its signature check and its entry.
// known and suspended are the public keys of the passkeys in the store.
func (f *fixture) checkRefused(t *testing.T, tc *refusedCheck, known, suspended []byte) {
	t.Helper()

	rp := watched(t)
	before := len(f.entries(t, mfasvc.ActionCeremonyRefused))

	_, err := f.finishOn(t, f.withRP(t, rp), signIn(), f.assertion(t, signIn(), tc.cred, tc.change))
	if !errors.Is(err, tc.want) {
		t.Fatalf("%s: err = %v, want %v", tc.name, err, tc.want)
	}

	if len(rp.calls) != 1 || !errors.Is(rp.calls[0].err, mfa.ErrVerification) {
		t.Fatalf("%s: signature checks = %+v, want one that failed", tc.name, rp.calls)
	}

	key := rp.calls[0].key.PublicKey

	stored := bytes.Equal(key, known) || bytes.Equal(key, suspended)
	if stored == tc.decoy {
		t.Fatalf("%s: check against a stored key = %v, want %v", tc.name, stored, !tc.decoy)
	}

	if len(key) != len(known) {
		t.Fatalf("%s: the key has %d bytes, want %d as a stored P-256 key", tc.name, len(key), len(known))
	}

	es := f.entries(t, mfasvc.ActionCeremonyRefused)
	if len(es) != before+1 || es[0].Changes[0].New != tc.cause {
		t.Fatalf("%s: entries = %+v, want one more with the cause %q", tc.name, es, tc.cause)
	}
}

// TestDecoyKeyIsAGoodKey signs the response of the unknown credential with a
// good signature of its own key. The decoy parses as an accepted key, so only
// the signature check refuses.
func TestDecoyKeyIsAGoodKey(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	rp := watched(t)

	_, err := f.finishOn(t, f.withRP(t, rp), signIn(), f.assertion(t, signIn(), unknownKey(t), same))
	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("sign-in with an unknown passkey: %v, want ErrNotFound", err)
	}

	if len(rp.calls) != 1 {
		t.Fatalf("signature checks = %d, want 1", len(rp.calls))
	}

	if err := mfa.ValidatePublicKey(rp.calls[0].key.PublicKey); err != nil {
		t.Fatalf("decoy key: %v", err)
	}
}

// laneService returns a service with one common place and the relying party rp.
func (f *fixture) laneService(t *testing.T, rp mfa.RelyingParty) *mfasvc.Service {
	t.Helper()

	svc, err := mfasvc.New(mfasvc.Config{
		Store: f.store, Used: f.store, Principals: f.store, Lanes: mfasvc.NewLanes(1), RP: rp, Audit: f.store,
		Now: f.clock.now, Log: nil, Authorizer: nil, Reach: nil, FreshWindow: testFreshWindow,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return svc
}

// TestBreakGlassHasItsOwnLane holds the one common place with a check that does
// not end. A break-glass sign-in passes with no wait. An end of a client that
// left waits for nothing and gets ErrBusy, with no entry and no unit of the
// budget.
func TestBreakGlassHasItsOwnLane(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	person, _ := f.register(t, alice, "laptop")
	glass := f.glassKey(t)

	rp := watched(t)
	rp.arrived, rp.gate, rp.free = make(chan struct{}), make(chan struct{}), glass.ID
	svc := f.laneService(t, rp)

	held := f.assertion(t, signIn(), person, same)
	heldStart := f.startOf(t, held)

	var done sync.WaitGroup

	done.Go(func() {
		if _, err := svc.FinishSignIn(t.Context(), anonymous(), endOf(heldStart, held)); err != nil {
			t.Errorf("held sign-in: %v", err)
		}
	})

	<-rp.arrived

	if _, err := f.finishOn(t, svc, signIn(), f.assertion(t, signIn(), glass, same)); err != nil {
		t.Errorf("break-glass sign-in with a full common lane: %v", err)
	}

	gone, cancel := context.WithCancel(t.Context())
	cancel()

	before := len(f.entries(t, mfasvc.ActionCeremonyRefused))
	response := f.assertion(t, signIn(), person, same)
	end := endOf(f.startOf(t, response), response)
	end.Spend = func(context.Context) bool {
		t.Error("an end with no check spent the budget")

		return true
	}

	if _, err := svc.FinishSignIn(gone, anonymous(), end); !errors.Is(err, mfasvc.ErrBusy) {
		t.Errorf("end with a full common lane = %v, want ErrBusy", err)
	}

	if n := len(f.entries(t, mfasvc.ActionCeremonyRefused)); n != before {
		t.Errorf("entries = %d, want %d", n, before)
	}

	close(rp.gate)
	done.Wait()
}

// unrecorded is an end that the service refuses with no entry of its own. spent
// is the count of units that it spends.
type unrecorded struct {
	svc    *mfasvc.Service
	cred   *webauthntest.Credential
	change func(webauthntest.Ceremony) webauthntest.Ceremony
	want   error
	name   string
	spent  int
}

// TestSignInRefusalOverTheBudgetIsNotRecorded refuses a response of an address
// with a spent budget, and one that meets an outage. The caller must record
// both. An outage spends nothing.
func TestSignInRefusalOverTheBudgetIsNotRecorded(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	cred, _ := f.register(t, alice, "laptop")
	down, _ := f.recording(t, counting(t, false), errReplayStore)

	// The cases share the audit log of the fixture, so they run one by one.
	for _, tc := range []unrecorded{
		{
			name: "bad signature", svc: f.svc, cred: cred, change: webauthntest.Ceremony.WithBadSignature,
			want: mfa.ErrVerification, spent: 1,
		},
		{name: "outage", svc: down, cred: cred, change: same, want: mfa.ErrUnavailable, spent: 0},
	} {
		f.checkNotRecorded(t, &tc)
	}
}

// checkNotRecorded ends a sign-in of tc with a spent budget, and with none.
func (f *fixture) checkNotRecorded(t *testing.T, tc *unrecorded) {
	t.Helper()

	spent := 0
	response := f.assertion(t, signIn(), tc.cred, tc.change)
	end := endOf(f.startOf(t, response), response)
	end.Spend = func(context.Context) bool {
		spent++

		return false
	}

	_, err := tc.svc.FinishSignIn(t.Context(), anonymous(), end)
	if !errors.Is(err, tc.want) || !errors.Is(err, mfasvc.ErrNotRecorded) {
		t.Errorf("%s: err = %v, want %v with ErrNotRecorded", tc.name, err, tc.want)
	}

	end = endOf(f.startOf(t, response), response)
	end.Spend = nil

	if _, err := tc.svc.FinishSignIn(t.Context(), anonymous(), end); !errors.Is(err, mfasvc.ErrNotRecorded) {
		t.Errorf("%s: err with no budget = %v, want ErrNotRecorded", tc.name, err)
	}

	if es := f.entries(t, mfasvc.ActionCeremonyRefused); spent != tc.spent || len(es) != 0 {
		t.Errorf("%s: units = %d, entries = %+v, want %d and none", tc.name, spent, es, tc.spent)
	}
}

// downPrincipals is a reader of the principals that cannot answer.
type downPrincipals struct {
	mfasvc.PrincipalRecords
}

var errPrincipalsDown = errors.New("principal store down")

func (downPrincipals) GetPrincipal(context.Context, string) (principal.Principal, error) {
	var none principal.Principal

	return none, errPrincipalsDown
}

// countedPrincipals is the reader of the principals. It counts its reads.
type countedPrincipals struct {
	mfasvc.PrincipalRecords

	reads atomic.Int32
}

func (c *countedPrincipals) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	c.reads.Add(1)

	p, err := c.PrincipalRecords.GetPrincipal(ctx, id)
	if err != nil {
		return p, fmt.Errorf("counted read: %w", err)
	}

	return p, nil
}

// TestUnknownPasskeyReadsAPersonToo checks that an end with an unknown passkey
// makes the same reads as one with a known passkey, so that the time of the
// answer does not tell which credential IDs exist.
func TestUnknownPasskeyReadsAPersonToo(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	known, _ := f.register(t, alice, "laptop")

	for _, tc := range []struct {
		cred *webauthntest.Credential
		name string
	}{{name: "known", cred: known}, {name: "unknown", cred: unknownKey(t)}} {
		persons := &countedPrincipals{PrincipalRecords: f.store, reads: atomic.Int32{}}

		svc, err := mfasvc.New(mfasvc.Config{
			Store: f.store, Used: f.store, Principals: persons, Lanes: nil, RP: watched(t), Audit: f.store,
			Now: f.clock.now, Log: nil, Authorizer: nil, Reach: nil, FreshWindow: testFreshWindow,
		})
		if err != nil {
			t.Fatalf("service: %v", err)
		}

		// Only the count of the reads matters here.
		_, err = f.finishOn(t, svc, signIn(), f.assertion(t, signIn(), tc.cred, same))
		if n := persons.reads.Load(); n != 1 {
			t.Errorf("%s: reads of the person = %d, want 1 (err = %v)", tc.name, n, err)
		}
	}
}

// TestSignInNeedsThePersonOfThePasskey checks that a read of the person that
// fails is an outage: without it, no lane is known.
func TestSignInNeedsThePersonOfThePasskey(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	cred, _ := f.register(t, alice, "laptop")
	rp := counting(t, false)

	svc, err := mfasvc.New(mfasvc.Config{
		Store:       f.store,
		Used:        f.store,
		Principals:  downPrincipals{PrincipalRecords: nil},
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

	_, err = f.finishOn(t, svc, signIn(), f.assertion(t, signIn(), cred, same))
	if !errors.Is(err, mfa.ErrUnavailable) || !errors.Is(err, mfasvc.ErrNotRecorded) || rp.assertions.Load() != 0 {
		t.Fatalf("err = %v, checks = %d, want an outage before the check", err, rp.assertions.Load())
	}
}

func TestLanesFollowTheCores(t *testing.T) {
	t.Parallel()

	for cores, want := range map[int]int{0: 1, 1: 1, 2: 1, 3: 1, 4: 2, 64: 32} {
		if got := mfasvc.NewLanes(cores).CommonPlaces(); got != want {
			t.Errorf("places of %d cores = %d, want %d", cores, got, want)
		}
	}
}

// TestCounterRegressionSpendsAUnit ends a sign-in with a counter that went back.
// The failure spends one unit of the budget of the address.
func TestCounterRegressionSpendsAUnit(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	cred, _ := f.register(t, alice, "laptop")

	if _, err := f.finish(t, signIn(), f.assertion(t, signIn(), cred, counter(10))); err != nil {
		t.Fatalf("sign-in with counter 10: %v", err)
	}

	response := f.assertion(t, signIn(), cred, counter(7))
	end := endOf(f.startOf(t, response), response)
	spent := 0
	end.Spend = func(context.Context) bool {
		spent++

		return true
	}

	_, err := f.svc.FinishSignIn(t.Context(), anonymous(), end)
	if !errors.Is(err, mfa.ErrCounterRegressed) || spent != 1 {
		t.Fatalf("err = %v, units = %d, want ErrCounterRegressed and 1", err, spent)
	}
}
