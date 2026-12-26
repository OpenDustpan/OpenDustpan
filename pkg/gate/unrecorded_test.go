package gate_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/gate"
)

// closingStore is a gate store that is lost after the guard read the
// configuration, so the guard decides and cannot write its decision record.
type closingStore struct{ *sqlite.Store }

func (s closingStore) Snapshot(ctx context.Context, scopes []gate.Scope) (gate.Config, error) {
	cfg, err := s.Store.Snapshot(ctx, scopes)

	return cfg, errors.Join(err, s.Close())
}

// TestGuardStateWriteKeepsTheRefusalOfALostRecord checks that a lost decision
// record does not hide the refusal of a gate, and that the class of the error
// stays the lost record. A write that no gate refuses has no refusal to keep.
func TestGuardStateWriteKeepsTheRefusalOfALostRecord(t *testing.T) {
	t.Parallel()

	for _, denies := range []bool{true, false} {
		e := newWrappedSWEnv(t, swUnits{collections: nil, labels: nil}, nil, func(st *sqlite.Store) gate.Store {
			return closingStore{Store: st}
		})

		if denies {
			e.putGate(t, newSWGate(atUnit, "g1", "", gate.OutcomeDeny, "no writes"))
		}

		// A break-glass account skips the access limits, so the gates read the
		// configuration after the read of the fence.
		_, err := e.svc.GuardStateWrite(t.Context(), swWrite(t, "glass", "web", gate.OperationUnlockedWrite))
		if code, _ := gate.Code(err); code != "gate.unavailable" || errors.Is(err, gate.ErrDenied) {
			t.Fatalf("denies %t: GuardStateWrite = %v with the code %q, want only the lost record", denies, err, code)
		}

		unrecorded, ok := errors.AsType[*gate.UnrecordedRefusalError](err)
		if ok != denies {
			t.Fatalf("denies %t: the error keeps a refusal = %t", denies, ok)
		}

		if ok && !errors.Is(unrecorded.Refusal, gate.ErrDenied) {
			t.Fatalf("kept refusal = %v, want the denial", unrecorded.Refusal)
		}
	}
}
