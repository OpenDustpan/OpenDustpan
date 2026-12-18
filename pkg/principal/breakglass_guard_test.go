package principal_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// breakGlassChange is one covered write of a break-glass account.
type breakGlassChange func(t *testing.T, svc *principal.Service, id string) error

// breakGlassGuardCase is one row of the guard test: the accounts that exist,
// the write and the refusal that the row wants.
type breakGlassGuardCase struct {
	want        error
	name        string
	target      string
	change      breakGlassChange
	accounts    []string
	wantEnabled int
}

func TestBreakGlassGuard(t *testing.T) {
	t.Parallel()

	for _, tc := range []breakGlassGuardCase{
		{
			name: "disable the last enabled account is refused", change: disableBreakGlass,
			accounts: []string{"prn-bg1"}, target: "prn-bg1", want: principal.ErrNoWorkingBreakGlass,
			wantEnabled: 1,
		},
		{
			name: "delete the last enabled account is refused", change: deleteBreakGlass,
			accounts: []string{"prn-bg1"}, target: "prn-bg1", want: principal.ErrNoWorkingBreakGlass,
			wantEnabled: 1,
		},
		{
			name: "disable one of two enabled accounts passes", change: disableBreakGlass,
			accounts: []string{"prn-bg1", "prn-bg2"}, target: "prn-bg1", want: nil,
			wantEnabled: 1,
		},
		{
			name: "delete one of two enabled accounts passes", change: deleteBreakGlass,
			accounts: []string{"prn-bg1", "prn-bg2"}, target: "prn-bg1", want: nil,
			wantEnabled: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runBreakGlassGuardCase(t, tc)
		})
	}
}

// runBreakGlassGuardCase stores the accounts of the row, sends its change and
// checks the answer, the live count and the entry that the path writes.
func runBreakGlassGuardCase(t *testing.T, tc breakGlassGuardCase) {
	t.Helper()

	svc := newBreakGlassService(t)

	for i, id := range tc.accounts {
		storeBreakGlass(t, svc.store, id, fmt.Sprintf("person-%d", i+1))
	}

	got := tc.change(t, svc.service, tc.target)
	checkGuardAnswer(t, got, tc.want)

	checkGuardLiveCount(t, svc, tc.wantEnabled)
	checkGuardAuditEntry(t, svc, tc)
}

// checkGuardAnswer proves the answer of the row: nil for a change that passes,
// and the sentinel of the refusal, which also matches the older sentinel, for
// one that does not.
func checkGuardAnswer(t *testing.T, got, want error) {
	t.Helper()

	if want == nil {
		if got != nil {
			t.Fatalf("got %v, want nil", got)
		}

		return
	}

	if !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// The older sentinel keeps its meaning: a change that leaves no enabled
	// account also leaves too few working accounts.
	if !errors.Is(got, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("got %v, want an error that matches %v", got, principal.ErrNoWorkingBreakGlass)
	}
}

// checkGuardLiveCount proves that the number of enabled break-glass accounts
// after the change is the one of the row. A refused change leaves the count
// as it was; a disable or a delete lowers it by one.
func checkGuardLiveCount(t *testing.T, svc breakGlassService, want int) {
	t.Helper()

	accounts, err := svc.service.ListBreakGlassAccounts(t.Context())
	if err != nil {
		t.Fatalf("list break-glass accounts: %v", err)
	}

	enabled := 0
	for i := range accounts {
		if accounts[i].DisabledAt.IsZero() {
			enabled++
		}
	}

	if enabled != want {
		t.Fatalf("enabled break-glass accounts = %d, want %d", enabled, want)
	}
}

// checkGuardAuditEntry proves the entry that the path writes for its target:
// one change of outcome success for a disable or a delete that passes. It
// checks no entry for a refused row. The HTTP handler writes the denial of a
// refusal, and TestBreakGlassFloorRefusalAtTheAPI in
// internal/api/server/principals_break_glass_floor_test.go checks one denied
// entry with the reason principal.no-working-break-glass.
func checkGuardAuditEntry(t *testing.T, svc breakGlassService, tc breakGlassGuardCase) {
	t.Helper()

	listing, err := svc.store.List(t.Context(), audit.ServerScope,
		audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list @server entries: %v", err)
	}

	object := principal.Ref(tc.target)
	var entries []audit.Entry

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Object == object && e.Action == string(identity.ActionServerManagePrincipals) {
			entries = append(entries, *e)
		}
	}

	// A refused write rolls back with its entry: the store and the service
	// write no entry for the target, so a refused row asserts zero entries at
	// this layer. The one refusal entry is the work of the HTTP handler.
	// TestBreakGlassFloorRefusalAtTheAPI in internal/api/server counts it, in
	// the rows "X disables A" and "X deletes A".
	if tc.want != nil {
		if len(entries) != 0 {
			t.Fatalf("refused %q left %d entries on %s, want 0: %+v", tc.name, len(entries), object, entries)
		}

		return
	}

	if len(entries) != 1 {
		t.Fatalf("entries on %s = %d, want 1", object, len(entries))
	}

	if entries[0].Kind != audit.KindChange || entries[0].Outcome != audit.OutcomeSuccess {
		t.Fatalf("entry on %s = %+v, want a change of outcome success", object, entries[0])
	}
}

// TestBreakGlassGuardRace proves that two disables of the last two enabled
// accounts cannot both pass: the store counts in the transaction of the
// write, so exactly one request is refused and one account stays enabled. The
// sign-in during a disable is TestPasskeySignInBreakGlassDuringDisable in
// internal/api/server: the sign-in path is in that package, not here.
func TestBreakGlassGuardRace(t *testing.T) {
	t.Parallel()

	svc := newBreakGlassService(t)
	storeBreakGlass(t, svc.store, "prn-bg1", "person-1")
	storeBreakGlass(t, svc.store, "prn-bg2", "person-2")

	ids := []string{"prn-bg1", "prn-bg2"}
	results := make([]error, len(ids))

	var wg sync.WaitGroup

	for i, id := range ids {
		wg.Go(func() {
			results[i] = disableBreakGlass(t, svc.service, id)
		})
	}

	wg.Wait()

	refused := 0

	for i, err := range results {
		switch {
		case err == nil:
		case errors.Is(err, principal.ErrNoWorkingBreakGlass):
			refused++
		default:
			t.Fatalf("disable %q = %v, want nil or %v", ids[i], err, principal.ErrNoWorkingBreakGlass)
		}
	}

	if refused != 1 {
		t.Fatalf("%d of 2 disables were refused, want 1", refused)
	}

	enabled := 0

	for _, id := range ids {
		got, err := svc.service.GetPrincipal(t.Context(), id)
		if err != nil {
			t.Fatalf("read principal %q: %v", id, err)
		}

		if got.DisabledAt.IsZero() {
			enabled++
		}
	}

	if enabled != 1 {
		t.Fatalf("%d of 2 break-glass accounts stay enabled, want 1", enabled)
	}
}

// TestEnforceAloneRefusesLastBreakGlass proves the layer of principal.Enforce
// on its own. The reader is a fake and no conditional write runs, so no
// statement of an adapter helps: Enforce alone must refuse the disable or the
// delete of the last enabled break-glass account of a scope, for the
// installation and for a namespace. The scope is the reader's: the counts of
// the others come from CountOtherEnabledBreakGlassInScope.
//
// Enforce writes no audit entry. The store rolls back a refused write with
// its entry, and the HTTP handler writes the denied entry
// (TestBreakGlassFloorRefusalAtTheAPI in internal/api/server counts it). So
// this test proves the refusal and that it is the break-glass sentinel,
// which the handler maps to its denied entry, and not a read failure.
func TestEnforceAloneRefusesLastBreakGlass(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		id     string
		target int64
		others int64
		want   error
	}{
		{
			name: "the last enabled account of the installation", id: "prn-bg1",
			target: 1, others: 0, want: principal.ErrNoWorkingBreakGlass,
		},
		{
			name: "the last enabled account of a namespace", id: "prn-ns1",
			target: 1, others: 0, want: principal.ErrNoWorkingBreakGlass,
		},
		{
			name: "another enabled account of the scope remains", id: "prn-bg1",
			target: 1, others: 1, want: nil,
		},
		{
			name: "two other enabled accounts of the scope remain", id: "prn-bg1",
			target: 1, others: 2, want: nil,
		},
		{
			name: "the target is no enabled account", id: "prn-bg1",
			target: 0, others: 0, want: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := &fakeEndReader{targetErr: nil, othersErr: nil, target: tc.target, others: tc.others, othersRead: 0}
			got := principal.Enforce(t.Context(), principal.NewBreakGlassChange(r, tc.id, nil))

			if tc.want == nil {
				if got != nil {
					t.Fatalf("Enforce = %v, want nil", got)
				}

				return
			}

			if !errors.Is(got, tc.want) {
				t.Fatalf("Enforce = %v, want %v", got, tc.want)
			}

			if errors.Is(got, principal.ErrBreakGlassUnavailable) {
				t.Fatalf("Enforce = %v: a refusal must not match %v", got, principal.ErrBreakGlassUnavailable)
			}
		})
	}
}

// TestEnforceEndNegativeCount proves that enforceEnd fails closed on a count
// that no SQL count returns: a negative count answers ErrBreakGlassUnavailable,
// whatever the other count says. The rows for zero, one and two show the rule
// of the last account around it. A broken reader must never pass a change or
// pose as a refusal of the rule.
func TestEnforceEndNegativeCount(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		target int64
		others int64
		want   error
	}{
		{name: "negative count of the others", target: 1, others: -1, want: principal.ErrBreakGlassUnavailable},
		{name: "negative count of the target", target: -1, others: 1, want: principal.ErrBreakGlassUnavailable},
		{name: "negative counts of both", target: -1, others: -1, want: principal.ErrBreakGlassUnavailable},
		{name: "negative target with no others", target: -1, others: 0, want: principal.ErrBreakGlassUnavailable},
		{name: "zero others of an enabled target", target: 1, others: 0, want: principal.ErrNoWorkingBreakGlass},
		{name: "one other", target: 1, others: 1, want: nil},
		{name: "two others", target: 1, others: 2, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := &fakeEndReader{targetErr: nil, othersErr: nil, target: tc.target, others: tc.others, othersRead: 0}
			got := principal.Enforce(t.Context(), principal.NewBreakGlassChange(r, "prn-bg1", nil))

			checkEnforceResult(t, fmt.Sprintf("Enforce(target %d, others %d)", tc.target, tc.others), got, tc.want)
		})
	}

	t.Run("negative count of a restore", func(t *testing.T) {
		t.Parallel()

		r := newFakeSwapReader(nil, nil)
		r.negatives = true

		got := enforceSwap(t.Context(), r)
		if !errors.Is(got, principal.ErrBreakGlassUnavailable) || errors.Is(got, principal.ErrNoWorkingBreakGlass) {
			t.Fatalf("restore Enforce with a negative count = %v, want %v", got, principal.ErrBreakGlassUnavailable)
		}
	})
}

// checkEnforceResult fails the test unless got matches want: nil for a pass,
// and the sentinel want otherwise. A read failure (ErrBreakGlassUnavailable)
// must never also match the refusal of the rule.
func checkEnforceResult(t *testing.T, label string, got, want error) {
	t.Helper()

	if want == nil {
		if got != nil {
			t.Fatalf("%s = %v, want nil", label, got)
		}

		return
	}

	if !errors.Is(got, want) {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}

	if errors.Is(want, principal.ErrBreakGlassUnavailable) && errors.Is(got, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("%s = %v: a negative count is no refusal of the rule", label, got)
	}
}

// breakGlassService is a service over a fresh store, with a guard that lets an
// administrator change the break-glass accounts.
type breakGlassService struct {
	store   *sqlite.Store
	service *principal.Service
}

func newBreakGlassService(t *testing.T) breakGlassService {
	t.Helper()

	st := openStore(t)

	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil,
		Store:      st,
		Guard:      principal.AdminOnlyGuard{},
		Namespaces: nil,
		Tokens:     nil,
		GroupReach: nil,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return breakGlassService{store: st, service: svc}
}

// siteAdministrator is the caller of the guard test. It holds the
// administrator flag that AdminOnlyGuard needs.
func siteAdministrator() identity.Principal {
	return identity.Principal{
		Subject: "admin", DisplayName: "admin", Admin: true, TokenID: "",
		TokenExpiresAt: time.Time{}, TemporaryAdministrator: false,
		TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: identity.CredentialAccessToken, JobID: "",
	}
}

func disableBreakGlass(t *testing.T, svc *principal.Service, id string) error {
	t.Helper()

	var caller identity.Principal
	caller.Subject = "admin"
	caller.Admin = true
	if err := svc.DisableBreakGlass(t.Context(), testEntry(), caller, id); err != nil {
		return fmt.Errorf("disable principal %q: %w", id, err)
	}

	return nil
}

func deleteBreakGlass(t *testing.T, svc *principal.Service, id string) error {
	t.Helper()

	if err := svc.DeletePrincipal(t.Context(), testEntry(), siteAdministrator(), id); err != nil {
		return fmt.Errorf("delete principal %q: %w", id, err)
	}

	return nil
}
