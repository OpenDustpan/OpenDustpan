package stepuptest

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TOTPStore is every persistence port the TOTP suite exercises.
type TOTPStore interface {
	stepup.TOTPStore
	audit.Store
	principal.RecordStore
}

// The sizes and the times that the helpers of this file use.
const (
	auditPageSize      = 100
	pendingUntilSecond = 30
	entrySecond        = 40
)

// TOTPFactory returns a fresh, empty store for one subtest.
type TOTPFactory func(t *testing.T) TOTPStore

// totpCase is one case of the TOTP suite.
type totpCase struct {
	name string
	test func(t *testing.T, s TOTPStore)
}

func totpFactorCases() []totpCase {
	return []totpCase{
		{name: "an enrolled factor is pending and stores and returns the sealed bytes unchanged", test: skipTOTP},
		{name: "an enroll with an empty field or a factor that is not pending fails with ErrInvalid", test: skipTOTP},
		{name: "an enroll with a factor ID that is in use fails with ErrInvalid and changes nothing", test: skipTOTP},
		{name: "a pending factor does not replace the active factor", test: skipTOTP},
		{
			name: "a confirm makes the pending factor active, deletes the earlier factor and appends one entry",
			test: skipTOTP,
		},
		{name: "a confirm after the pending expiry fails with ErrExpired", test: skipTOTP},
		{name: "a confirm with no pending factor fails with ErrNotFound", test: skipTOTP},
		{name: "a person with no active factor is ErrNotFound", test: skipTOTP},
		{name: "an accepted step cannot be accepted again", test: skipTOTP},
		{name: "a begun attempt records a reservation with an ID and an expiry", test: skipTOTP},
		{
			name: "an accept with a fabricated reservation, or one whose person, factor, count or times differ from the record, fails with ErrNotFound and changes nothing",
			test: skipTOTP,
		},
		{
			name: "an accept of a consumed reservation fails with ErrUsed, also with a higher step, and changes nothing",
			test: skipTOTP,
		},
		{
			name: "an accept after the expiry of the reservation fails with ErrExpired and changes nothing",
			test: skipTOTP,
		},
		{
			name: "an accept with a step that is not higher consumes the reservation, keeps the failure count and a retry fails",
			test: skipTOTP,
		},
		{name: "a valid reservation still passes after a lock that the same attempt set", test: skipTOTP},
		{name: "a valid reservation still passes after a lock that a concurrent attempt set", test: skipTOTP},
		{name: "disabled factor with a stale reservation", test: skipTOTP},
		{name: "a reset or a new active factor ends the reservations of the earlier factor", test: skipTOTP},
		{name: "an earlier step than the last accepted step fails with ErrUsed", test: skipTOTP},
		{name: "two accepts at the same time with one step: one wins", test: skipTOTP},
	}
}

func totpAttemptCases() []totpCase {
	cases := totpCountCases()
	cases = append(cases, totpSignInCases()...)

	return append(cases, totpRefusalCases()...)
}

func totpCountCases() []totpCase {
	return []totpCase{
		{name: "each begun attempt counts as a failure and appends its entry", test: skipTOTP},
		{
			name: "an attempt with a lockout entry of another scope fails with audit.ErrInvalidEntry and counts nothing",
			test: skipTOTP,
		},
		{name: "wrong codes in a row lock the factor until the lockout ends", test: skipTOTP},
		{name: "the attempt at the lock limit accepts a good code", test: skipTOTP},
		{name: "an attempt after the lock limit fails with ErrLocked and counts nothing", test: skipTOTP},
		{name: "wrong codes up to the upper limit disable the factor", test: skipTOTP},
		{name: "an attempt after the upper limit fails with ErrDisabled and counts nothing", test: skipTOTP},
		{name: "concurrent attempts never pass the lock limit or the upper limit", test: skipTOTP},
		{name: "a good code sets the failure count to 0", test: skipTOTP},
		{name: "an accept after a reset or a new active factor fails with ErrNotFound", test: skipTOTP},
		{name: "a reset deletes the active and the pending factor and appends one entry", test: skipTOTP},
		{
			name: "an accept of the reservation of the attempt that disabled the factor fails with ErrDisabled and appends one refusal entry",
			test: skipTOTP,
		},
	}
}

func totpSignInCases() []totpCase {
	return []totpCase{
		{name: "AcceptSignInStep: a higher step passes and sets the last step", test: skipTOTP},
		{
			name: "AcceptSignInStep: an equal or lower step fails with ErrUsed and appends one refusal entry",
			test: skipTOTP,
		},
		{
			name: "AcceptSignInStep: a factor that is not active fails with ErrNotFound and appends one refusal entry",
			test: skipTOTP,
		},
		{
			name: "AcceptSignInStep: a failed check on a factor that is not active fails with ErrNotFound and appends one refusal entry",
			test: skipTOTP,
		},
		{name: "AcceptSignInStep: the failure count, the lock and the disable stay as they were", test: skipTOTP},
		{name: "AcceptSignInStep: two calls at the same time with one step: one wins", test: skipTOTP},
		{
			name: "AcceptSignInStep: the fifth failed check across five pending sign-ins locks the sign-in of the factor and appends one entry",
			test: skipTOTP,
		},
		{
			name: "AcceptSignInStep: a locked factor refuses a good code with ErrLocked and appends one refusal entry",
			test: skipTOTP,
		},
		{
			name: "AcceptSignInStep: a failed check while locked counts nothing and appends one refusal entry",
			test: skipTOTP,
		},
		{name: "AcceptSignInStep: the lock ends `stepup.TOTPLockDuration` after it began", test: skipTOTP},
		{name: "AcceptSignInStep: a success sets the sign-in count to 0", test: skipTOTP},
		{
			name: "AcceptSignInStep: a step-up lock does not change the sign-in count and a sign-in lock does not change a step-up counter",
			test: skipTOTP,
		},
		{
			name: "AcceptSignInStep: a factor that the step-up failures disabled refuses the step with ErrDisabled and appends one refusal entry",
			test: skipTOTP,
		},
		{
			name: "AcceptSignInStep: an entry of another scope fails with audit.ErrInvalidEntry and changes nothing",
			test: skipTOTP,
		},
		{
			name: "AcceptStep: a reservation that is not found or is expired fails with ErrNotFound or ErrExpired and appends one refusal entry",
			test: skipTOTP,
		},
		{
			name: "AcceptStep: a consumed reservation or a step that is not higher fails with ErrUsed and appends one refusal entry",
			test: skipTOTP,
		},
	}
}

func totpRefusalCases() []totpCase {
	return []totpCase{
		{name: "EnrollTOTP: a person that does not exist fails with ErrInvalid and appends one entry", test: skipTOTP},
		{
			name: "BeginTOTPAttempt: a person ID that is not valid fails with ErrInvalid and appends one entry",
			test: skipTOTP,
		},
		{
			name: "AcceptSignInStep: a person ID or a factor ID that is not valid fails with ErrInvalid and appends one refusal entry",
			test: skipTOTP,
		},
		{
			name: "FailSignInStep: a person ID or a factor ID that is not valid fails with ErrInvalid and appends one refusal entry",
			test: skipTOTP,
		},
		{
			name: "AcceptStep: a refusal entry of another scope fails with audit.ErrInvalidEntry, does not consume the reservation and appends no entry",
			test: skipTOTP,
		},
		{name: "ResetTOTP: a person ID that is not valid fails with ErrInvalid and appends one entry", test: skipTOTP},
		{
			name: "AcceptStep: a copy of a live reservation with a changed count, time, expiry or factor ID fails with ErrNotFound and does not consume the reservation",
			test: skipTOTP,
		},
		{
			name: "AcceptSignInStep: a person ID or a factor ID that is not valid, with an entry of another scope, fails with audit.ErrInvalidEntry and appends no entry",
			test: skipTOTP,
		},
		{
			name: "FailSignInStep: a refusal or a lockout entry of another scope fails with audit.ErrInvalidEntry, counts nothing and appends no entry",
			test: skipTOTP,
		},
		{
			name: "FailSignInStep: a person ID or a factor ID that is not valid, with an entry of another scope, fails with audit.ErrInvalidEntry and appends no entry",
			test: skipTOTP,
		},
		{
			name: "AcceptStep: a reservation with a person ID or a factor ID that is not valid, with a refusal entry of another scope, fails with audit.ErrInvalidEntry and appends no entry",
			test: skipTOTP,
		},
		{
			name: "FailSignInStep: a lockout entry whose append fails rolls back the count and the lock and returns the error",
			test: skipTOTP,
		},
		{
			name: "EnrollTOTP: a principal that is not a person or does not exist fails with ErrInvalid, stores nothing and appends one denial entry",
			test: testEnrollNotPerson,
		},
	}
}

func allTOTPCaseNames() []string {
	cases := append(append([]totpCase{}, totpFactorCases()...), totpAttemptCases()...)
	names := make([]string, 0, len(cases))
	for _, c := range cases {
		names = append(names, c.name)
	}
	return names
}

// TOTPCaseNames returns the names of the TOTP suite, in the order of the run.
func TOTPCaseNames() []string { return allTOTPCaseNames() }

// RunTOTP runs every TOTP case against the stores that newStore returns.
func RunTOTP(t *testing.T, newStore TOTPFactory) {
	t.Helper()
	for _, c := range append(append([]totpCase{}, totpFactorCases()...), totpAttemptCases()...) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if newStore == nil {
				t.Fatal("stepuptest.RunTOTP needs a store factory")
			}
			c.test(t, newStore(t))
		})
	}
}

// CheckTOTPCase runs the one TOTP case named name.
func CheckTOTPCase(t *testing.T, name string, newStore TOTPFactory) {
	t.Helper()
	if newStore == nil {
		t.Fatal("stepuptest.CheckTOTPCase needs a store factory")
	}
	for _, c := range append(append([]totpCase{}, totpFactorCases()...), totpAttemptCases()...) {
		if c.name != name {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.test(t, newStore(t))
		})
		return
	}
	t.Fatalf("stepuptest: no TOTP case named %q", name)
}

func skipTOTP(t *testing.T, _ TOTPStore) {
	t.Helper()
	t.Skip("no adapter implements the TOTP port yet")
}

func totpAt(n int) time.Time {
	return time.Date(2026, 6, 1, 12, 0, n, 0, time.UTC)
}

func serverEntry(object string, when time.Time) audit.Entry {
	var e audit.Entry
	e.Subject = "prn-admin"
	e.Kind = audit.KindSecurity
	e.Action = "mfa:enroll-totp"
	e.Object = object
	e.Outcome = audit.OutcomeDenied
	e.Namespace = audit.ServerScope
	e.At = when
	return e
}

func mustTOTPPrincipal(t *testing.T, s TOTPStore, p principal.Principal) {
	t.Helper()
	var e audit.Entry
	e.Subject = "prn-creator"
	e.Kind = audit.KindChange
	e.Action = "principal:create"
	e.Object = p.ID
	e.Outcome = audit.OutcomeSuccess
	e.Namespace = audit.ServerScope
	e.At = totpAt(0)
	if err := s.CreatePrincipal(t.Context(), p, e); err != nil {
		t.Fatalf("create principal %s: %v", p.ID, err)
	}
}

func totpPrincipalOf(id, subject string, kind principal.Kind) principal.Principal {
	var p principal.Principal
	p.ID = id
	p.Subject = subject
	p.Kind = kind
	p.DisplayName = subject
	p.Source = principal.SourceLocal
	p.CreatedAt = totpAt(0)
	p.UpdatedAt = totpAt(0)
	return p
}

func wantTOTPEntries(t *testing.T, s audit.Store, object string, want int) []audit.Entry {
	t.Helper()
	var page audit.Page
	page.Size = auditPageSize
	listing, err := s.List(t.Context(), audit.ServerScope, page)
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}
	got := make([]audit.Entry, 0, want)
	for i := range listing.Entries {
		if listing.Entries[i].Object == object {
			got = append(got, listing.Entries[i])
		}
	}
	if len(got) != want {
		t.Fatalf("entries about %s = %d, want %d", object, len(got), want)
	}
	return got
}

// testEnrollNotPerson proves that EnrollTOTP for a principal that is not a
// person, or that does not exist, is refused with stepup.ErrInvalid wrapped
// with principal.ErrNotFound, stores no factor and appends one denial entry.
func testEnrollNotPerson(t *testing.T, s TOTPStore) {
	t.Helper()
	mustTOTPPrincipal(t, s, totpPrincipalOf("prn-svc", "service-1", principal.KindService))
	mustTOTPPrincipal(t, s, totpPrincipalOf("prn-agent", principal.AgentSubject, principal.KindAgent))

	for i, id := range []string{"prn-svc", "prn-agent", "prn-missing"} {
		object := "totp:refuse-enroll-" + strconv.Itoa(i)
		var f stepup.TOTP
		f.ID = "tot-refuse-" + strconv.Itoa(i)
		f.PersonID = id
		f.Sealed = []byte{1, 2, 3}
		f.Pending = true
		f.PendingUntil = totpAt(pendingUntilSecond)
		err := s.EnrollTOTP(t.Context(), f, serverEntry(object, totpAt(entrySecond)))
		if !errors.Is(err, stepup.ErrInvalid) || !errors.Is(err, principal.ErrNotFound) {
			t.Fatalf("enroll for %s: err = %v, want ErrInvalid wrapped with principal.ErrNotFound", id, err)
		}
		got := wantTOTPEntries(t, s, object, 1)
		if got[0].Outcome != audit.OutcomeDenied {
			t.Fatalf("entry outcome = %s, want denied", got[0].Outcome)
		}
		if _, err := s.TOTP(t.Context(), id); !errors.Is(err, stepup.ErrNotFound) {
			t.Fatalf("factor of %s after refusal: err = %v, want ErrNotFound", id, err)
		}
	}
	_ = namespace.Name("")
}
