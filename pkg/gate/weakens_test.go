package gate_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
)

func auto(condition string) gate.OwnershipEntry {
	return gate.OwnershipEntry{If: condition, Result: gate.ResultAuto}
}

func never(condition string) gate.OwnershipEntry {
	return gate.OwnershipEntry{If: condition, Result: gate.ResultNever}
}

// storedRule returns a rule as the store holds it, with the stable IDs of its
// approvers.
func storedRule(when ...gate.OwnershipEntry) gate.OwnershipRule {
	r := ownershipRule(when...)
	r.Count, r.Paths = 2, []string{"modules/net/**", "modules/dns/**"}
	r.FreshAuth = gate.FreshAuth{Set: true, Seconds: 300}
	r.Approvers = gate.Approvers{
		MachineIDs: nil, HumansOnly: false,
		Groups: []string{"net", "sec"}, GroupIDs: []string{"id-net", "id-sec"},
		Users: []string{"alice"}, UserIDs: []string{"id-alice"}, UnitOwners: false,
	}

	return r
}

// TestOwnershipWeaken proves for each field of a rule in evaluate mode whether a
// change of it needs a fresh authentication.
func TestOwnershipWeaken(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		edit   func(r *gate.OwnershipRule)
		weaker bool
	}{
		"no change":     {func(*gate.OwnershipRule) {}, false},
		"higher count":  {func(r *gate.OwnershipRule) { r.Count = 3 }, false},
		"lower count":   {func(r *gate.OwnershipRule) { r.Count = 1 }, true},
		"short window":  {func(r *gate.OwnershipRule) { r.FreshAuth.Seconds = 60 }, false},
		"window of 0":   {func(r *gate.OwnershipRule) { r.FreshAuth.Seconds = 0 }, false},
		"long window":   {func(r *gate.OwnershipRule) { r.FreshAuth.Seconds = 301 }, true},
		"no window":     {func(r *gate.OwnershipRule) { r.FreshAuth = gate.NoFreshAuth() }, true},
		"paths reorder": {func(r *gate.OwnershipRule) { slices.Reverse(r.Paths) }, false},
		"path added":    {func(r *gate.OwnershipRule) { r.Paths = append(r.Paths, "a") }, true},
		"path removed":  {func(r *gate.OwnershipRule) { r.Paths = r.Paths[:1] }, true},
		"no paths":      {func(r *gate.OwnershipRule) { r.Paths = nil }, true},
		"group renamed": {func(r *gate.OwnershipRule) { r.Approvers.Groups[0] = "network" }, false},
		"group added": {func(r *gate.OwnershipRule) {
			r.Approvers.Groups = append(r.Approvers.Groups, "ops")
			r.Approvers.GroupIDs = append(r.Approvers.GroupIDs, "id-ops")
		}, true},
		"group removed": {func(r *gate.OwnershipRule) {
			r.Approvers.Groups, r.Approvers.GroupIDs = r.Approvers.Groups[:1], r.Approvers.GroupIDs[:1]
		}, true},
		"same name, other group": {func(r *gate.OwnershipRule) { r.Approvers.GroupIDs[0] = "id-other" }, true},
		"group with no ID":       {func(r *gate.OwnershipRule) { r.Approvers.GroupIDs = nil }, true},
		"user removed":           {func(r *gate.OwnershipRule) { r.Approvers.Users, r.Approvers.UserIDs = nil, nil }, true},
		"user replaced":          {func(r *gate.OwnershipRule) { r.Approvers.UserIDs[0] = "id-bob" }, true},
		"unit owners":            {func(r *gate.OwnershipRule) { r.Approvers.UnitOwners = true }, true},
	} {
		next := storedRule()
		tt.edit(&next)

		step := gate.OwnershipChangeStepForTest(storedRule(), next)
		if step.Weaker != tt.weaker || step.Needed() != tt.weaker || step.Enforced || len(step.Auto) != 0 {
			t.Errorf("%s: step = %+v, want weaker %v only", name, step, tt.weaker)
		}
	}
}

// TestOwnershipWeakenMachines checks membership by stable ID, regardless of order.
func TestOwnershipWeakenMachines(t *testing.T) {
	t.Parallel()

	stored := storedRule()
	stored.FreshAuth = gate.NoFreshAuth()
	stored.Approvers.MachineIDs = []string{"prn-a", "prn-b"}
	humans := stored
	humans.Approvers.HumansOnly = true
	if step := gate.OwnershipChangeStepForTest(humans, stored); !step.Weaker || !step.Needed() {
		t.Errorf("allow machines again: step = %+v, want fresh authentication", step)
	}

	for name, tt := range map[string]struct {
		ids    []string
		weaker bool
	}{
		"added":     {[]string{"prn-a", "prn-b", "prn-c"}, true},
		"removed":   {[]string{"prn-a"}, true},
		"cleared":   {nil, true},
		"replaced":  {[]string{"prn-a", "prn-c"}, true},
		"reordered": {[]string{"prn-b", "prn-a"}, false},
	} {
		next := stored
		next.Approvers.MachineIDs = tt.ids

		step := gate.OwnershipChangeStepForTest(stored, next)
		if step.Weaker != tt.weaker || step.Needed() != tt.weaker {
			t.Errorf("%s: step = %+v, want weaker %v", name, step, tt.weaker)
		}
	}
}

// TestOwnershipWeakenMode proves that the stored mode and the new mode each ask
// for the step, that a create in enforce mode does not, and that a delete does.
func TestOwnershipWeakenMode(t *testing.T) {
	t.Parallel()

	evaluate, enforce, unknown := storedRule(), storedRule(), storedRule()
	enforce.Mode, unknown.Mode = gate.ModeEnforce, "warn"

	for name, tt := range map[string]struct {
		step             gate.OwnershipStep
		enforced, weaker bool
	}{
		"evaluate to evaluate":   {gate.OwnershipChangeStepForTest(evaluate, evaluate), false, false},
		"evaluate to enforce":    {gate.OwnershipChangeStepForTest(evaluate, enforce), true, false},
		"enforce to enforce":     {gate.OwnershipChangeStepForTest(enforce, enforce), true, false},
		"enforce to evaluate":    {gate.OwnershipChangeStepForTest(enforce, evaluate), true, true},
		"unknown to evaluate":    {gate.OwnershipChangeStepForTest(unknown, evaluate), true, true},
		"create in enforce mode": {gate.OwnershipCreateStepForTest(enforce), false, false},
		"delete in evaluate":     {gate.OwnershipDeleteStepForTest(evaluate), false, true},
		"delete in enforce":      {gate.OwnershipDeleteStepForTest(enforce), true, true},
	} {
		if tt.step.Enforced != tt.enforced || tt.step.Weaker != tt.weaker ||
			tt.step.Needed() != (tt.enforced || tt.weaker) {
			t.Errorf("%s: step = %+v, want enforced %v, weaker %v", name, tt.step, tt.enforced, tt.weaker)
		}
	}
}

// TestOwnershipAutoEntries proves which entries a write adds or changes. Any
// change before an auto entry changes the entry.
func TestOwnershipAutoEntries(t *testing.T) {
	t.Parallel()

	stored := []gate.OwnershipEntry{never("a"), auto("b"), never("c")}

	for name, tt := range map[string]struct {
		next []gate.OwnershipEntry
		want []int
	}{
		"no change":                  {stored, nil},
		"never added at the end":     {append(slices.Clone(stored), never("d")), nil},
		"never changed after auto":   {[]gate.OwnershipEntry{never("a"), auto("b"), never("x")}, nil},
		"never removed after auto":   {stored[:2], nil},
		"auto removed":               {[]gate.OwnershipEntry{never("a"), never("c")}, nil},
		"auto to never":              {[]gate.OwnershipEntry{never("a"), never("b"), never("c")}, nil},
		"no entries":                 {nil, nil},
		"auto added at the end":      {append(slices.Clone(stored), auto("d")), []int{3}},
		"condition of auto changed":  {[]gate.OwnershipEntry{never("a"), auto("x"), never("c")}, []int{1}},
		"never to auto":              {[]gate.OwnershipEntry{never("a"), auto("b"), auto("c")}, []int{2}},
		"auto above never":           {[]gate.OwnershipEntry{auto("b"), never("a"), never("c")}, []int{0}},
		"never before auto removed":  {[]gate.OwnershipEntry{auto("b"), never("c")}, []int{0}},
		"never before auto narrower": {[]gate.OwnershipEntry{never("a && x"), auto("b"), never("c")}, []int{1}},
		"never added before auto":    {[]gate.OwnershipEntry{never("a"), never("x"), auto("b"), never("c")}, []int{2}},
		"unknown result counts":      {append(slices.Clone(stored), gate.OwnershipEntry{If: "d", Result: "x"}), []int{3}},
	} {
		step := gate.OwnershipChangeStepForTest(storedRule(stored...), storedRule(tt.next...))
		if !slices.Equal(step.Auto, tt.want) || step.Needed() != (len(tt.want) > 0) {
			t.Errorf("%s: step = %+v, want the entries %v only", name, step, tt.want)
		}
	}

	got := gate.OwnershipCreateStepForTest(storedRule(stored...))
	if !slices.Equal(got.Auto, []int{1}) || !got.Needed() {
		t.Errorf("the step of a create = %+v, want the entry 1", got)
	}

	if got := gate.OwnershipCreateStepForTest(storedRule(never("a"))); got.Needed() {
		t.Errorf("the step of a create with never entries = %+v, want none", got)
	}
}

// TestOwnershipWeakenNoIDs proves that two lists of approvers with no stable ID
// are never the same list: the names alone do not say who can approve.
func TestOwnershipWeakenNoIDs(t *testing.T) {
	t.Parallel()

	r := storedRule()
	r.Approvers.GroupIDs, r.Approvers.UserIDs = nil, nil

	if step := gate.OwnershipChangeStepForTest(r, r); !step.Weaker {
		t.Errorf("step = %+v, want a write that can be weaker", step)
	}
}
