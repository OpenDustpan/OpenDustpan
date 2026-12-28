package tofuhttp_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// unlockedState is the body of the state versions of these tests.
const unlockedState = `{"version":4,"serial":1,"lineage":"L","outputs":{},"resources":[]}`

// TestUnlockedWriteGivesTheStateChange proves that a state version with no
// lock gives the gates the change that it makes in the state, and that the
// write expects the current version that the gates read.
func TestUnlockedWriteGivesTheStateChange(t *testing.T) {
	t.Parallel()

	for _, current := range []workspace.StateVersionID{"sv-1", ""} {
		g := newGuardedHandler(t, newFakeGuard(gate.ResultAllow, nil))
		g.units.change = workspace.RollbackChange{
			Current: current, Resources: 2, Removed: []string{"t.gone"}, Encrypted: false,
		}

		rec := do(g.h, http.MethodPost, unitPath, unlockedState, bearer(adminToken))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d, want 200: %s", rec.Code, rec.Body.String())
		}

		checks := g.guard.checks()
		if len(checks) != 1 || checks[0].State == nil {
			t.Fatalf("guard checks = %+v, want one with a state change", checks)
		}

		got := checks[0].State
		if got.Current != string(current) || got.Resources != 2 || !slices.Equal(got.Removed, []string{"t.gone"}) {
			t.Fatalf("state change = %+v, want the change of the units", got)
		}

		if !slices.Equal(g.units.expects, []string{string(current)}) {
			t.Fatalf("expected current versions = %q, want %q", g.units.expects, current)
		}
	}
}

// TestUnlockedWriteFailsClosed sends each failure of the read of the state
// straight to the route, as if the gates would read an empty fact: the write
// is refused, and the state never reaches the store.
func TestUnlockedWriteFailsClosed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		maxState int64
		err      error
		code     string
	}{
		{"a body above the size of a version", int64(len(unlockedState) - 1), nil, "gate.limit"},
		{"a state above a bound of the read", 1 << 20, workspace.ErrStateBound, "gate.limit"},
		{"too many resources", 1 << 20, workspace.ErrTooManyResources, "gate.limit"},
		{"a state that the server cannot read", 1 << 20, workspace.ErrInvalidState, "gate.unavailable"},
		{"a store that is down", 1 << 20, errGuardDown, "gate.unavailable"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newGuardedHandler(t, newFakeGuard(gate.ResultAllow, nil))
			g.units.maxState = tc.maxState
			g.units.changeErr = tc.err

			// Each refusal of the route answers 403, so that OpenTofu does not
			// retry it. The code names the cause.
			rec := do(g.h, http.MethodPost, unitPath, unlockedState, bearer(adminToken))
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "(error "+tc.code+")") {
				t.Fatalf("status %d, want 403 with the code %s: %s", rec.Code, tc.code, rec.Body.String())
			}

			if g.units.reached() != 0 || len(g.units.expects) != 0 {
				t.Fatalf("the write reached the store %d times, want 0", g.units.reached())
			}

			if strings.Contains(rec.Body.String(), errGuardDown.Error()) {
				t.Fatalf("answer %q names the cause", rec.Body.String())
			}
		})
	}
}

// TestUnlockedWriteWithALostStore proves that a store that does not answer the
// read of the state is an outage and not a refusal: the write answers 503 with
// Retry-After, and the state never reaches the store. The audit entry names the
// outage, also after a refusal of a gate in the same window.
func TestUnlockedWriteWithALostStore(t *testing.T) {
	t.Parallel()

	for _, refusedBefore := range []bool{false, true} {
		g := newGuardedHandler(t, newFakeGuard(gate.ResultAllow, nil))
		want := 1

		if refusedBefore {
			g.guard.err = &gate.RefusalError{
				Err: gate.ErrDenied, Record: "gdr-test", Messages: []string{"no writes today"}, Job: nil,
			}
			want = 2

			rec := do(g.h, http.MethodPost, unitPath, unlockedState, bearer(adminToken))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("a refusal of a gate: status %d, want 403: %s", rec.Code, rec.Body.String())
			}
		}

		g.units.changeErr = fmt.Errorf("read the state: %w", namespace.ErrUnavailable)

		rec := do(g.h, http.MethodPost, unitPath, unlockedState, bearer(adminToken))
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("status %d, Retry-After %q, want 503 with a time: %s",
				rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
		}

		if g.units.reached() != 0 {
			t.Fatalf("the write reached the store %d times, want 0", g.units.reached())
		}

		checkOutageEntry(t, g.audit, want)
	}
}

// checkOutageEntry checks that the audit log holds want entries, and that the
// last one names the outage.
func checkOutageEntry(t *testing.T, entries *testAudit, want int) {
	t.Helper()

	listing, err := entries.List(t.Context(), "acme", audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	if len(listing.Entries) != want {
		t.Fatalf("audit entries = %+v, want %d", listing.Entries, want)
	}

	last := listing.Entries[want-1]
	if last.Outcome != audit.OutcomeDenied || !strings.HasPrefix(last.Reason, stategate.StoreLostReason) {
		t.Fatalf("entry = %+v, want denied with the reason %q", last, stategate.StoreLostReason)
	}
}

// TestUnlockedWriteOfAnEncryptedState proves that a state in the envelope of
// the client gives the gates no resource data, with the reason, and the write
// still expects the current version.
func TestUnlockedWriteOfAnEncryptedState(t *testing.T) {
	t.Parallel()

	g := newGuardedHandler(t, newFakeGuard(gate.ResultAllow, nil))
	g.units.change = workspace.RollbackChange{Current: "sv-1", Resources: 0, Removed: nil, Encrypted: true}

	rec := do(g.h, http.MethodPost, unitPath, unlockedState, bearer(adminToken))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", rec.Code, rec.Body.String())
	}

	checks := g.guard.checks()
	if len(checks) != 1 || checks[0].State == nil || checks[0].State.Unavailable == "" ||
		checks[0].State.Current != "sv-1" {
		t.Fatalf("guard checks = %+v, want a client-encrypted change of sv-1", checks)
	}

	if !slices.Equal(g.units.expects, []string{"sv-1"}) {
		t.Fatalf("expected current versions = %q, want sv-1", g.units.expects)
	}
}

// TestLockedWriteStreamsWithNoStateRead proves that a state version under the
// lock that the caller holds streams to the store: its lock met the gates,
// so the server reads no state for them and expects no version.
func TestLockedWriteStreamsWithNoStateRead(t *testing.T) {
	t.Parallel()

	g := newGuardedHandler(t, newFakeGuard(gate.ResultAllow, nil))
	lockedBy(lockOne, "alice")(g.units.fakeUnits)
	g.units.changeErr = errGuardDown

	rec := do(g.h, http.MethodPost, unitPath+"?ID="+lockOne, unlockedState, bearer(adminToken))
	if rec.Code != http.StatusOK || len(g.guard.checks()) != 0 {
		t.Fatalf("status %d, guard checks %d, want 200 and none", rec.Code, len(g.guard.checks()))
	}

	if !slices.Equal(g.units.expects, []string{"-"}) {
		t.Fatalf("expected current versions = %q, want none", g.units.expects)
	}
}

// TestUnlockedWriteWithTheGatesOffReadsNoState proves that with the gates
// off, a state version with no lock streams as before: no gate reads a fact,
// so a state that the read of the facts would refuse still reaches the store,
// and the write expects no version.
func TestUnlockedWriteWithTheGatesOffReadsNoState(t *testing.T) {
	t.Parallel()

	units := newFakeUnits(true)
	units.changeErr = workspace.ErrTooManyResources
	h := newGateHandler(t, units, nil)

	rec := postState(h, unlockedState)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", rec.Code, rec.Body.String())
	}

	if !slices.Equal(units.expects, []string{"-"}) {
		t.Fatalf("expected current versions = %q, want none", units.expects)
	}
}

// TestUnlockedWriteChargesTheBodyBudget proves that the read of the body of an
// unlocked write for the gates charges the budget of the bodies in flight, as
// the stream of a write does. A budget that can never hold the body answers
// 413, a budget that other bodies fill answers 503, and the write reaches
// neither the gates nor the store.
func TestUnlockedWriteChargesTheBodyBudget(t *testing.T) {
	t.Parallel()

	size := int64(len(unlockedState))

	cases := []struct {
		name string
		// capacity is the size of the budget. The reservation of the
		// request takes the size of its body first.
		capacity int64
		// held is the part of the budget that other bodies hold.
		held int64
		want int
	}{
		{"a budget that can never hold the body", size + size/2, 0, http.StatusRequestEntityTooLarge},
		{"a budget that other bodies fill", 4 * size, 2*size + 1, http.StatusServiceUnavailable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			bodies := bodygate.New(tc.capacity)

			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)

			other, err := bodies.Open(httptest.NewRecorder(), r, "another person", tc.held)
			if err != nil {
				t.Fatalf("reserve %d bytes of %d: %v", tc.held, tc.capacity, err)
			}

			t.Cleanup(other.Release)

			if err := other.Charge(tc.held); err != nil {
				t.Fatalf("reserve %d bytes of %d: %v", tc.held, tc.capacity, err)
			}

			g := newGuardedHandlerGate(t, newFakeGuard(gate.ResultAllow, nil), bodies)

			rec := do(g.h, http.MethodPost, unitPath, unlockedState, bearer(adminToken))
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}

			if g.units.reached() != 0 || len(g.units.expects) != 0 || len(g.guard.checks()) != 0 {
				t.Fatalf("store writes %d, guard checks %d, want none", g.units.reached(), len(g.guard.checks()))
			}
		})
	}
}

// TestStateThatNeverFits proves that an unlocked write gets 413 with the name of the
// setting when its state can never fit, also when the body arrives in many reads. A 503
// would tell the client to try again.
func TestStateThatNeverFits(t *testing.T) {
	t.Parallel()

	state := strings.Replace(unlockedState, `"L"`, `"`+strings.Repeat("L", 1<<20)+`"`, 1)

	for percent := int64(105); percent < 200; percent += 10 {
		t.Run(strconv.FormatInt(percent, 10), func(t *testing.T) {
			t.Parallel()

			bodies := bodygate.New(int64(len(state)) * percent / 100)
			g := newGuardedHandlerGate(t, newFakeGuard(gate.ResultAllow, nil), bodies)

			rec := do(g.h, http.MethodPost, unitPath, state, bearer(adminToken))
			if rec.Code != http.StatusRequestEntityTooLarge ||
				!strings.Contains(rec.Body.String(), "max-body-bytes-in-flight") {
				t.Errorf("status %d, want 413 with the name of the setting: %s", rec.Code, rec.Body.String())
			}
		})
	}
}
