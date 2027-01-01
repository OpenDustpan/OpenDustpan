package mfasvc_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/totp"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// fixedPolicy is a policy source with one answer.
type fixedPolicy struct {
	err    error
	policy mfa.Policy
}

func (p fixedPolicy) Policy(context.Context) (mfa.Policy, error) { return p.policy, p.err }

func policyOn(forAll bool) fixedPolicy {
	p := mfa.DefaultPolicy()
	p.Enabled, p.RequireForAll = true, forAll

	return fixedPolicy{err: nil, policy: p}
}

// countingCodes counts the compares of TOTP codes.
type countingCodes struct {
	codes *totp.Codes
	n     atomic.Int64
}

func (c *countingCodes) Match(ctx context.Context, f *stepup.TOTP, code string, at time.Time) (int64, bool, error) {
	c.n.Add(1)

	return c.codes.Match(ctx, f, code, at)
}

// gateFixture is a gate over the store of a fixture. alice has a TOTP factor
// with the secret and the recovery codes; bob has no factor.
type gateFixture struct {
	*fixture

	gate   *mfasvc.Gate
	codes  *countingCodes
	cfg    mfasvc.GateConfig
	secret []byte
}

func newGateFixture(t *testing.T) *gateFixture {
	t.Helper()

	f := newFixture(t)

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: f.store, Providers: f.store, Inactivity: nil, Now: f.clock.now,
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	ring := sessionkeytest.NewRingHarness(t)

	secrets, err := secret.NewInstallationSecrets(secret.InstallationConfig{
		Keys: f.store, Wrapper: ring.Wrapper, Now: f.clock.now,
	})
	if err != nil {
		t.Fatalf("secrets: %v", err)
	}

	codes, err := totp.New(secrets)
	if err != nil {
		t.Fatalf("codes: %v", err)
	}

	counted := &countingCodes{codes: codes, n: atomic.Int64{}}
	g := &gateFixture{fixture: f, gate: nil, codes: counted, secret: nil, cfg: mfasvc.GateConfig{
		Policy: policyOn(false), Store: f.store, TOTP: f.store, Codes: counted, Assertions: f.svc, States: f.store,
		Sessions: sessions, Sealer: ring.Ring.StateSealer(), Audit: f.store, Locks: f.store, Log: nil,
	}}
	g.rebuild(t)
	g.enroll(t)

	return g
}

func (g *gateFixture) rebuild(t *testing.T) {
	t.Helper()

	gate, err := mfasvc.NewGate(g.cfg)
	if err != nil {
		t.Fatalf("gate: %v", err)
	}

	g.gate = gate
}

func (g *gateFixture) enroll(t *testing.T) {
	t.Helper()

	var err error
	if g.secret, err = totp.NewSecret(); err != nil {
		t.Fatalf("secret: %v", err)
	}

	ref, at := stepup.TOTPRef{PersonID: alice, ID: "tot-alice"}, g.clock.now()

	sealed, err := g.codes.codes.Seal(t.Context(), ref, g.secret)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}

	e := base(at, principal.Ref(alice))
	refused := e
	refused.Outcome = audit.OutcomeDenied

	factor := stepup.TOTP{
		ID: ref.ID, PersonID: alice, Sealed: sealed, Pending: true, PendingUntil: at.Add(10 * time.Minute),
		LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
	}

	if err := g.store.EnrollTOTP(t.Context(), factor, e, refused); err != nil {
		t.Fatalf("enroll: %v", err)
	}

	_, confirmErr := g.store.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{TOTPRef: ref, Step: 1, At: at, Generation: 0},
		e,
		refused,
	)
	if confirmErr != nil {
		t.Fatalf("confirm: %v", confirmErr)
	}

	ds := make([]mfa.Digest, 0, mfa.RecoveryCodeCount)
	for i := range mfa.RecoveryCodeCount {
		ds = append(ds, mfa.DigestOf([]byte("recovery-"+strconv.Itoa(i))))
	}

	if err := g.store.ReplaceRecoveryCodes(t.Context(), alice, ds, e, refused); err != nil {
		t.Fatalf("recovery codes: %v", err)
	}
}

func (g *gateFixture) entryBase() audit.Entry {
	return base(g.clock.now(), "sign-in")
}

func (g *gateFixture) first(t *testing.T, id string) *mfasvc.FirstFactor {
	t.Helper()

	st, err := g.store.PrincipalState(t.Context(), id)
	if err != nil {
		t.Fatalf("state: %v", err)
	}

	return &mfasvc.FirstFactor{
		AuthTime: g.clock.now(), PersonID: id, Provider: session.LocalProviderID,
		Stored: nil, Generation: st.Generation, SSOProviderExists: false, LocalPasswordSet: false,
		Counts: nil,
	}
}

// pending gives the password of alice and returns the pending cookie.
func (g *gateFixture) pending(t *testing.T) string {
	t.Helper()

	got, err := g.gate.Begin(t.Context(), g.entryBase(), g.first(t, alice))
	if err != nil || !got.Needed || got.Cookie == "" {
		t.Fatalf("begin = needed %t, %v; want a pending sign-in", got.Needed, err)
	}

	return got.Cookie
}

func (g *gateFixture) code() string {
	return totp.Code(g.secret, totp.StepOf(g.clock.now()))
}

// wrongCode returns a code that no step near now has.
func (g *gateFixture) wrongCode() string {
	now := totp.StepOf(g.clock.now())

	for i := range 10 {
		c := "00000" + strconv.Itoa(i)
		if c != totp.Code(g.secret, now-1) && c != totp.Code(g.secret, now) && c != totp.Code(g.secret, now+1) {
			return c
		}
	}

	return ""
}

func (g *gateFixture) answer(t *testing.T, cookie string, m mfasvc.SecondFactor, code string) (session.Session, error) {
	t.Helper()

	got, err := g.gate.Finish(t.Context(), g.entryBase(), cookie, &mfasvc.FactorAnswer{
		Method: m, Code: code, Response: nil,
	})

	return got.Session, err
}

// refusals counts the entries of a refusal. An entry with the outcome success
// is no refusal.
func (g *gateFixture) refusals(t *testing.T) int {
	t.Helper()

	n := 0

	entries := g.entries(t, mfasvc.ActionSecondFactorRefused)
	for i := range entries {
		if entries[i].Outcome != audit.OutcomeSuccess {
			n++
		}
	}

	return n
}

// wantRefused checks a refusal with no session and exactly one denial entry.
func (g *gateFixture) wantRefused(t *testing.T, what, cookie string, m mfasvc.SecondFactor, code string) {
	t.Helper()

	before := g.refusals(t)

	sess, err := g.answer(t, cookie, m, code)
	if !errors.Is(err, mfasvc.ErrSecondFactorFailed) || sess.ID != "" {
		t.Errorf("%s: session %q, err = %v; want ErrSecondFactorFailed and no session", what, sess.ID, err)
	}

	if got := g.refusals(t) - before; got != 1 {
		t.Errorf("%s: %d denial entries, want 1", what, got)
	}
}

func TestBeginFollowsTheGateRule(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)

	for name, tc := range map[string]struct {
		policy mfa.PolicySource
		person string
		sso    bool
		want   bool
	}{
		"MFA off, a factor":           {fixedPolicy{err: nil, policy: mfa.DefaultPolicy()}, alice, false, false},
		"a factor":                    {policyOn(false), alice, false, true},
		"no factor":                   {policyOn(false), bob, false, false},
		"no factor, required for all": {policyOn(true), bob, false, true},
		"no factor, SSO provider":     {policyOn(false), bob, true, true},
	} {
		g.cfg.Policy = tc.policy
		g.rebuild(t)

		f := g.first(t, tc.person)
		f.SSOProviderExists, f.LocalPasswordSet = tc.sso, tc.sso

		got, err := g.gate.Begin(t.Context(), g.entryBase(), f)
		if err != nil || got.Needed != tc.want || (got.Cookie != "") != tc.want {
			t.Errorf("%s: needed %t, %v; want %t", name, got.Needed, err, tc.want)
		}
	}
}

func TestBeginFailsClosedOnAPolicyError(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	// The policy says off next to its error: the error decides.
	g.cfg.Policy = fixedPolicy{err: errSettings, policy: mfa.DefaultPolicy()}
	g.rebuild(t)

	_, err := g.gate.Begin(t.Context(), g.entryBase(), g.first(t, bob))
	if !errors.Is(err, mfa.ErrUnavailable) || g.refusals(t) != 1 {
		t.Fatalf("begin = %v with %d entries; want ErrUnavailable and 1 entry", err, g.refusals(t))
	}
}

var errFactorRead = errors.New("the store is down")

// noPasskeyRead is a store that cannot read the passkeys.
type noPasskeyRead struct{ mfasvc.GateStore }

func (noPasskeyRead) Passkeys(context.Context, string) ([]mfa.Passkey, error) {
	return nil, errFactorRead
}

// noTOTPRead is a store that cannot read the TOTP factors.
type noTOTPRead struct{ stepup.TOTPStore }

func (noTOTPRead) TOTP(context.Context, string) (stepup.TOTP, error) {
	return stepup.TOTP{}, errFactorRead
}

// TestBeginFailsClosedOnAFactorError checks that a factor that cannot be read
// never makes the password enough.
func TestBeginFailsClosedOnAFactorError(t *testing.T) {
	t.Parallel()

	for name, broken := range map[string]func(*mfasvc.GateConfig){
		"passkeys": func(c *mfasvc.GateConfig) { c.Store = noPasskeyRead{GateStore: c.Store} },
		"TOTP":     func(c *mfasvc.GateConfig) { c.TOTP = noTOTPRead{TOTPStore: c.TOTP} },
	} {
		g := newGateFixture(t)
		broken(&g.cfg)
		g.rebuild(t)

		got, err := g.gate.Begin(t.Context(), g.entryBase(), g.first(t, alice))
		if !errors.Is(err, mfa.ErrUnavailable) || got.Needed || g.refusals(t) != 1 {
			t.Errorf("%s: begin = needed %t, %v with %d entries; want ErrUnavailable and 1 entry",
				name, got.Needed, err, g.refusals(t))
		}
	}
}

// anyRecoveryCode is a store that accepts each recovery code.
type anyRecoveryCode struct{ mfasvc.GateStore }

func (anyRecoveryCode) UseRecoveryCode(
	context.Context, string, mfa.Digest, audit.Entry, audit.Entry,
) (int, error) {
	return 1, nil
}

// TestRecoveryCodeFormIsCheckedByTheGateAlone checks the form of a recovery
// code with a store that accepts every code.
func TestRecoveryCodeFormIsCheckedByTheGateAlone(t *testing.T) {
	t.Parallel()

	for name, code := range map[string]string{
		"empty": "", "too long": strings.Repeat("a", 65), "a line feed": "recovery-0\n", "a hidden rune": "recovery\u200b-0",
	} {
		g := newGateFixture(t)
		g.cfg.Store = anyRecoveryCode{GateStore: g.cfg.Store}
		g.rebuild(t)
		g.wantRefused(t, name, g.pending(t), mfasvc.SecondFactorRecoveryCode, code)
	}
}

func TestSecondFactorGivesOneSession(t *testing.T) {
	t.Parallel()

	for m, code := range map[mfasvc.SecondFactor]func(*gateFixture) string{
		mfasvc.SecondFactorTOTP:         (*gateFixture).code,
		mfasvc.SecondFactorRecoveryCode: func(*gateFixture) string { return "recovery-3" },
	} {
		g := newGateFixture(t)
		cookie := g.pending(t)

		sess, err := g.answer(t, cookie, m, code(g))
		if err != nil || sess.PrincipalID != alice || sess.Provider != session.LocalProviderID {
			t.Fatalf("%s: session %+v, %v", m, sess, err)
		}

		// The sealer needs the nonzero generation of the stored session
		// to make the access cookie.
		if stored, err := g.store.GetSession(t.Context(), sess.ID); err != nil || sess.Generation == 0 ||
			sess.Generation != stored.Generation {
			t.Errorf("%s: generation %d, want the stored %d (%v)", m, sess.Generation, stored.Generation, err)
		}

		if g.refusals(t) != 0 {
			t.Errorf("%s: a good factor wrote %d denial entries", m, g.refusals(t))
		}

		if !sess.AuthTime.Equal(g.clock.now()) {
			t.Errorf("%s: authentication time %s, want the time of the password", m, sess.AuthTime)
		}

		// A cookie can come back, but no factor works twice.
		g.wantRefused(t, string(m)+" again", cookie, m, code(g))
	}
}

func TestSecondFactorRefusesReplay(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	first, second := g.pending(t), g.pending(t)
	code := g.code()

	if _, err := g.answer(t, first, mfasvc.SecondFactorTOTP, code); err != nil {
		t.Fatalf("first use: %v", err)
	}

	g.wantRefused(t, "replayed TOTP code", second, mfasvc.SecondFactorTOTP, code)

	third := g.pending(t)
	if _, err := g.answer(t, third, mfasvc.SecondFactorRecoveryCode, "recovery-1"); err != nil {
		t.Fatalf("recovery code: %v", err)
	}

	g.wantRefused(t, "used recovery code", g.pending(t), mfasvc.SecondFactorRecoveryCode, "recovery-1")
}

func TestSecondFactorRefusesHostileInput(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	good := g.pending(t)

	g.wantRefused(t, "no cookie", "", mfasvc.SecondFactorTOTP, g.code())
	g.wantRefused(t, "forged cookie", "v1.forged", mfasvc.SecondFactorTOTP, g.code())
	g.wantRefused(t, "changed cookie", good+"A", mfasvc.SecondFactorTOTP, g.code())
	g.wantRefused(t, "unknown method", good, "email", "123456")
	g.wantRefused(t, "malformed code", good, mfasvc.SecondFactorTOTP, "12 456")

	late := g.pending(t)
	g.clock.add(mfa.PendingLifetime)
	g.wantRefused(t, "expired", late, mfasvc.SecondFactorRecoveryCode, "recovery-0")

	if left, leftErr := g.store.RecoveryCodesLeft(t.Context(), alice); leftErr != nil || left != mfa.RecoveryCodeCount {
		t.Errorf("recovery codes left = %d, %v; a refusal spent a code", left, leftErr)
	}
}

// resetAlice bumps the session generation of alice, as a password reset does.
func (g *gateFixture) resetAlice(t *testing.T) {
	t.Helper()

	e := base(g.clock.now(), principal.Ref(alice))
	if _, err := g.store.BumpGeneration(t.Context(), alice, session.BumpPassword, 0, e); err != nil {
		t.Fatalf("bump: %v", err)
	}
}

// TestResetEndsThePendingSignIn checks that a reset between the password and
// the second factor ends the sign-in, and that it spends no recovery code.
func TestResetEndsThePendingSignIn(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	cookie := g.pending(t)

	g.resetAlice(t)

	g.wantRefused(t, "after a reset", cookie, mfasvc.SecondFactorRecoveryCode, "recovery-0")

	if left, err := g.store.RecoveryCodesLeft(t.Context(), alice); err != nil || left != mfa.RecoveryCodeCount {
		t.Errorf("recovery codes left = %d, %v; the refusal spent a code", left, err)
	}
}

// lock sends wrong recovery codes up to the limit of the person, each with a
// new pending sign-in.
func (g *gateFixture) lock(t *testing.T) {
	t.Helper()

	for range authgate.DefaultFactorLimit {
		g.wantRefused(t, "a wrong code", g.pending(t), mfasvc.SecondFactorRecoveryCode, "recovery-wrong")
	}
}

// TestLockHoldsForEachFactor checks that wrong codes of one kind lock every
// kind of factor, for an old and a new pending sign-in, that a locked attempt
// spends no recovery code, and that the end of the lock lets the person in.
func TestLockHoldsForEachFactor(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	g.register(t, alice, "laptop")

	old := g.pending(t)
	g.lock(t)

	for _, cookie := range []string{old, g.pending(t)} {
		g.wantRefused(t, "TOTP", cookie, mfasvc.SecondFactorTOTP, g.code())
		g.wantRefused(t, "recovery code", cookie, mfasvc.SecondFactorRecoveryCode, "recovery-0")
		g.wantRefused(t, "passkey", cookie, mfasvc.SecondFactorPasskey, "")

		_, err := g.gate.PasskeyOptions(t.Context(), g.entryBase(), cookie, freeStart)
		if !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
			t.Errorf("passkey options under the lock: err = %v, want ErrSecondFactorFailed", err)
		}
	}

	if left, err := g.store.RecoveryCodesLeft(t.Context(), alice); err != nil || left != mfa.RecoveryCodeCount {
		t.Errorf("recovery codes left = %d, %v; a locked attempt spent a code", left, err)
	}

	if n := len(g.entries(t, authgate.ActionNameLocked)); n != 1 {
		t.Errorf("%d entries of the lock, want 1", n)
	}

	if err := g.store.ClearNameFailures(t.Context(), authgate.ScopeFactor, alice, ""); err != nil {
		t.Fatalf("clear: %v", err)
	}

	if _, err := g.answer(t, old, mfasvc.SecondFactorTOTP, g.code()); err != nil {
		t.Errorf("a valid code after the lock: %v, want a session", err)
	}
}

// TestOnlyASessionClearsTheCount checks that a correct password does not reset
// the count, and that a full sign-in does.
func TestOnlyASessionClearsTheCount(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)

	failures := func() int {
		locks, err := g.store.NameLocks(t.Context(), authgate.ScopeFactor, alice)
		if err != nil {
			t.Fatalf("locks: %v", err)
		}

		if len(locks) == 0 {
			return 0
		}

		return locks[0].Failures
	}

	for range 3 {
		g.wantRefused(t, "a wrong code", g.pending(t), mfasvc.SecondFactorTOTP, g.wrongCode())
	}

	cookie := g.pending(t)
	if got := failures(); got != 3 {
		t.Fatalf("count after a new password = %d, want 3", got)
	}

	if _, err := g.answer(t, cookie, mfasvc.SecondFactorTOTP, g.code()); err != nil {
		t.Fatalf("a valid code: %v", err)
	}

	if got := failures(); got != 0 {
		t.Fatalf("count after a session = %d, want 0", got)
	}
}

// TestSealedClaimsAloneGiveNoFullSession checks the claims of a cookie with a
// good seal: a sign-in that can only enroll, and one with no generation.
func TestSealedClaimsAloneGiveNoFullSession(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	at := g.clock.now()

	st, err := g.store.PrincipalState(t.Context(), alice)
	if err != nil {
		t.Fatalf("state: %v", err)
	}

	for name, tc := range map[string]struct {
		restriction session.Restriction
		generation  uint64
	}{
		"enroll only":   {session.RestrictionEnrollOnly, st.Generation},
		"no generation": {session.RestrictionNone, 0},
	} {
		// The state equals the claim, so that only the check of the claims can
		// refuse.
		same := st
		same.Generation = tc.generation

		g.cfg.States = staleStates{state: same}
		g.cfg.Sealer = fixedClaims{StateSealer: g.cfg.Sealer, claims: session.PendingClaims{
			CreatedAt:        at,
			ExpiresAt:        at.Add(mfa.PendingLifetime),
			AuthTime:         at,
			PrincipalID:      alice,
			Provider:         session.LocalProviderID,
			DirectoryURL:     "",
			DirectorySubject: "",
			DirectoryVersion: 0,
			Restriction:      tc.restriction,
			Generation:       tc.generation,
			RefreshKey:       session.Thumbprint{},
			Counts:           nil,
		}}
		g.rebuild(t)
		g.wantRefused(t, name, "any", mfasvc.SecondFactorTOTP, g.code())
	}
}

// fixedClaims opens every cookie as claims.
type fixedClaims struct {
	session.StateSealer

	claims session.PendingClaims
}

func (f fixedClaims) OpenPending(context.Context, string, time.Time) (session.PendingClaims, error) {
	return f.claims, nil
}

// brokenLocks fails the calls that broken names.
type brokenLocks struct {
	mfasvc.FactorLocks

	add, list bool
}

func (b brokenLocks) AddNameFailure(ctx context.Context, f authgate.NameFailure) (authgate.NameLock, error) {
	if b.add {
		return authgate.NameLock{}, errFactorRead
	}

	return b.FactorLocks.AddNameFailure(ctx, f)
}

func (b brokenLocks) NameLocks(ctx context.Context, scope, name string) ([]authgate.NameLock, error) {
	if b.list {
		return nil, errFactorRead
	}

	return b.FactorLocks.NameLocks(ctx, scope, name)
}

func (b brokenLocks) ClearNameFailures(context.Context, string, string, string) error {
	return errFactorRead
}

// brokenRecovery cannot use a recovery code.
type brokenRecovery struct{ mfasvc.GateStore }

func (brokenRecovery) UseRecoveryCode(
	context.Context, string, mfa.Digest, audit.Entry, audit.Entry,
) (int, error) {
	return 0, errFactorRead
}

// brokenAccept cannot accept a time step.
type brokenAccept struct{ stepup.TOTPStore }

func (brokenAccept) AcceptSignInStep(context.Context, stepup.TOTPRef, int64, time.Time, audit.Entry) error {
	return errFactorRead
}

type brokenStates struct{}

func (brokenStates) PrincipalState(context.Context, string) (session.PrincipalState, error) {
	return session.PrincipalState{}, errFactorRead
}

type brokenCodes struct{}

func (brokenCodes) Match(context.Context, *stepup.TOTP, string, time.Time) (int64, bool, error) {
	return 0, true, errFactorRead
}

type brokenStart struct{ mfasvc.SessionStarter }

func (brokenStart) Start(context.Context, audit.Entry, session.Start) (session.Session, session.Secret, error) {
	return session.Session{}, session.Secret{}, errFactorRead
}

// TestFinishFailsClosed checks each dependency that cannot answer: the factor
// is good, and the person gets no session and one entry of the failure.
func TestFinishFailsClosed(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		broken func(*mfasvc.GateConfig)
		method mfasvc.SecondFactor
	}{
		"count": {func(c *mfasvc.GateConfig) {
			c.Locks = brokenLocks{FactorLocks: c.Locks, add: true, list: false}
		}, mfasvc.SecondFactorTOTP},
		"state":  {func(c *mfasvc.GateConfig) { c.States = brokenStates{} }, mfasvc.SecondFactorTOTP},
		"factor": {func(c *mfasvc.GateConfig) { c.TOTP = noTOTPRead{TOTPStore: c.TOTP} }, mfasvc.SecondFactorTOTP},
		"compare": {
			func(c *mfasvc.GateConfig) { c.Codes = brokenCodes{} }, mfasvc.SecondFactorTOTP,
		},
		"accept": {func(c *mfasvc.GateConfig) { c.TOTP = brokenAccept{TOTPStore: c.TOTP} }, mfasvc.SecondFactorTOTP},
		"recovery code": {
			func(c *mfasvc.GateConfig) { c.Store = brokenRecovery{GateStore: c.Store} }, mfasvc.SecondFactorRecoveryCode,
		},
		"session": {
			func(c *mfasvc.GateConfig) { c.Sessions = brokenStart{SessionStarter: c.Sessions} }, mfasvc.SecondFactorTOTP,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newGateFixture(t)
			cookie := g.pending(t)

			tc.broken(&g.cfg)
			g.rebuild(t)

			code := g.code()
			if tc.method == mfasvc.SecondFactorRecoveryCode {
				code = "recovery-0"
			}

			sess, err := g.answer(t, cookie, tc.method, code)
			if !errors.Is(err, mfa.ErrUnavailable) || sess.ID != "" || g.refusals(t) != 1 {
				t.Errorf("session %q, err = %v, %d entries; want ErrUnavailable, no session and 1 entry",
					sess.ID, err, g.refusals(t))
			}
		})
	}
}

// TestPasskeyOptionsFailClosed checks the state of the person and the lock
// before the server gives the credential IDs.
func TestPasskeyOptionsFailClosed(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		broken func(*mfasvc.GateConfig)
		want   error
	}{
		"lock not readable": {func(c *mfasvc.GateConfig) {
			c.Locks = brokenLocks{FactorLocks: c.Locks, add: false, list: true}
		}, mfa.ErrUnavailable},
		"state not readable": {func(c *mfasvc.GateConfig) { c.States = brokenStates{} }, mfa.ErrUnavailable},
		"no passkeys":        {func(c *mfasvc.GateConfig) { c.Assertions = nil }, mfasvc.ErrSecondFactorFailed},
	} {
		g := newGateFixture(t)
		g.register(t, alice, "laptop")

		cookie := g.pending(t)

		tc.broken(&g.cfg)
		g.rebuild(t)

		options, err := g.gate.PasskeyOptions(t.Context(), g.entryBase(), cookie, freeStart)
		if !errors.Is(err, tc.want) || options != nil || g.refusals(t) != 1 {
			t.Errorf("%s: options %s, err = %v, %d entries; want %v and 1 entry",
				name, options, err, g.refusals(t), tc.want)
		}
	}
}

// TestFailedClearKeepsTheSession checks the safe direction of the clear.
func TestFailedClearKeepsTheSession(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	g.cfg.Locks = brokenLocks{FactorLocks: g.cfg.Locks, add: false, list: false}
	g.rebuild(t)

	if _, err := g.answer(t, g.pending(t), mfasvc.SecondFactorTOTP, g.code()); err != nil {
		t.Fatalf("a valid code: %v, want a session", err)
	}
}

// TestClosedConnectionKeepsTheRefusal checks that a client that goes away
// during the compare cannot stop the entry of the refusal.
func TestClosedConnectionKeepsTheRefusal(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	cookie := g.pending(t)

	ctx, cancel := context.WithCancel(t.Context())
	g.cfg.Codes = cancelingCodes{cancel: cancel}
	g.rebuild(t)

	_, err := g.gate.Finish(ctx, g.entryBase(), cookie, &mfasvc.FactorAnswer{
		Method: mfasvc.SecondFactorTOTP, Code: "123456", Response: nil,
	})
	if !errors.Is(err, mfasvc.ErrSecondFactorFailed) || g.refusals(t) != 1 {
		t.Fatalf("err = %v with %d entries; want ErrSecondFactorFailed and 1 entry", err, g.refusals(t))
	}
}

// cancelingCodes cancels the request and refuses the code.
type cancelingCodes struct{ cancel context.CancelFunc }

func (c cancelingCodes) Match(context.Context, *stepup.TOTP, string, time.Time) (int64, bool, error) {
	c.cancel()

	return 0, false, nil
}

// staleStates answers the state of a person as it was before a change, as if
// the check of the gate did not exist.
type staleStates struct{ state session.PrincipalState }

func (s staleStates) PrincipalState(context.Context, string) (session.PrincipalState, error) {
	return s.state, nil
}

// TestStoreAloneRefusesAnOldGeneration checks the second layer of the reset:
// the transaction that stores the session.
func TestStoreAloneRefusesAnOldGeneration(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)

	st, err := g.store.PrincipalState(t.Context(), alice)
	if err != nil {
		t.Fatalf("state: %v", err)
	}

	g.cfg.States = staleStates{state: st}
	g.rebuild(t)

	cookie := g.pending(t)

	g.resetAlice(t)

	g.wantRefused(t, "the store with an old generation", cookie, mfasvc.SecondFactorTOTP, g.code())
}

// refusingCodes refuses each code and gives a time step that the store would
// accept.
type refusingCodes struct{ step int64 }

func (c refusingCodes) Match(context.Context, *stepup.TOTP, string, time.Time) (int64, bool, error) {
	return c.step, false, nil
}

// TestWrongCodeIsRefusedByTheGateAlone checks the result of the compare alone:
// the store would accept the time step.
func TestWrongCodeIsRefusedByTheGateAlone(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	g.cfg.Codes = refusingCodes{step: totp.StepOf(g.clock.now())}
	g.rebuild(t)

	g.wantRefused(t, "a wrong code with a good step", g.pending(t), mfasvc.SecondFactorTOTP, g.code())
}

func TestDisabledPersonGetsNoSession(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)

	st, err := g.store.PrincipalState(t.Context(), alice)
	if err != nil {
		t.Fatalf("state: %v", err)
	}

	for name, change := range map[string]func(*session.PrincipalState){
		"disabled":    func(s *session.PrincipalState) { s.Owner.DisabledAt = g.clock.now() },
		"break-glass": func(s *session.PrincipalState) { s.Owner.BreakGlass = true },
		"an agent":    func(s *session.PrincipalState) { s.Owner.Kind = principal.KindAgent },
		"another ID":  func(s *session.PrincipalState) { s.Owner.ID = bob },
	} {
		changed := st
		change(&changed)

		g.cfg.States = staleStates{state: changed}
		g.rebuild(t)
		g.wantRefused(t, name, g.pending(t), mfasvc.SecondFactorTOTP, g.code())
	}
}

// assert returns the response of cred to the request options.
func (g *gateFixture) assert(t *testing.T, cred *webauthntest.Credential, options []byte) []byte {
	t.Helper()

	c, err := webauthntest.ChallengeOf(options)
	if err != nil {
		t.Fatalf("challenge: %v", err)
	}

	response, err := g.auth.Assert(cred, webauthntest.For(c))
	if err != nil {
		t.Fatalf("assert: %v", err)
	}

	return response
}

// parallelWrong sends n wrong codes at the same time, in turn over cookies.
func (g *gateFixture) parallelWrong(t *testing.T, n int, cookies []string) {
	t.Helper()

	wrong, e := g.wrongCode(), g.entryBase()

	var wg sync.WaitGroup

	for i := range n {
		wg.Go(func() {
			_, err := g.gate.Finish(t.Context(), e, cookies[i%len(cookies)], &mfasvc.FactorAnswer{
				Method: mfasvc.SecondFactorTOTP, Code: wrong, Response: nil,
			})
			if err == nil {
				t.Error("a wrong code gave a session")
			}
		})
	}

	wg.Wait()
}

// TestSecondFactorCountsBeforeCompare checks that parallel guesses, over one
// copied cookie or over many, get no more compares than the limit.
func TestSecondFactorCountsBeforeCompare(t *testing.T) {
	t.Parallel()

	for name, n := range map[string]int{"one cookie": 1, "many cookies": 10} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newGateFixture(t)

			cookies := make([]string, n)
			for i := range cookies {
				cookies[i] = g.pending(t)
			}

			g.parallelWrong(t, 3*authgate.DefaultFactorLimit, cookies)

			if got := g.codes.n.Load(); got != authgate.DefaultFactorLimit {
				t.Errorf("%d compares, want %d", got, authgate.DefaultFactorLimit)
			}

			g.wantRefused(t, "locked", g.pending(t), mfasvc.SecondFactorTOTP, g.code())
		})
	}
}

func TestStepUpLockoutNeverBlocksSignIn(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	e := g.entryBase()

	for range stepup.TOTPLockLimit {
		if _, err := g.store.BeginTOTPAttempt(t.Context(), alice, g.clock.now(), e, e); err != nil {
			t.Fatalf("step-up attempt: %v", err)
		}
	}

	if _, err := g.store.BeginTOTPAttempt(t.Context(), alice, g.clock.now(), e, e); !errors.Is(err, stepup.ErrLocked) {
		t.Fatalf("step-up attempt = %v, want ErrLocked", err)
	}

	if _, err := g.answer(t, g.pending(t), mfasvc.SecondFactorTOTP, g.code()); err != nil {
		t.Fatalf("sign-in under a step-up lock: %v", err)
	}
}

func TestPasskeySecondFactorIsBoundToThePendingSignIn(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	cred, _ := g.register(t, alice, "laptop")
	first, second := g.pending(t), g.pending(t)

	options, err := g.gate.PasskeyOptions(t.Context(), g.entryBase(), first, freeStart)
	if err != nil {
		t.Fatalf("options: %v", err)
	}

	response := g.assert(t, cred, options)

	finish := func(cookie string) (mfasvc.SecondFactorSignIn, error) {
		return g.gate.Finish(t.Context(), g.entryBase(), cookie, &mfasvc.FactorAnswer{
			Method: mfasvc.SecondFactorPasskey, Code: "", Response: response,
		})
	}

	if _, err = finish(second); !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
		t.Fatalf("a response of another pending sign-in = %v, want ErrSecondFactorFailed", err)
	}

	if options, err = g.gate.PasskeyOptions(t.Context(), g.entryBase(), first, freeStart); err != nil {
		t.Fatalf("options again: %v", err)
	}

	response = g.assert(t, cred, options)

	got, err := finish(first)
	if err != nil || got.Session.PrincipalID != alice {
		t.Fatalf("passkey = %+v, %v", got.Session, err)
	}
}

// goneClient closes the connection of the client before each append, and
// appends with the context of the call.
type goneClient struct {
	mfasvc.Auditor

	leave context.CancelFunc
}

func (c goneClient) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	c.leave()

	return c.Auditor.AppendServer(ctx, e)
}

// TestClosedConnectionKeepsThePasskeyRefusal checks that a client that goes
// away after the check of a passkey cannot stop the entry of the refusal.
func TestClosedConnectionKeepsThePasskeyRefusal(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	rp, err := gowebauthn.New(externalURL)
	if err != nil {
		t.Fatalf("relying party: %v", err)
	}

	cred, _ := f.register(t, alice, "laptop")
	st := second("psi-1")
	response := f.assertion(t, st, cred, webauthntest.Ceremony.WithBadSignature)
	before := len(f.entries(t, mfasvc.ActionCeremonyRefused))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	svc, err := mfasvc.New(mfasvc.Config{
		Store:       f.store,
		Used:        f.store,
		RP:          rp,
		Audit:       goneClient{Auditor: f.store, leave: cancel},
		Now:         f.clock.now,
		Log:         nil,
		Authorizer:  nil,
		Reach:       nil,
		FreshWindow: nil,
		Principals:  f.store,
		Lanes:       nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	_, err = svc.FinishAssertion(ctx, st.a, st.kind, st.b, response)

	got := len(f.entries(t, mfasvc.ActionCeremonyRefused)) - before
	if !errors.Is(err, mfa.ErrVerification) || got != 1 {
		t.Fatalf("err = %v with %d new entries; want ErrVerification and 1", err, got)
	}
}

// freeStart is a budget of the starts that has units.
func freeStart(context.Context) error { return nil }

// errKeysDown is an error of the keys that seal the pending cookie.
var errKeysDown = errors.New("keys down")

// brokenKeys cannot read the keys of a pending cookie.
type brokenKeys struct {
	session.StateSealer

	err error
}

func (b brokenKeys) OpenPending(ctx context.Context, _ string, _ time.Time) (session.PendingClaims, error) {
	var none session.PendingClaims

	// A read of the keys stops with its context.
	if err := ctx.Err(); err != nil {
		return none, fmt.Errorf("read the keys: %w", err)
	}

	return none, b.err
}

// TestPendingCookieOutage opens a pending cookie while the keys cannot be read.
// That is an outage, which the caller records, and no wrong factor. A cookie that
// is not valid stays a refusal with an entry, also when the client went away.
func TestPendingCookieOutage(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err    error
		outage bool
	}{
		"keys down":   {errKeysDown, true},
		"timeout":     {context.DeadlineExceeded, true},
		"expired":     {session.ErrCookieExpired, false},
		"malformed":   {session.ErrCookieMalformed, false},
		"unknown key": {session.ErrCookieKeyUnknown, false},
		"changed":     {session.ErrCookieOpen, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newGateFixture(t)
			cookie := g.pending(t)
			g.cfg.Sealer = brokenKeys{StateSealer: g.cfg.Sealer, err: tc.err}
			g.rebuild(t)

			gone, leave := context.WithCancel(t.Context())
			leave()

			before := g.refusals(t)

			_, startErr := g.gate.PasskeyOptions(gone, g.entryBase(), cookie, freeStart)
			_, endErr := g.gate.Finish(gone, g.entryBase(), cookie, &mfasvc.FactorAnswer{
				Method: mfasvc.SecondFactorTOTP, Code: g.code(), Response: nil,
			})

			for _, err := range []error{startErr, endErr} {
				if errors.Is(err, mfa.ErrUnavailable) != tc.outage ||
					errors.Is(err, mfasvc.ErrNotRecorded) != tc.outage ||
					errors.Is(err, mfasvc.ErrSecondFactorFailed) == tc.outage {
					t.Errorf("err = %v, want an outage: %t", err, tc.outage)
				}
			}

			want := 2
			if tc.outage {
				want = 0
			}

			if got := g.refusals(t) - before; got != want {
				t.Errorf("%d entries, want %d", got, want)
			}
		})
	}
}

// TestPasskeyStartSpendsAfterTheCheck starts a passkey as a second factor. Only a
// valid pending sign-in uses a unit, and a spent budget stops the start.
func TestPasskeyStartSpendsAfterTheCheck(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	g.register(t, alice, "laptop")

	cookie, spent := g.pending(t), 0
	budget := func(context.Context) error {
		spent++
		if spent > 1 {
			return errKeysDown
		}

		return nil
	}

	if _, err := g.gate.PasskeyOptions(t.Context(), g.entryBase(), "bad", budget); err == nil || spent != 0 {
		t.Errorf("bad cookie: err = %v, %d units; want a refusal and none", err, spent)
	}

	if _, err := g.gate.PasskeyOptions(t.Context(), g.entryBase(), cookie, budget); err != nil || spent != 1 {
		t.Errorf("good cookie: err = %v, %d units; want none and 1", err, spent)
	}

	options, err := g.gate.PasskeyOptions(t.Context(), g.entryBase(), cookie, budget)
	if !errors.Is(err, mfasvc.ErrNotRecorded) || !errors.Is(err, errKeysDown) || options != nil {
		t.Errorf("spent budget: options %s, err = %v; want ErrNotRecorded", options, err)
	}

	if options, err = g.gate.PasskeyOptions(t.Context(), g.entryBase(), cookie, nil); err == nil || options != nil {
		t.Errorf("no budget: options %s, err = %v; want a refusal", options, err)
	}
}

// TestPasskeyBinding checks the authority and stable identity used on keyed retries.
func TestPasskeyBinding(t *testing.T) {
	t.Parallel()
	g := newGateFixture(t)
	g.register(t, alice, "laptop")
	cookie := g.pending(t)
	bind := func(cookie string) (mfasvc.Binding, error) {
		return g.gate.PasskeyBinding(t.Context(), g.entryBase(), cookie)
	}
	first, err := bind(cookie)
	if err != nil || first.PersonID != alice || first.PendingID == "" || first.PendingID == cookie {
		t.Fatalf("first binding did not identify this sign-in: %v", err)
	}
	if again, err := bind(cookie); err != nil || again != first {
		t.Fatalf("binding changed: %v", err)
	}
	if other, err := bind(g.pending(t)); err != nil || other.PendingID == first.PendingID {
		t.Fatalf("two pending sign-ins shared a binding: %v", err)
	}
	g.lock(t)
	if _, err := bind(cookie); !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
		t.Fatalf("locked replay: %v", err)
	}
}

// TestSecondFactorChecksStoredDirectory changes the stored provider after
// the password. A valid second factor cannot start a session on the old check.
func TestSecondFactorChecksStoredDirectory(t *testing.T) {
	t.Parallel()

	for _, change := range []string{"unchanged", "disable", "new version"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()

			checkStoredDirectoryAfterPassword(t, change)
		})
	}
}

func checkStoredDirectoryAfterPassword(t *testing.T, change string) {
	t.Helper()
	g := newGateFixture(t)
	provider := sessiontest.NewDirectoryConfig("dir", "ldaps://dir.example.org")
	entry := storetest.ServerChange(g.clock.now(), "sign-in-provider:dir")
	allow := func(context.Context, principal.GroupReads, []string, []string) error { return nil }
	if err := g.store.CreateProviderConfig(t.Context(), provider, entry, allow); err != nil {
		t.Fatal(err)
	}

	first := g.first(t, alice)
	first.Provider, first.Stored = provider.ID, provider.Used()
	pending, err := g.gate.Begin(t.Context(), g.entryBase(), first)
	if err != nil || !pending.Needed {
		t.Fatalf("begin = %v, want a pending sign-in", err)
	}

	if change == "unchanged" {
		sess, err := g.answer(t, pending.Cookie, mfasvc.SecondFactorTOTP, g.code())
		if err != nil || sess.Provider != provider.ID {
			t.Fatalf("sign-in with the same provider: %v", err)
		}
		return
	}

	provider.Version++
	provider.UpdatedAt = provider.UpdatedAt.Add(time.Second)
	provider.Enabled = change != "disable"
	provider.DisplayName = "new name"
	if err := g.store.UpdateProviderConfig(t.Context(), provider, entry, nil, allow); err != nil {
		t.Fatal(err)
	}
	g.wantRefused(t, change, pending.Cookie, mfasvc.SecondFactorTOTP, g.code())
}

func TestBeginRefusesAnotherStoredDirectory(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*session.ProviderConfig){
		"another ID": func(p *session.ProviderConfig) { p.ID = "other" },
		"disabled":   func(p *session.ProviderConfig) { p.Enabled = false },
		"damaged":    func(p *session.ProviderConfig) { p.Directory = nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGateFixture(t)
			provider := sessiontest.NewDirectoryConfig("dir", "ldaps://dir.example.org")
			first := g.first(t, alice)
			first.Provider, first.Stored = provider.ID, provider.Used()
			change(first.Stored)
			pending, err := g.gate.Begin(t.Context(), g.entryBase(), first)
			if !errors.Is(err, mfasvc.ErrSecondFactorFailed) || pending.Needed || g.refusals(t) != 1 {
				t.Fatalf("Begin = %v, want one refusal and no pending sign-in", err)
			}
		})
	}
}

// TestRefuseIncompletePendingDirectory checks the gate even when a sealer
// answers a claim that the first factor would not have written.
func TestRefuseIncompletePendingDirectory(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*session.PendingClaims){
		"no version":     func(c *session.PendingClaims) { c.DirectoryVersion = 0 },
		"no URL":         func(c *session.PendingClaims) { c.DirectoryURL = "" },
		"no subject":     func(c *session.PendingClaims) { c.DirectorySubject = "" },
		"local provider": func(c *session.PendingClaims) { c.Provider = session.LocalProviderID },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGateFixture(t)
			cookie := g.pending(t)
			c, err := g.cfg.Sealer.OpenPending(t.Context(), cookie, g.clock.now())
			if err != nil {
				t.Fatal(err)
			}
			c.Provider = "dir"
			c.DirectoryVersion, c.DirectoryURL, c.DirectorySubject = 1, "ldaps://dir.example.org", "entryUUID"
			change(&c)
			g.cfg.Sealer = fixedClaims{StateSealer: g.cfg.Sealer, claims: c}
			g.rebuild(t)
			g.wantRefused(t, name, cookie, mfasvc.SecondFactorTOTP, g.code())

			entries := g.entries(t, mfasvc.ActionSecondFactorRefused)
			if len(entries) != 1 || len(entries[0].Changes) != 1 ||
				entries[0].Changes[0].New != "the pending directory is not valid" {
				t.Fatal("the pending directory check did not record its refusal")
			}
		})
	}
}
