package gate

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestPassCheckEachField gives passCheck a pass with the right ID and one
// other wrong value, so that no other check hides the one of the row.
func TestPassCheckEachField(t *testing.T) {
	t.Parallel()

	const id = "bgp-aaaaaaaaaaaaaaaaaaaa"

	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	key := BreakGlassKey{Holder: "prn-alice", Namespace: "acme", UnitID: "ws-1", Kind: OperationApply}
	otherHolder, otherUnit, otherKind := key, key, key
	otherHolder.Holder, otherUnit.UnitID, otherKind.Kind = "prn-bob", "ws-2", OperationDestroy

	for name, tc := range map[string]struct {
		id     string
		key    BreakGlassKey
		record string
		at     time.Time
		want   error
	}{
		"the right pass":    {id: id, key: key, record: "acme", at: at, want: nil},
		"another ID":        {id: "bgp-bbbbbbbbbbbbbbbbbbbb", key: key, record: "acme", at: at, want: ErrUnavailable},
		"another holder":    {id: id, key: otherHolder, record: "acme", at: at, want: ErrUnavailable},
		"another unit":      {id: id, key: otherUnit, record: "acme", at: at, want: ErrUnavailable},
		"another operation": {id: id, key: otherKind, record: "acme", at: at, want: ErrUnavailable},
		// The key names the namespace of the pass, and the record another one.
		"a record of another namespace": {id: id, key: key, record: "globex", at: at, want: ErrUnavailable},
		"an expired pass": {
			id: id, key: key, record: "acme", at: at.Add(BreakGlassPassWindow + time.Second), want: ErrUnavailable,
		},
		"a use before the issue": {id: id, key: key, record: "acme", at: at.Add(-time.Second), want: ErrUnavailable},
	} {
		pass, err := LoadBreakGlassPass(id, "the gate is broken", key, NewRecordID(), at)
		if err != nil {
			t.Fatal(err)
		}

		var rec Record

		rec.At = tc.at
		if tc.record == "globex" {
			rec.Namespace = "globex"
		} else {
			rec.Namespace = "acme"
		}

		if err = passCheck(tc.id, tc.key, &rec)(pass); !errors.Is(err, tc.want) {
			t.Errorf("%s: passCheck = %v, want %v", name, err, tc.want)
		}
	}
}

// TestCheckBreakGlassNeedsARecord calls checkBreakGlass with a person that has
// no principal record. The check refuses it alone, before any other layer.
func TestCheckBreakGlassNeedsARecord(t *testing.T) {
	t.Parallel()

	var (
		svc Service
		c   Change
	)

	svc.breakGlass = &spyBreakGlassStore{uses: 0}
	c.BreakGlass, c.Units = NewPassID(), []identity.Object{identity.ServerObject()}
	c.Subject.Kind, c.Subject.PrincipalID = PrincipalPerson, "prn-alice"

	if sets, err := svc.checkBreakGlass(c); !sets || err != nil {
		t.Fatalf("checkBreakGlass(a person with a record) = %v, %v, want true", sets, err)
	}

	c.Subject.PrincipalID = ""

	if sets, err := svc.checkBreakGlass(c); sets || !errors.Is(err, ErrInvalid) || !errors.Is(err, ErrPassRefused) {
		t.Errorf("checkBreakGlass(no record) = %v, %v, want ErrInvalid and ErrPassRefused", sets, err)
	}

	svc.breakGlass, c.Subject.PrincipalID = unwiredBreakGlassStore{}, "prn-alice"

	if sets, err := svc.checkBreakGlass(c); sets || !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrPassRefused) {
		t.Errorf("checkBreakGlass(no pass store) = %v, %v, want ErrUnavailable and ErrPassRefused", sets, err)
	}
}

// TestPassedRecordNamesEnforcedGatesOnly checks that the record names the pass
// only at a gate that stopped the write.
func TestPassedRecordNamesEnforcedGatesOnly(t *testing.T) {
	t.Parallel()

	var enforced, evaluated, skipped PolicyResult

	enforced.Mode, enforced.Error = ModeEnforce, true
	evaluated.Mode, evaluated.Error = ModeEvaluate, true
	skipped.Mode, skipped.Error, skipped.Skipped = ModeEnforce, true, true

	var (
		rec  Record
		unit UnitResult
	)

	unit.Gates = []PolicyResult{enforced, evaluated, skipped}
	rec.Units = []UnitResult{unit}

	got := passedRecord(rec, "bgp-x").Units[0].Gates
	if got[0].BrokenBy != "bgp-x" || got[1].BrokenBy != "" || got[2].BrokenBy != "" {
		t.Errorf("BrokenBy = %q, %q, %q, want the pass at the enforced gate only",
			got[0].BrokenBy, got[1].BrokenBy, got[2].BrokenBy)
	}
}

// TestPassableKind checks the kinds of refusal that a pass can lift, alone.
func TestPassableKind(t *testing.T) {
	t.Parallel()

	for kind, want := range map[error]bool{
		ErrRuleFailed: true, ErrNoAnswer: true,
		ErrUnavailable: false, ErrDenied: false, ErrLimited: false, ErrFinal: false, ErrInvalid: false,
	} {
		if got := passableKind(kind); got != want {
			t.Errorf("passableKind(%v) = %v, want %v", kind, got, want)
		}
	}
}

// TestPassKeyNeedsAStableID gives the key of a pass a unit with no stable ID
// directly, because the read of the unit refuses such a unit before.
func TestPassKeyNeedsAStableID(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	if _, err = NewBreakGlassKey("prn-alice", unit, OperationApply); !errors.Is(err, ErrInvalid) {
		t.Errorf("NewBreakGlassKey with no stable ID = %v, want ErrInvalid", err)
	}

	if _, err = NewBreakGlassKey("prn-alice", unit.WithUnitID("ws-1"), OperationApply); err != nil {
		t.Errorf("NewBreakGlassKey with a stable ID = %v, want nil", err)
	}
}
