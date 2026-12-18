package trigger_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// errLimitsDown is a failed read of the trigger limits.
var errLimitsDown = errors.New("limit read down")

// full gives a usage where the unit and the source are at their limits.
func full() trigger.LimitUsage {
	return trigger.LimitUsage{UnitLimit: 2, UnitCount: 2, SourceLimit: 3, SourceCount: 3}
}

// TestCheckLimits checks the decision that the service and the HTTP adapter
// share: which save takes a new slot, and when a slot is over a limit.
func TestCheckLimits(t *testing.T) {
	t.Parallel()

	fresh := schedule("t", trigger.Frequency{Preset: "daily", Cron: ""})
	follower := follows("f", "b", "a")
	moved := follows("f", "b", "c")
	room := trigger.LimitUsage{UnitLimit: 2, UnitCount: 1, SourceLimit: 3, SourceCount: 2}

	for _, tc := range []struct {
		name      string
		usage     trigger.LimitUsage
		save      trigger.Trigger
		old       *trigger.Trigger
		followers bool
		limit     int
		other     bool
	}{
		{"new trigger with room", room, fresh, nil, false, 0, false},
		{"new trigger at the unit limit", full(), fresh, nil, false, 2, false},
		{"new trigger above a lowered unit limit", lowered(), fresh, nil, false, 1, false},
		{"edit at the unit limit takes no slot", full(), fresh, &fresh, false, 0, false},
		{"new follower at the source limit", room2(), follower, nil, true, 3, false},
		{"kept source at the source limit takes no slot", full(), follower, &follower, false, 0, false},
		{"moved follower at the source limit", full(), follower, &moved, true, 3, false},
		{"zero unit limit", bad(func(u *trigger.LimitUsage) { u.UnitLimit = 0 }), fresh, nil, false, 0, true},
		{"negative source limit", bad(func(u *trigger.LimitUsage) { u.SourceLimit = -1 }), fresh, nil, false, 0, true},
		{"negative unit count", bad(func(u *trigger.LimitUsage) { u.UnitCount = -1 }), fresh, &fresh, false, 0, true},
		{"negative source count", bad(func(u *trigger.LimitUsage) { u.SourceCount = -5 }), follower, nil, false, 0, true},
	} {
		err := trigger.CheckLimits(tc.usage, &tc.save, tc.old)
		limitErr, isLimit := errors.AsType[*trigger.LimitError](err)

		switch {
		case tc.other:
			if err == nil || isLimit {
				t.Errorf("%s: %v, want an error that is no limit error", tc.name, err)
			}
		case tc.limit == 0:
			if err != nil {
				t.Errorf("%s: %v, want nil", tc.name, err)
			}
		case !isLimit || limitErr.Followers != tc.followers || limitErr.Limit != tc.limit ||
			!errors.Is(err, trigger.ErrInvalid):
			t.Errorf("%s: %v, want a limit error with followers %v and limit %d", tc.name, err, tc.followers,
				tc.limit)
		default:
		}
	}
}

func lowered() trigger.LimitUsage {
	return trigger.LimitUsage{UnitLimit: 1, UnitCount: 4, SourceLimit: 3, SourceCount: 0}
}

func room2() trigger.LimitUsage {
	return trigger.LimitUsage{UnitLimit: 2, UnitCount: 0, SourceLimit: 3, SourceCount: 3}
}

func bad(change func(*trigger.LimitUsage)) trigger.LimitUsage {
	u := trigger.LimitUsage{UnitLimit: 2, UnitCount: 0, SourceLimit: 3, SourceCount: 0}
	change(&u)

	return u
}

// aboveLimit is one save above a limit that the manager must refuse.
type aboveLimit struct {
	name      string
	in        trigger.SaveInput
	usage     trigger.LimitUsage
	replace   bool
	followers bool
	limit     int
	source    graph.Unit
}

// TestManagerRefusesSaveAboveLimit sends each save that is above a limit
// straight to the manager. The fake store has no limits and the HTTP adapter
// is not there, so only the check of the manager can refuse the save.
func TestManagerRefusesSaveAboveLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []aboveLimit{
		{"create at the unit limit", scheduleInput("b"), full(), false, false, 2, noSource()},
		{"create a follower at the source limit", followsInput("b", "a"), room2(), false, true, 3, unit("a")},
		{"move a follower to a source at its limit", followsInput("b", "a"), full(), true, true, 3, unit("a")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newManagerRig(t)
			err := saveAboveLimit(t, r, &tc)

			limitErr, ok := errors.AsType[*trigger.LimitError](err)
			if !ok || limitErr.Followers != tc.followers || limitErr.Limit != tc.limit {
				t.Fatalf("save = %v, want a limit error with followers %v and limit %d", err, tc.followers, tc.limit)
			}

			r.limits.mu.Lock()
			gotUnit, gotSource := r.limits.unit, r.limits.source
			r.limits.mu.Unlock()

			if gotUnit != unit("b") || gotSource != tc.source {
				t.Fatalf("read the limits of %v and %v, want %v and %v", gotUnit, gotSource, unit("b"), tc.source)
			}
		})
	}
}

// saveAboveLimit runs the save of tc on r, with a first save before a
// replace, and checks that the refused save writes nothing.
func saveAboveLimit(t *testing.T, r *managerRig, tc *aboveLimit) error {
	t.Helper()

	var id trigger.ID

	if tc.replace {
		first, err := r.m.Create(t.Context(), person(ada), reqInfo(), followsInput("b", "c"))
		if err != nil {
			t.Fatalf("Create = %v", err)
		}

		id = first.ID
	}

	r.limits.set(tc.usage, nil)
	before := len(r.store.calls)

	var err error
	if tc.replace {
		_, err = r.m.Replace(t.Context(), person(ada), reqInfo(), id, tc.in)
	} else {
		_, err = r.m.Create(t.Context(), person(ada), reqInfo(), tc.in)
	}

	if len(r.store.calls) != before {
		t.Fatal("the store got a write after the refusal")
	}

	return err
}

// TestManagerLimitReadFailsClosed checks that a failed read of the limits,
// and a read that gives no usable limit, refuse the save with no write.
func TestManagerLimitReadFailsClosed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		usage trigger.LimitUsage
		err   error
	}{
		{"read error", trigger.LimitUsage{UnitLimit: 0, UnitCount: 0, SourceLimit: 0, SourceCount: 0}, errLimitsDown},
		{"limit that is not positive", bad(func(u *trigger.LimitUsage) { u.UnitLimit = 0 }), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newManagerRig(t)
			r.limits.set(tc.usage, tc.err)

			_, err := r.m.Create(t.Context(), person(ada), reqInfo(), scheduleInput("b"))
			if err == nil {
				t.Fatal("Create passed, want a refusal")
			}

			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("Create = %v, want %v", err, tc.err)
			}

			if len(r.store.calls) != 0 {
				t.Fatal("the store got a write after a failed read")
			}
		})
	}
}

func noSource() graph.Unit {
	return graph.Unit{Namespace: "", Tool: "", ID: ""}
}
