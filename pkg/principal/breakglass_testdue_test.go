package principal_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/principal"
)

// The errors of the fake reads.
var (
	errSignInReadFails  = errors.New("the read fails")
	errSettingReadFails = errors.New("the settings store fails")
)

// testDueStart is the creation time of each account of the test-state rows.
func testDueStart() time.Time { return time.Date(2026, time.October, 1, 12, 0, 0, 0, time.UTC) }

// signInReaderStore is a principal store that answers the break-glass
// sign-ins from last, or fails with err.
type signInReaderStore struct {
	principal.Store

	last map[string]time.Time
	err  error
}

func (s signInReaderStore) LastBreakGlassSignIns(context.Context) (map[string]time.Time, error) {
	return s.last, s.err
}

// noSignInReaderStore is a principal store without the sign-in read.
type noSignInReaderStore struct {
	principal.Store
}

// testDueService returns a service over st.
func testDueService(t *testing.T, st principal.Store) *principal.Service {
	t.Helper()

	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil, Store: st, Guard: principal.AdminOnlyGuard{}, Namespaces: nil,
		Tokens: nil, GroupReach: nil, Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return svc
}

// testDueAccount returns a break-glass person of the installation.
func testDueAccount(id string) principal.Principal {
	return principal.Principal{
		CreatedAt: testDueStart(), UpdatedAt: testDueStart(), DisabledAt: time.Time{}, ID: id,
		Subject: "break-glass:" + id, DisplayName: id, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: true,
	}
}

// TestBreakGlassTestDue checks the due flag at 29, 30 and 31 days after the
// last test, and after the creation of an account that never signed in.
func TestBreakGlassTestDue(t *testing.T) {
	t.Parallel()

	day := 24 * time.Hour
	signedIn := testDueStart().Add(10 * day)

	for _, tc := range []struct {
		name    string
		last    time.Time
		now     time.Time
		wantDue bool
		wantAt  time.Time
	}{
		{"29 days after the sign-in", signedIn, signedIn.Add(29 * day), false, signedIn.Add(30 * day)},
		{"30 days after the sign-in", signedIn, signedIn.Add(30 * day), true, signedIn.Add(30 * day)},
		{"31 days after the sign-in", signedIn, signedIn.Add(31 * day), true, signedIn.Add(30 * day)},
		{
			"never signed in, 29 days after the creation",
			time.Time{},
			testDueStart().Add(29 * day), false,
			testDueStart().Add(30 * day),
		},
		{
			"never signed in, 31 days after the creation",
			time.Time{},
			testDueStart().Add(31 * day), true,
			testDueStart().Add(30 * day),
		},
		// A sign-in time before the creation cannot move the due time back.
		{
			"a sign-in before the creation", testDueStart().Add(-day), testDueStart().Add(29 * day), false,
			testDueStart().Add(30 * day),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			at, due, err := principal.BreakGlassTestDue(testDueStart(), tc.last, tc.now,
				principal.DefaultBreakGlassTestPeriod)
			if err != nil || due != tc.wantDue || !at.Equal(tc.wantAt) {
				t.Fatalf("due = %t at %s, %v; want due %t at %s", due, at, err, tc.wantDue, tc.wantAt)
			}
		})
	}
}

// TestBreakGlassTestDueHostile sends a period outside the bounds straight to
// BreakGlassTestDue. A period of zero would mark no account as due.
func TestBreakGlassTestDueHostile(t *testing.T) {
	t.Parallel()

	for _, period := range []time.Duration{
		0, -principal.DefaultBreakGlassTestPeriod, time.Hour, principal.MaxBreakGlassTestPeriod + time.Second,
	} {
		_, due, err := principal.BreakGlassTestDue(testDueStart(), time.Time{}, testDueStart(), period)
		if !errors.Is(err, principal.ErrInvalid) || due {
			t.Errorf("period %s: due = %t, err = %v; want ErrInvalid", period, due, err)
		}
	}
}

// TestLastBreakGlassTests checks that the read keeps the time of each listed
// account and drops every other key that the store answers.
func TestLastBreakGlassTests(t *testing.T) {
	t.Parallel()

	signedIn := testDueStart().Add(time.Hour)
	svc := testDueService(t, signInReaderStore{Store: openStore(t), last: map[string]time.Time{
		"prn-a": signedIn, "prn-not-listed": signedIn,
	}, err: nil})

	got, err := svc.LastBreakGlassTests(t.Context(),
		[]principal.Principal{testDueAccount("prn-a"), testDueAccount("prn-b")})
	if err != nil || len(got) != 1 || !got["prn-a"].Equal(signedIn) {
		t.Fatalf("last tests = %v, %v; want only prn-a at %s", got, err, signedIn)
	}
}

// TestLastBreakGlassTestsHostile is the table of the service layer: each row
// sends one hostile input straight to LastBreakGlassTests and expects a
// refusal with no times.
func TestLastBreakGlassTestsHostile(t *testing.T) {
	t.Parallel()

	other := testDueAccount("prn-person")
	other.BreakGlass = false
	service := testDueAccount("prn-service")
	service.Kind = principal.KindService
	inNamespace := testDueAccount("prn-team")
	inNamespace.Namespace = "team-a"

	ok := func(t *testing.T) principal.Store {
		t.Helper()

		return signInReaderStore{Store: openStore(t), last: map[string]time.Time{
			"prn-person": testDueStart(), "prn-service": testDueStart(), "prn-team": testDueStart(),
		}, err: nil}
	}

	for _, tc := range []struct {
		name     string
		store    func(t *testing.T) principal.Store
		accounts []principal.Principal
		want     error
	}{
		{"a person that is not a break-glass account", ok, []principal.Principal{other}, principal.ErrNotBreakGlass},
		{"a break-glass flag on a service", ok, []principal.Principal{service}, principal.ErrNotBreakGlass},
		{"an account of a namespace", ok, []principal.Principal{inNamespace}, principal.ErrNotBreakGlass},
		{"a store without the read", func(t *testing.T) principal.Store {
			t.Helper()

			return noSignInReaderStore{Store: openStore(t)}
		}, []principal.Principal{testDueAccount("prn-a")}, principal.ErrBreakGlassUnavailable},
		{"a read that fails", func(t *testing.T) principal.Store {
			t.Helper()

			return signInReaderStore{Store: openStore(t), last: nil, err: errSignInReadFails}
		}, []principal.Principal{testDueAccount("prn-a")}, errSignInReadFails},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := testDueService(t, tc.store(t)).LastBreakGlassTests(t.Context(), tc.accounts)
			if !errors.Is(err, tc.want) || got != nil {
				t.Fatalf("last tests = %v, err = %v; want none and %v", got, err, tc.want)
			}
		})
	}
}

// TestBreakGlassTestPeriodNow checks that the read of the period fails
// closed: a reader that fails, or a value outside the bounds, gives
// ErrBreakGlassUnavailable and no period, never the default.
func TestBreakGlassTestPeriodNow(t *testing.T) {
	t.Parallel()

	week := 7 * 24 * time.Hour

	for _, tc := range []struct {
		name    string
		read    func(context.Context) (time.Duration, error)
		want    time.Duration
		wantErr bool
	}{
		{"no reader", nil, principal.DefaultBreakGlassTestPeriod, false},
		{"a valid value", func(context.Context) (time.Duration, error) { return week, nil }, week, false},
		{"a reader that fails", func(context.Context) (time.Duration, error) {
			return week, errSettingReadFails
		}, 0, true},
		{"a value above the bound", func(context.Context) (time.Duration, error) {
			return principal.MaxBreakGlassTestPeriod + time.Hour, nil
		}, 0, true},
		{"a value below the bound", func(context.Context) (time.Duration, error) {
			return time.Minute, nil
		}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc := testDueService(t, openStore(t)).WithBreakGlassTestPeriod(tc.read)

			got, err := svc.BreakGlassTestPeriodNow(t.Context())
			if got != tc.want || (err != nil) != tc.wantErr ||
				(tc.wantErr && !errors.Is(err, principal.ErrBreakGlassUnavailable)) {
				t.Fatalf("period = %s, %v; want %s, error %t", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// TestParseBreakGlassTestPeriod checks the bounds of the setting.
func TestParseBreakGlassTestPeriod(t *testing.T) {
	t.Parallel()

	for value, ok := range map[string]bool{
		"720h": true, "24h": true, "1080h": true, "23h59m59s": false, "1080h0m1s": false,
		"720h0m0.5s": false, "": false, "30d": false, "-720h": false,
	} {
		_, err := principal.ParseBreakGlassTestPeriod(value)
		if (err == nil) != ok || (err != nil && !errors.Is(err, principal.ErrInvalid)) {
			t.Errorf("parse %q: err = %v, want accepted %t", value, err, ok)
		}
	}
}
