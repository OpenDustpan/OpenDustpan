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

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/totp"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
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
		Store: f.store, Providers: nil, Inactivity: nil, Now: f.clock.now,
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
		Sessions: sessions, Sealer: ring.Ring.StateSealer(), Audit: f.store, Locks: nil, Log: nil,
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

	if err := g.store.ConfirmTOTP(t.Context(), ref, at, e, refused); err != nil {
		t.Fatalf("confirm: %v", err)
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
		AuthTime: g.clock.now(), PersonID: id, Provider: session.LocalProviderID, Method: mfa.FirstPassword,
		Generation: st.Generation, SSOProviderExists: false, LocalPasswordSet: false,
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

		if g.refusals(t) != 0 {
			t.Errorf("%s: a good factor wrote %d denial entries", m, g.refusals(t))
		}

		// The pending sign-in works once, also with another good factor.
		g.wantRefused(t, string(m)+" again", cookie, mfasvc.SecondFactorRecoveryCode, "recovery-4")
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

	// A sealed cookie that the store never saw proves the password of no one.
	at := g.clock.now()

	unseen, err := g.cfg.Sealer.SealPending(t.Context(), session.PendingClaims{
		CreatedAt: at, ExpiresAt: at.Add(mfa.PendingLifetime), AuthTime: at, PrincipalID: alice,
		Provider: session.LocalProviderID, Restriction: session.RestrictionNone, Generation: 1,
		RefreshKey: session.Thumbprint{},
		Counts:     nil,
	})
	if err != nil {
		t.Fatalf("seal: %v", err)
	}

	g.wantRefused(t, "a cookie with no pending sign-in", unseen, mfasvc.SecondFactorTOTP, g.code())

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

// TestLastAttemptSpendsNoRecoveryCode checks that the attempt that makes the
// pending sign-in void refuses before it checks the factor: a good recovery
// code gives no session there, and the person keeps it.
func TestLastAttemptSpendsNoRecoveryCode(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	cookie := g.pending(t)

	for range mfa.PendingMaxFailures - 1 {
		g.wantRefused(t, "a wrong code", cookie, mfasvc.SecondFactorRecoveryCode, "recovery-wrong")
	}

	g.wantRefused(t, "the last attempt", cookie, mfasvc.SecondFactorRecoveryCode, "recovery-0")

	if left, err := g.store.RecoveryCodesLeft(t.Context(), alice); err != nil || left != mfa.RecoveryCodeCount {
		t.Errorf("recovery codes left = %d, %v; the last attempt spent a code", left, err)
	}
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

// changedRow is a store whose row of the pending sign-in was changed.
type changedRow struct {
	mfasvc.GateStore

	change func(*mfa.Pending)
}

func (c changedRow) PendingByDigest(ctx context.Context, d mfa.Digest, at time.Time) (mfa.Pending, error) {
	p, err := c.GateStore.PendingByDigest(ctx, d, at)
	if err != nil {
		return p, fmt.Errorf("read the row: %w", err)
	}

	c.change(&p)

	return p, nil
}

// TestChangedRowGetsNoSession checks the match of the row and the sealed
// cookie alone: the factor is good, and the check refuses before the attempt
// counts.
func TestChangedRowGetsNoSession(t *testing.T) {
	t.Parallel()

	g := newGateFixture(t)
	stored := g.cfg.Store

	for name, change := range map[string]func(*mfa.Pending){
		"another person": func(p *mfa.Pending) { p.PersonID = bob },
		"no person":      func(p *mfa.Pending) { p.PersonID = "" },
		"enrolls only":   func(p *mfa.Pending) { p.EnrollsOnly = true },
	} {
		g.cfg.Store = changedRow{GateStore: stored, change: change}
		g.rebuild(t)
		g.wantRefused(t, name, g.pending(t), mfasvc.SecondFactorTOTP, g.code())

		if n := len(g.entries(t, mfasvc.ActionSecondFactorCounted)); n != 0 {
			t.Errorf("%s: %d counted attempts, want a refusal before the count", name, n)
		}
	}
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

func TestSecondFactorCountsBeforeCompare(t *testing.T) {
	t.Parallel()

	t.Run("one pending sign-in", func(t *testing.T) {
		t.Parallel()

		g := newGateFixture(t)
		cookie := g.pending(t)
		g.parallelWrong(t, 20, []string{cookie})

		if n := g.codes.n.Load(); n > mfa.PendingMaxFailures {
			t.Errorf("%d compares, want at most %d", n, mfa.PendingMaxFailures)
		}

		g.wantRefused(t, "void", cookie, mfasvc.SecondFactorRecoveryCode, "recovery-0")
	})

	t.Run("many pending sign-ins", func(t *testing.T) {
		t.Parallel()

		g := newGateFixture(t)

		cookies := make([]string, 10)
		for i := range cookies {
			cookies[i] = g.pending(t)
		}

		g.parallelWrong(t, 20, cookies)

		if n := g.codes.n.Load(); n > stepup.TOTPSignInMaxFailures {
			t.Errorf("%d compares, want at most %d", n, stepup.TOTPSignInMaxFailures)
		}

		g.wantRefused(t, "locked", g.pending(t), mfasvc.SecondFactorTOTP, g.code())

		g.clock.add(stepup.TOTPLockDuration + time.Second)

		if _, err := g.answer(t, g.pending(t), mfasvc.SecondFactorTOTP, g.code()); err != nil {
			t.Errorf("a valid code after the lock: %v, want a session", err)
		}
	})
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

	options, err := g.gate.PasskeyOptions(t.Context(), g.entryBase(), first)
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

	if options, err = g.gate.PasskeyOptions(t.Context(), g.entryBase(), first); err != nil {
		t.Fatalf("options again: %v", err)
	}

	response = g.assert(t, cred, options)

	got, err := finish(first)
	if err != nil || got.Session.PrincipalID != alice {
		t.Fatalf("passkey = %+v, %v", got.Session, err)
	}
}
