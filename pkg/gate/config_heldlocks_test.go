package gate_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
)

// TestPutGateNamesTheHeldLocks proves that the entry of a gate save names
// each held lock that the caller accepted, with their count, and that a save
// with no held lock adds no such change.
func TestPutGateNamesTheHeldLocks(t *testing.T) {
	t.Parallel()

	locks := []string{
		"opentofu:acme/held (ws-1) held by alice since 2026-01-01T00:00:00Z",
		"opentofu:acme/net (ws-2) held by bob since 2026-01-02T00:00:00Z",
	}

	for _, tc := range []struct {
		name  string
		locks []string
	}{{"two held locks", locks}, {"no held lock", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			engine := &fakeEngine{Engine: nil, diags: nil, err: nil, membershipErr: nil, checks: nil, schema: nil}
			svc, st := newObjectService(t, engine)

			e := callerEntry()
			e.Changes = gate.HeldLockChanges("freeze", tc.locks)

			_, err := svc.PutGate(t.Context(), goodGate(gate.NamespaceScope("acme")), 0, "", e)
			if err != nil {
				t.Fatalf("PutGate() = %v", err)
			}

			got := map[string]string{}
			for _, c := range st.writes[0].entry.Changes {
				got[c.Key] = c.New
			}

			wantCount, wantLines := "", ""
			if len(tc.locks) > 0 {
				wantCount, wantLines = strconv.Itoa(len(tc.locks)), strings.Join(tc.locks, "\n")
			}

			if got["gate/freeze.heldLocks.count"] != wantCount || got["gate/freeze.heldLocks"] != wantLines {
				t.Fatalf("changes = %v, want the count %q and the locks %q", got, wantCount, wantLines)
			}
		})
	}
}

// TestPutGateRefusesHeldLocksThatAreNotValid sends hostile changes straight
// to the service in the entry of a gate save, as if the route built them
// wrong or a caller tried to add its own changes. The service refuses them and
// stores nothing: an entry never names a lock that is not one line, and a
// caller never puts another change in the entry of the service.
func TestPutGateRefusesHeldLocksThatAreNotValid(t *testing.T) {
	t.Parallel()

	tooMany := make([]string, gate.MaxHeldLocks+1)
	for i := range tooMany {
		tooMany[i] = "opentofu:acme/u" + strconv.Itoa(i)
	}

	one := "opentofu:acme/held (ws-1) held by alice since 2026-01-01T00:00:00Z"
	forged := []audit.Change{
		{Key: "gate/freeze.heldLocks.count", Old: nil, New: "2", Layer: "", TakesEffect: ""},
		{Key: "gate/freeze.heldLocks", Old: nil, New: one, Layer: "", TakesEffect: ""},
	}
	withOld := []audit.Change{
		{Key: "gate/freeze.heldLocks.count", Old: nil, New: "1", Layer: "", TakesEffect: ""},
		{Key: "gate/freeze.heldLocks", Old: &one, New: one, Layer: "", TakesEffect: ""},
	}

	cases := []struct {
		name    string
		changes []audit.Change
		want    error
	}{
		{"an empty line", gate.HeldLockChanges("freeze", []string{""}), gate.ErrInvalid},
		{"a line with an escape", gate.HeldLockChanges("freeze", []string{"opentofu:acme/a\x1b[2J"}), gate.ErrInvalid},
		{
			"a line above the limit",
			gate.HeldLockChanges("freeze", []string{strings.Repeat("a", gate.MaxHeldLockBytes+1)}), gate.ErrInvalid,
		},
		{"more locks than the limit", gate.HeldLockChanges("freeze", tooMany), gate.ErrLimit},
		{"a count that is not the count of the lines", forged, gate.ErrInvalid},
		{"a change with an old value", withOld, gate.ErrInvalid},
		{"the held locks of another gate", gate.HeldLockChanges("other", []string{one}), gate.ErrInvalid},
		{
			"a change that is not a held lock",
			[]audit.Change{{Key: "gate/freeze.version", Old: nil, New: "9", Layer: "", TakesEffect: ""}},
			gate.ErrInvalid,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			engine := &fakeEngine{Engine: nil, diags: nil, err: nil, membershipErr: nil, checks: nil, schema: nil}
			svc, st := newObjectService(t, engine)

			e := callerEntry()
			e.Changes = tc.changes

			_, err := svc.PutGate(t.Context(), goodGate(gate.NamespaceScope("acme")), 0, "", e)
			if !errors.Is(err, tc.want) {
				t.Fatalf("PutGate() = %v, want %v", err, tc.want)
			}

			if len(st.writes) != 0 {
				t.Fatalf("PutGate() wrote %d times, want 0", len(st.writes))
			}
		})
	}
}
