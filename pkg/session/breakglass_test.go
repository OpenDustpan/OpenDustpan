package session_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

const breakGlassID = "prn-glass"

// errSettingsDown is the error of a reader of the settings that does not
// answer.
var errSettingsDown = errors.New("settings do not answer")

// addBreakGlass stores a break-glass account in the store of f.
func (f sessionsFixture) addBreakGlass(t *testing.T) {
	t.Helper()

	at := f.clock.Now().Add(-time.Hour)
	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: breakGlassID, Subject: "break-glass:ana",
		DisplayName: "Ana", Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "",
		GroupCount: 0, BreakGlass: true,
	}

	e := signInEntry()
	e.At, e.Namespace, e.Kind, e.Outcome, e.Object = at, audit.ServerScope, audit.KindChange,
		audit.OutcomeSuccess, principal.Ref(breakGlassID)

	if err := f.store.CreatePrincipal(t.Context(), p, e); err != nil {
		t.Fatalf("create the break-glass account: %v", err)
	}
}

// startFor starts a session of the person id and returns its secret.
func (f sessionsFixture) startFor(t *testing.T, id string) session.Secret {
	t.Helper()

	in := startInput(f.clock.Now())
	in.PrincipalID = id

	if id == breakGlassID {
		in.Reason = signInReason
	}

	_, secret, err := f.svc.Start(t.Context(), signInEntry(), in)
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	return secret
}

// useEvery keeps the session of secret in use every 10 minutes for the time
// d, so that the idle limit never ends it, and fails the test if it ends
// before. It returns the error of the last check.
func (f sessionsFixture) useEvery(t *testing.T, secret session.Secret, d time.Duration) error {
	t.Helper()

	var err error

	for elapsed := time.Duration(0); elapsed < d; elapsed += 10 * time.Minute {
		f.clock.Add(min(10*time.Minute, d-elapsed))

		if _, err = f.svc.Authenticate(t.Context(), secret, requestEntry()); err != nil {
			return err
		}
	}

	return err
}

// TestBreakGlassSessionEndsAtTheLimit checks that a session of a break-glass
// account ends at the limit, 1 hour by default, even while the account uses
// it, and that a session of another person keeps the policy limits.
func TestBreakGlassSessionEndsAtTheLimit(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)
	f.addBreakGlass(t)

	glass, normal := f.startFor(t, breakGlassID), f.startFor(t, personID)

	// Both sessions are in use every 10 minutes, so the idle limit ends neither.
	for range 5 {
		f.clock.Add(10 * time.Minute)

		for name, secret := range map[string]session.Secret{"break-glass": glass, "normal": normal} {
			if _, err := f.svc.Authenticate(t.Context(), secret, requestEntry()); err != nil {
				t.Fatalf("%s session at %v: %v", name, f.clock.Now(), err)
			}
		}
	}

	f.clock.Add(9 * time.Minute)

	if _, err := f.svc.Authenticate(t.Context(), glass, requestEntry()); err != nil {
		t.Fatalf("break-glass session at 59 minutes: %v", err)
	}

	f.clock.Add(2 * time.Minute)

	if _, err := f.svc.Authenticate(t.Context(), glass, requestEntry()); !errors.Is(err, session.ErrUnauthenticated) {
		t.Fatalf("break-glass session at 61 minutes: err = %v, want ErrUnauthenticated", err)
	}

	// The session of a normal person is not changed: its policy limit is 12 hours.
	if _, err := f.svc.Authenticate(t.Context(), normal, requestEntry()); err != nil {
		t.Fatalf("normal session at 61 minutes: %v", err)
	}
}

// failedReads counts the calls of a session.BreakGlassLimitFailed and keeps
// the last error.
type failedReads struct {
	mu   sync.Mutex
	n    int
	last error
}

func (r *failedReads) record(_ context.Context, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.n++
	r.last = err
}

func (r *failedReads) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.n
}

func (r *failedReads) lastErr() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.last
}

// TestBreakGlassLimitSetting checks that the reader of the setting sets the
// limit.
func TestBreakGlassLimitSetting(t *testing.T) {
	t.Parallel()

	cases := []struct {
		read      session.BreakGlassLimit
		name      string
		endsAfter time.Duration
	}{
		{
			func(context.Context) (time.Duration, error) { return 30 * time.Minute, nil },
			"shorter setting",
			30 * time.Minute,
		},
		{func(context.Context) (time.Duration, error) { return 3 * time.Hour, nil }, "longer setting", 3 * time.Hour},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newSessionsFixture(t)
			f.addBreakGlass(t)

			reads := &failedReads{mu: sync.Mutex{}, n: 0, last: nil}
			if err := f.svc.SetBreakGlassLimit(tc.read, reads.record); err != nil {
				t.Fatalf("SetBreakGlassLimit() = %v", err)
			}

			secret := f.startFor(t, breakGlassID)

			if err := f.useEvery(t, secret, tc.endsAfter-time.Minute); err != nil {
				t.Fatalf("before the limit: %v", err)
			}

			f.clock.Add(2 * time.Minute)

			_, err := f.svc.Authenticate(t.Context(), secret, requestEntry())
			if !errors.Is(err, session.ErrUnauthenticated) {
				t.Fatalf("after the limit: err = %v, want ErrUnauthenticated", err)
			}

			if n := reads.count(); n != 0 {
				t.Fatalf("failed reads = %d, want 0", n)
			}
		})
	}
}

// TestBreakGlassLimitFailsClosed sends each hostile answer of the reader
// straight to the sessions service, as if the setting check and the parse had
// failed: each one refuses the break-glass session at once, never the default
// and never no limit, and gives the failure to the recorder once.
func TestBreakGlassLimitFailsClosed(t *testing.T) {
	t.Parallel()

	answer := func(d time.Duration, err error) session.BreakGlassLimit {
		return func(context.Context) (time.Duration, error) { return d, err }
	}

	cases := []struct {
		read session.BreakGlassLimit
		name string
	}{
		{answer(0, errSettingsDown), "reader fails"},
		{answer(30*time.Minute, errSettingsDown), "reader fails with a valid value"},
		{answer(0, nil), "zero"},
		{answer(-time.Hour, nil), "negative"},
		{answer(session.MinBreakGlassMaxLength-time.Second, nil), "below the bounds"},
		{answer(session.MaxBreakGlassMaxLength+time.Second, nil), "above the bounds"},
		{answer(100*time.Hour, nil), "far above the bounds"},
		{answer(time.Hour+500*time.Millisecond, nil), "not whole seconds"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkLimitFailsClosed(t, tc.read)
		})
	}
}

// checkLimitFailsClosed checks that the reader read refuses a break-glass
// session, records the failure once for each read, and leaves the session of
// another person working.
func checkLimitFailsClosed(t *testing.T, read session.BreakGlassLimit) {
	t.Helper()

	f := newSessionsFixture(t)
	f.addBreakGlass(t)

	secret := f.startFor(t, breakGlassID)
	normal := f.startFor(t, personID)

	reads := &failedReads{mu: sync.Mutex{}, n: 0, last: nil}
	if err := f.svc.SetBreakGlassLimit(read, reads.record); err != nil {
		t.Fatalf("SetBreakGlassLimit() = %v", err)
	}

	_, err := f.svc.Authenticate(t.Context(), secret, requestEntry())
	if !errors.Is(err, session.ErrUnauthenticated) || !errors.Is(err, session.ErrBreakGlassLimitUnread) {
		t.Fatalf("Authenticate() = %v, want ErrUnauthenticated and ErrBreakGlassLimitUnread", err)
	}

	if n := reads.count(); n != 1 || !errors.Is(reads.lastErr(), session.ErrBreakGlassLimitUnread) {
		t.Fatalf("failed reads = %d, %v; want 1 with ErrBreakGlassLimitUnread", n, reads.lastErr())
	}

	if _, err := f.svc.BreakGlassMaxLength(t.Context()); !errors.Is(err, session.ErrBreakGlassLimitUnread) {
		t.Fatalf("BreakGlassMaxLength() = %v, want ErrBreakGlassLimitUnread", err)
	}

	// The session of a person who is not a break-glass account does not read
	// the limit, so it keeps working and records nothing.
	if _, err := f.svc.Authenticate(t.Context(), normal, requestEntry()); err != nil {
		t.Fatalf("normal session: %v", err)
	}

	if n := reads.count(); n != 2 {
		t.Fatalf("failed reads = %d, want 2: one for each call that read the limit", n)
	}
}

// TestSetBreakGlassLimitNeedsARecorder checks that a reader without a recorder
// is refused, so that no failed read goes without a record.
func TestSetBreakGlassLimitNeedsARecorder(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)

	read := func(context.Context) (time.Duration, error) { return time.Hour, nil }
	if err := f.svc.SetBreakGlassLimit(read, nil); !errors.Is(err, session.ErrMissingDependency) {
		t.Fatalf("SetBreakGlassLimit(read, nil) = %v, want ErrMissingDependency", err)
	}

	if err := f.svc.SetBreakGlassLimit(nil, nil); err != nil {
		t.Fatalf("SetBreakGlassLimit(nil, nil) = %v, want nil: the default applies", err)
	}

	if d, err := f.svc.BreakGlassMaxLength(t.Context()); err != nil || d != session.DefaultBreakGlassMaxLength {
		t.Fatalf("BreakGlassMaxLength() = %v, %v; want the default", d, err)
	}
}

// TestParseBreakGlassMaxLength checks the bounds of the setting.
func TestParseBreakGlassMaxLength(t *testing.T) {
	t.Parallel()

	for _, ok := range []string{"1h", "5m", "12h", "90m"} {
		if _, err := session.ParseBreakGlassMaxLength(ok); err != nil {
			t.Errorf("ParseBreakGlassMaxLength(%q) = %v, want nil", ok, err)
		}
	}

	for _, bad := range []string{"", "0", "4m59s", "12h1s", "1h0m0.5s", "-1h", "forever", "3600"} {
		if _, err := session.ParseBreakGlassMaxLength(bad); !errors.Is(err, session.ErrInvalid) {
			t.Errorf("ParseBreakGlassMaxLength(%q) = %v, want ErrInvalid", bad, err)
		}
	}
}
