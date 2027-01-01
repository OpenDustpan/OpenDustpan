package mfasvc_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// issuer is the administrator of the enrollment code tests.
const issuer = "prn-issuer"

// enrollmentCodesOf returns the service over the store of f, with the grants
// of the store.
func enrollmentCodesOf(
	t *testing.T, f *fixture, change func(cfg *mfasvc.EnrollmentCodesConfig),
) *mfasvc.EnrollmentCodes {
	t.Helper()

	authz, _ := accessPortsOf(t, f)
	cfg := mfasvc.EnrollmentCodesConfig{
		Store:       f.store,
		Audit:       f.store,
		Locks:       f.store,
		Now:         f.clock.now,
		Log:         nil,
		Authorizer:  authz,
		Reach:       reachOf(f),
		FreshWindow: testFreshWindow,
		Life:        lifeOf(mfa.DefaultEnrollmentCodeLife, nil),
	}

	if change != nil {
		change(&cfg)
	}

	svc, err := mfasvc.NewEnrollmentCodes(cfg)
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return svc
}

// lifeOf returns a source of the life of a code.
func lifeOf(d time.Duration, err error) func(context.Context) (time.Duration, error) {
	return func(context.Context) (time.Duration, error) { return d, err }
}

// issuerOf stores the issuer with the role on the installation, and returns
// the issuer after a fresh step.
func issuerOf(t *testing.T, f *fixture, role string) *mfasvc.Actor {
	t.Helper()

	seedCaller(t, f, issuer, "issuer")

	if role != "" {
		grantInstallationTo(t, f, issuer, role, "grt-issuer")
	}

	a := reachCaller(f, issuer, "issuer")
	a.Fresh = true

	return a
}

// issueFor returns the request for a code of the person id.
func issueFor(id string) mfasvc.IssueInput {
	return mfasvc.IssueInput{PersonID: id, Reason: "new laptop"}
}

// person returns the person id in a session with no fresh step.
func person(id string) *mfasvc.Actor {
	a := actor(id, "ses-"+id)
	a.Fresh = false

	return &a
}

// mustIssue issues a code for alice.
func mustIssue(t *testing.T, svc *mfasvc.EnrollmentCodes, a *mfasvc.Actor) mfasvc.IssuedCode {
	t.Helper()

	c, err := svc.Issue(t.Context(), a, issueFor(alice))
	if err != nil {
		t.Fatalf("issue: %v", err)
	}

	return c
}

// TestEnrollmentCodeWorksOnce covers the life of a code: the administrator
// issues it, the person uses it once, and each step writes its entry. No entry
// holds the code.
func TestEnrollmentCodeWorksOnce(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc := enrollmentCodesOf(t, f, nil)
	a := issuerOf(t, f, access.RoleSiteAdministrator)

	c := mustIssue(t, svc, a)
	if got := c.ExpiresAt.Sub(c.CreatedAt); got != mfa.DefaultEnrollmentCodeLife {
		t.Errorf("life = %s, want %s", got, mfa.DefaultEnrollmentCodeLife)
	}

	open, err := svc.Status(t.Context(), a, alice)
	if err != nil || open.ID != c.ID {
		t.Fatalf("status = %q, %v, want %q", open.ID, err, c.ID)
	}

	// A person types the code in lower case and with no group signs.
	typed := " " + strings.ToLower(strings.ReplaceAll(c.Text, "-", "")) + " "
	if err = svc.Use(t.Context(), person(alice), typed); err != nil {
		t.Fatalf("use: %v", err)
	}

	if err = svc.Use(t.Context(), person(alice), c.Text); !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
		t.Fatalf("second use = %v, want ErrSecondFactorFailed", err)
	}

	checkEnrollmentCodeEntries(t, f, c)
}

// checkEnrollmentCodeEntries checks the entries of the issue and the use of c.
func checkEnrollmentCodeEntries(t *testing.T, f *fixture, c mfasvc.IssuedCode) {
	t.Helper()

	issued := f.entries(t, mfasvc.ActionEnrollmentCodeIssued)
	if len(issued) != 1 || issued[0].Reason != "new laptop" || issued[0].Object != principal.Ref(alice) {
		t.Errorf("issued entries = %+v, want one for alice with the reason", issued)
	}

	if used := f.entries(t, mfasvc.ActionEnrollmentCodeUsed); len(used) != 1 {
		t.Errorf("used entries = %d, want 1", len(used))
	}

	refused := f.entries(t, mfasvc.ActionEnrollmentCodeRefused)
	if len(refused) != 1 || refused[0].Outcome != audit.OutcomeDenied {
		t.Errorf("refused entries = %+v, want one denial", refused)
	}

	entries := slices.Concat(issued, refused)
	for i := range entries {
		for _, ch := range entries[i].Changes {
			if strings.Contains(ch.New, c.Text) || strings.Contains(ch.New, strings.ReplaceAll(c.Text, "-", "")) {
				t.Errorf("the entry %s holds the code", entries[i].Action)
			}
		}
	}
}

// TestEnrollmentCodeTakesTheLongestReason proves that the limit of a reason is the
// limit of an audit entry, counted in characters.
func TestEnrollmentCodeTakesTheLongestReason(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc := enrollmentCodesOf(t, f, nil)
	in := mfasvc.IssueInput{PersonID: alice, Reason: strings.Repeat("é", audit.MaxReasonLen)}

	c, err := svc.Issue(t.Context(), issuerOf(t, f, access.RoleSiteAdministrator), in)
	if err != nil || c.Reason != in.Reason {
		t.Fatalf("issue with %d characters: %v", audit.MaxReasonLen, err)
	}
}

// downCodes is a store whose use of a code does not answer.
type downCodes struct{ mfa.EnrollmentCodeStore }

func (downCodes) UseEnrollmentCode(
	context.Context, string, mfa.Digest, time.Time, *mfa.EnrollmentEntries,
) error {
	return errLocksDown
}

// TestEnrollmentCodeWithNoStoreFails proves that a code that cannot be checked
// is refused.
func TestEnrollmentCodeWithNoStoreFails(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	c := mustIssue(t, enrollmentCodesOf(t, f, nil), issuerOf(t, f, access.RoleSiteAdministrator))
	svc := enrollmentCodesOf(t, f, func(cfg *mfasvc.EnrollmentCodesConfig) {
		cfg.Store = downCodes{EnrollmentCodeStore: f.store}
	})

	if err := svc.Use(t.Context(), person(alice), c.Text); !errors.Is(err, mfa.ErrUnavailable) {
		t.Fatalf("use = %v, want ErrUnavailable", err)
	}

	wantOneEnrollmentRefusal(t, f, audit.OutcomeFailure, "the enrollment code cannot be checked")
}

// TestEnrollmentCodeRevokeRefusesAHostileID proves that the service checks the
// ID of a code before the store reads it.
func TestEnrollmentCodeRevokeRefusesAHostileID(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc := enrollmentCodesOf(t, f, nil)

	err := svc.Revoke(t.Context(), issuerOf(t, f, access.RoleSiteAdministrator), alice, "enc-a\r\nx: y")
	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("revoke = %v, want ErrNotFound", err)
	}

	wantOneEnrollmentRefusal(t, f, audit.OutcomeDenied, "ID not valid")
}

// TestEnrollmentCodeNewEndsOld proves that a person has at most one open code.
func TestEnrollmentCodeNewEndsOld(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc := enrollmentCodesOf(t, f, nil)
	a := issuerOf(t, f, access.RoleSiteAdministrator)

	old := mustIssue(t, svc, a)
	fresh := mustIssue(t, svc, a)

	if err := svc.Use(t.Context(), person(alice), old.Text); !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
		t.Errorf("use of the old code = %v, want ErrSecondFactorFailed", err)
	}

	if err := svc.Use(t.Context(), person(alice), fresh.Text); err != nil {
		t.Errorf("use of the new code: %v", err)
	}

	if got := f.entries(t, mfasvc.ActionEnrollmentCodeRevoked); len(got) != 1 {
		t.Errorf("revoked entries = %d, want 1", len(got))
	}
}

// issueRefusal is one refused request for a code. Each row removes one thing
// that the issue needs, so only the guard of the row can refuse it.
type issueRefusal struct {
	want   error
	change func(a *mfasvc.Actor, in *mfasvc.IssueInput)
	name   string
	role   string
	cause  string
}

func issueRefusals() []issueRefusal {
	const admin = access.RoleSiteAdministrator

	return []issueRefusal{
		{
			name: "no action", role: "", want: identity.ErrDenied, cause: "",
			change: func(*mfasvc.Actor, *mfasvc.IssueInput) {},
		},
		{
			name: "no caller principal", role: admin, want: mfa.ErrWrongPerson, cause: "no caller",
			change: func(a *mfasvc.Actor, _ *mfasvc.IssueInput) { a.PrincipalID = "" },
		},
		{
			name: "no fresh step", role: admin, want: identity.ErrDenied, cause: "no fresh step",
			change: func(a *mfasvc.Actor, _ *mfasvc.IssueInput) { a.Fresh = false },
		},
		{
			name: "own account", role: admin, want: identity.ErrDenied,
			cause:  "the caller asked for a code for their own account",
			change: func(_ *mfasvc.Actor, in *mfasvc.IssueInput) { in.PersonID = issuer },
		},
		{
			name: "hostile person ID", role: admin, want: mfa.ErrNotFound, cause: "ID not valid",
			change: func(_ *mfasvc.Actor, in *mfasvc.IssueInput) { in.PersonID = "prn-a\r\nx: y" },
		},
		{
			name: "no reason", role: admin, want: mfa.ErrInvalid, cause: "the request is not valid",
			change: func(_ *mfasvc.Actor, in *mfasvc.IssueInput) { in.Reason = " " },
		},
		{
			name:   "reason longer than an audit entry takes",
			role:   admin,
			want:   mfa.ErrInvalid,
			cause:  "the request is not valid",
			change: func(_ *mfasvc.Actor, in *mfasvc.IssueInput) { in.Reason = strings.Repeat("é", audit.MaxReasonLen+1) },
		},
		{
			name:   "break-glass account",
			role:   admin,
			want:   mfa.ErrInvalid,
			cause:  "the person is a break-glass account",
			change: func(_ *mfasvc.Actor, in *mfasvc.IssueInput) { in.PersonID = glass },
		},
		{
			name: "demo person", role: admin, want: mfa.ErrInvalid, cause: "the person is the demo person",
			change: func(_ *mfasvc.Actor, in *mfasvc.IssueInput) { in.PersonID = "prn-demo" },
		},
		{
			name: "disabled person", role: admin, want: mfa.ErrInvalid, cause: "the person is disabled",
			change: func(_ *mfasvc.Actor, in *mfasvc.IssueInput) { in.PersonID = "prn-off" },
		},
		{
			name: "reason with a line end", role: admin, want: mfa.ErrInvalid, cause: "the request is not valid",
			change: func(_ *mfasvc.Actor, in *mfasvc.IssueInput) { in.Reason = "a\nb" },
		},
	}
}

// TestEnrollmentCodeIssueRefusals proves that each guard refuses alone, stores
// no code and writes one denial.
func TestEnrollmentCodeIssueRefusals(t *testing.T) {
	t.Parallel()

	for _, tc := range issueRefusals() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newBreakGlassFixture(t)
			seedCaller(t, f, "prn-off", "off")
			seedCaller(t, f, "prn-demo", principal.DemoSubject)

			if err := f.store.DisablePrincipal(t.Context(), "prn-off", base(f.clock.now(), "off")); err != nil {
				t.Fatalf("disable: %v", err)
			}

			svc := enrollmentCodesOf(t, f, nil)
			a := issuerOf(t, f, tc.role)
			in := issueFor(alice)
			tc.change(a, &in)

			c, err := svc.Issue(t.Context(), a, in)
			if !errors.Is(err, tc.want) || c.Text != "" {
				t.Fatalf("issue = %v (code %t), want %v and no code", err, c.Text != "", tc.want)
			}

			wantOneEnrollmentRefusal(t, f, audit.OutcomeDenied, tc.cause)

			for _, id := range []string{alice, issuer, glass, "prn-off", "prn-demo"} {
				if _, err = f.store.EnrollmentCodeOf(t.Context(), id); !errors.Is(err, mfa.ErrNotFound) {
					t.Errorf("code of %s = %v, want ErrNotFound", id, err)
				}
			}
		})
	}
}

// TestEnrollmentCodeLifeOutsideTheBoundsFails proves that a life that the
// settings resource must refuse gives no code, also when it reaches the
// service.
func TestEnrollmentCodeLifeOutsideTheBoundsFails(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		readErr error
		want    error
		life    time.Duration
	}{
		"zero":        {life: 0, readErr: nil, want: mfa.ErrInvalid},
		"negative":    {life: -time.Hour, readErr: nil, want: mfa.ErrInvalid},
		"too short":   {life: mfa.MinEnrollmentCodeLife - time.Second, readErr: nil, want: mfa.ErrInvalid},
		"too long":    {life: mfa.MaxEnrollmentCodeLife + time.Second, readErr: nil, want: mfa.ErrInvalid},
		"read failed": {life: mfa.DefaultEnrollmentCodeLife, readErr: errLocksDown, want: mfa.ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			svc := enrollmentCodesOf(t, f, func(cfg *mfasvc.EnrollmentCodesConfig) {
				cfg.Life = lifeOf(tc.life, tc.readErr)
			})

			_, err := svc.Issue(t.Context(), issuerOf(t, f, access.RoleSiteAdministrator), issueFor(alice))
			if !errors.Is(err, tc.want) {
				t.Fatalf("issue = %v, want %v", err, tc.want)
			}

			outcome := audit.OutcomeDenied
			if tc.readErr != nil {
				outcome = audit.OutcomeFailure
			}

			wantOneEnrollmentRefusal(t, f, outcome, "")
		})
	}
}

// wantOneEnrollmentRefusal checks the one refusal entry. A store that cannot
// answer gives the outcome failure, and each other refusal is a denial. An empty cause is not
// compared.
func wantOneEnrollmentRefusal(t *testing.T, f *fixture, outcome audit.Outcome, cause string) {
	t.Helper()

	got := f.entries(t, mfasvc.ActionEnrollmentCodeRefused)
	if len(got) != 1 || got[0].Outcome != outcome {
		t.Fatalf("refused entries = %+v, want one with the outcome %s", got, outcome)
	}

	if cause != "" && (len(got[0].Changes) == 0 || got[0].Changes[0].New != cause) {
		t.Errorf("changes = %+v, want the cause %q", got[0].Changes, cause)
	}
}

// TestEnrollmentCodeNeedsTheReachOfThePerson proves that an administrator
// cannot issue a code for a person who holds more than the administrator, and
// that a service with no reach port refuses.
func TestEnrollmentCodeNeedsTheReachOfThePerson(t *testing.T) {
	t.Parallel()

	t.Run("person with more", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)
		// The authorizer passes, so only the reach check can refuse.
		svc := enrollmentCodesOf(
			t,
			f,
			func(cfg *mfasvc.EnrollmentCodesConfig) { cfg.Authorizer = allowAll{Authorizer: nil} },
		)
		a := issuerOf(t, f, "")
		grantInstallationTo(t, f, alice, access.RoleSiteAdministrator, "grt-alice")

		if _, err := svc.Issue(t.Context(), a, issueFor(alice)); !errors.Is(err, mfa.ErrOutsideReach) {
			t.Fatalf("issue = %v, want ErrOutsideReach", err)
		}

		wantOneEnrollmentRefusal(t, f, audit.OutcomeDenied, "")
	})

	t.Run("no reach port", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)
		svc := enrollmentCodesOf(t, f, func(cfg *mfasvc.EnrollmentCodesConfig) { cfg.Reach = nil })
		a := issuerOf(t, f, access.RoleSiteAdministrator)

		if _, err := svc.Issue(t.Context(), a, issueFor(alice)); err == nil {
			t.Fatal("issue with no reach port succeeded")
		}

		wantOneEnrollmentRefusal(t, f, audit.OutcomeDenied, "")
	})
}

// allowAll is an authorizer that allows each action.
type allowAll struct{ identity.Authorizer }

func (allowAll) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

// TestEnrollmentCodeNeedsAPerson proves that a machine gets no code.
func TestEnrollmentCodeNeedsAPerson(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc := enrollmentCodesOf(t, f, nil)
	a := issuerOf(t, f, access.RoleSiteAdministrator)

	if _, err := svc.Issue(t.Context(), a, issueFor("prn-nobody")); err == nil {
		t.Fatal("issue for an unknown person succeeded")
	}

	wantOneEnrollmentRefusal(t, f, audit.OutcomeDenied, "")
}

// TestEnrollmentCodeRevokeAndStatusNeedTheAction proves that a caller with no
// grant cannot see or end the code of a person, and that a revoke needs no
// fresh step.
func TestEnrollmentCodeRevokeAndStatusNeedTheAction(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc := enrollmentCodesOf(t, f, nil)
	a := issuerOf(t, f, access.RoleSiteAdministrator)
	c := mustIssue(t, svc, a)
	stranger := reachCaller(f, bob, bob)

	if _, err := svc.Status(t.Context(), stranger, alice); !errors.Is(err, identity.ErrDenied) {
		t.Errorf("status = %v, want ErrDenied", err)
	}

	if err := svc.Revoke(t.Context(), stranger, alice, c.ID); !errors.Is(err, identity.ErrDenied) {
		t.Errorf("revoke = %v, want ErrDenied", err)
	}

	if err := svc.Revoke(t.Context(), a, bob, c.ID); !errors.Is(err, mfa.ErrNotFound) {
		t.Errorf("revoke under another person = %v, want ErrNotFound", err)
	}

	if got := f.entries(t, mfasvc.ActionEnrollmentCodeRefused); len(got) != 3 {
		t.Errorf("refused entries = %d, want 3", len(got))
	}

	a.Fresh = false
	if err := svc.Revoke(t.Context(), a, alice, c.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	if err := svc.Use(t.Context(), person(alice), c.Text); !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
		t.Errorf("use of a revoked code = %v, want ErrSecondFactorFailed", err)
	}
}

// TestEnrollmentCodeOfAnotherPersonFails proves that a code works only for the
// person it names.
func TestEnrollmentCodeOfAnotherPersonFails(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc := enrollmentCodesOf(t, f, nil)
	c := mustIssue(t, svc, issuerOf(t, f, access.RoleSiteAdministrator))

	if err := svc.Use(t.Context(), person(bob), c.Text); !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
		t.Fatalf("use by bob = %v, want ErrSecondFactorFailed", err)
	}

	if err := svc.Use(t.Context(), person(alice), c.Text); err != nil {
		t.Fatalf("use by alice: %v", err)
	}
}

// TestEnrollmentCodeEnds proves that a code does not work after its life, and
// that the prune writes the entry of its end.
func TestEnrollmentCodeEnds(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc := enrollmentCodesOf(t, f, nil)
	a := issuerOf(t, f, access.RoleSiteAdministrator)
	c := mustIssue(t, svc, a)

	f.clock.add(mfa.DefaultEnrollmentCodeLife)

	if err := svc.Use(t.Context(), person(alice), c.Text); !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
		t.Errorf("use = %v, want ErrSecondFactorFailed", err)
	}

	if _, err := svc.Status(t.Context(), a, alice); !errors.Is(err, mfa.ErrNotFound) {
		t.Errorf("status = %v, want ErrNotFound", err)
	}

	for _, want := range []int64{1, 0} {
		if n, err := svc.Prune(t.Context()); err != nil || n != want {
			t.Errorf("prune = %d, %v, want %d", n, err, want)
		}
	}

	if got := f.entries(t, mfasvc.ActionEnrollmentCodeExpired); len(got) != 1 {
		t.Errorf("expired entries = %d, want 1", len(got))
	}
}

// TestEnrollmentCodeGuessesLockTheFactors proves that wrong codes count in the
// factor lock of the person, and that a lock refuses the right code and does
// not spend it.
func TestEnrollmentCodeGuessesLockTheFactors(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc := enrollmentCodesOf(t, f, nil)
	c := mustIssue(t, svc, issuerOf(t, f, access.RoleSiteAdministrator))
	wrong := []string{"", "x", strings.Repeat("A", 1<<16), strings.Repeat("A", 26), c.Text + "\x00"}

	for i := range authgate.DefaultFactorLimit {
		err := svc.Use(t.Context(), person(alice), wrong[i%len(wrong)])
		if !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
			t.Fatalf("guess %d = %v, want ErrSecondFactorFailed", i, err)
		}
	}

	if err := svc.Use(t.Context(), person(alice), c.Text); !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
		t.Fatalf("right code under the lock = %v, want ErrSecondFactorFailed", err)
	}

	if got := f.entries(t, mfasvc.ActionEnrollmentCodeRefused); len(got) != authgate.DefaultFactorLimit+1 {
		t.Errorf("refused entries = %d, want %d", len(got), authgate.DefaultFactorLimit+1)
	}

	if _, err := f.store.EnrollmentCodeOf(t.Context(), alice); err != nil {
		t.Errorf("the lock spent the code: %v", err)
	}
}

// TestEnrollmentCodeOneOfManyUsesWins proves that parallel uses of one code
// give one success.
func TestEnrollmentCodeOneOfManyUsesWins(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	svc := enrollmentCodesOf(t, f, nil)
	c := mustIssue(t, svc, issuerOf(t, f, access.RoleSiteAdministrator))

	var (
		wins atomic.Int32
		wg   sync.WaitGroup
	)

	for range 5 {
		wg.Go(func() {
			if svc.Use(t.Context(), person(alice), c.Text) == nil {
				wins.Add(1)
			}
		})
	}

	wg.Wait()

	if wins.Load() != 1 {
		t.Errorf("successes = %d, want 1", wins.Load())
	}
}

// errLocksDown is the error of a lock store that does not answer.
var errLocksDown = errors.New("the lock store is down")

// downLocks is a lock store that does not answer.
type downLocks struct{ mfasvc.FactorLocks }

func (downLocks) AddNameFailure(context.Context, authgate.NameFailure) (authgate.NameLock, error) {
	return authgate.NameLock{LockedUntil: time.Time{}, Sub: "", Failures: 0, Level: 0}, errLocksDown
}

// TestEnrollmentCodeWithNoLockStoreFails proves that an attempt that cannot be
// counted does not reach the code.
func TestEnrollmentCodeWithNoLockStoreFails(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	c := mustIssue(t, enrollmentCodesOf(t, f, nil), issuerOf(t, f, access.RoleSiteAdministrator))
	svc := enrollmentCodesOf(t, f, func(cfg *mfasvc.EnrollmentCodesConfig) {
		cfg.Locks = downLocks{FactorLocks: f.store}
	})

	if err := svc.Use(t.Context(), person(alice), c.Text); !errors.Is(err, mfa.ErrUnavailable) {
		t.Fatalf("use = %v, want ErrUnavailable", err)
	}

	wantOneEnrollmentRefusal(t, f, audit.OutcomeFailure, "the factor lock cannot be written")

	if _, err := f.store.EnrollmentCodeOf(t.Context(), alice); err != nil {
		t.Errorf("the refused attempt spent the code: %v", err)
	}
}
