package trigger_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/testutil/schedulepools"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// TestSaverOKFollowsTheSourceRead saves b follows a as ada, then takes away
// grants of ada. SaverOK reports false, so the trigger needs a new save, when
// ada loses unit:read on the source or an action on the unit.
func TestSaverOKFollowsTheSourceRead(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		revoke string
		wantOK bool
		// refusals is how many a start leaves.
		refusals int
	}{
		{name: "every grant kept", revoke: "", wantOK: true, refusals: 0},
		{name: "no read on the source", revoke: ada + " " + string(identity.ActionUnitRead) + " a", wantOK: false, refusals: 1},
		{name: "no start action on the unit", revoke: ada + " " + string(trigger.StartAction) + " b", wantOK: false, refusals: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r, a, u := newResolver(), newAuthz(), newUnits()
			r.people[ada] = person(ada)
			a.grant(ada, "b", trigger.SettingsAction, trigger.StartAction, identity.ActionUnitRead)
			a.grant(ada, "a", identity.ActionUnitRead)

			savers, err := trigger.NewSaverCheck(trigger.SaverCheckConfig{Resolver: r, Authorizer: a, Units: u})
			if err != nil {
				t.Fatalf("NewSaverCheck = %v", err)
			}

			m, err := trigger.NewManager(trigger.ManagerConfig{
				Pools:   schedulepools.New(),
				Records: nil, Tokens: nil,
				Store:      newStore(),
				Dispatcher: newDispatcher(),
				Authorizer: a,
				Savers:     savers,
				Units:      u,
				Fences:     newFences(),
				Limits:     newLimits(),
				Now:        func() time.Time { return time.UnixMilli(1_800_000_000_000).UTC() },
				NewID:      func() trigger.ID { return "trg-1" },
			})
			if err != nil {
				t.Fatalf("NewManager = %v", err)
			}

			saved, err := m.Create(t.Context(), person(ada), reqInfo(), followsInput("b", "a"))
			if err != nil {
				t.Fatalf("Create = %v", err)
			}

			delete(a.allow, tc.revoke)

			if got := m.SaverOK(t.Context(), &saved); got != tc.wantOK {
				t.Errorf("SaverOK = %t, want %t", got, tc.wantOK)
			}

			wantOnlyTheStartRefused(t, a, savers, saved, tc.refusals)
		})
	}
}

// wantOnlyTheStartRefused checks that SaverOK, which ran before, left no refusal of
// the saver, and that a start of a trigger that needs a new save leaves one.
func wantOnlyTheStartRefused(t *testing.T, a *fakeAuthz, c trigger.SaverCheck, saved trigger.Trigger, refusals int) {
	t.Helper()

	if len(a.refused) != 0 {
		t.Errorf("refusals after SaverOK = %q, want none", a.refused)
	}

	err := c.CheckStart(t.Context(), saved)
	if (err == nil) != (refusals == 0) || len(a.refused) != refusals {
		t.Errorf("CheckStart = %v with the refusals %q, want %d", err, a.refused, refusals)
	}
}
