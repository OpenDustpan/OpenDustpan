package jobgate_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/jobgate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// constError is a static error for the failure of a port in a test.
type constError string

func (e constError) Error() string { return string(e) }

const errBoom = constError("boom")

// source answers Snapshot with cfg and records the scopes it was asked for.
type source struct {
	cfg    gate.Config
	err    error
	scopes []gate.Scope
	calls  int
}

func (s *source) Snapshot(_ context.Context, scopes []gate.Scope) (gate.Config, error) {
	s.calls++
	s.scopes = scopes

	return s.cfg, s.err
}

// withDefaults returns a source that holds defaults.
func withDefaults(defaults ...gate.ApprovalDefault) *source {
	return &source{
		cfg: gate.Config{
			Gates: nil, AccessLimits: nil, ApprovalRules: nil, OwnershipRules: nil, PathSets: nil,
			ApprovalDefaults: defaults, CarryOver: nil,
		},
		err: nil, scopes: nil, calls: 0,
	}
}

// failingSource returns a source whose Snapshot fails with err.
func failingSource(err error) *source {
	s := withDefaults()
	s.err = err

	return s
}

// members puts every unit in the collection col, or in none for "".
type members struct {
	col collection.Name
	err error
}

func inCollection(col collection.Name) members { return members{col: col, err: nil} }

func failingMembers(err error) members { return members{col: "", err: err} }

func (m members) Collection(context.Context, identity.Object) (collection.Name, error) {
	if m.err != nil {
		return "", m.err
	}

	if m.col == "" {
		return "", gate.ErrNotFound
	}

	return m.col, nil
}

func unit(t *testing.T) identity.Object {
	t.Helper()

	u, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	return u
}

func input(t *testing.T, executor job.ExecutorKind, op job.Operation) job.DecisionInput {
	t.Helper()

	return job.DecisionInput{
		Principal: identity.Principal{
			TemporaryAdministrator: false, TemporaryExpiresAt: zeroTime(), Subject: "bo", DisplayName: "Bo",
			Admin: false, TokenID: "", TokenExpiresAt: zeroTime(), Kind: "", Credential: "", JobID: "",
		},
		Agent: "", AgentMode: "", Source: job.SourceAPI, Keys: nil,
		Spec: job.Spec{
			Unit: unit(t), Operation: op, Purpose: "", Executor: executor, Location: job.Location{
				Connection: "", Repository: "", Ref: "", Directory: "", Revision: "",
			},
			LocationSource: "",
			Steps:          nil, Pool: "", Profiles: nil, Edits: nil, Delivery: "",
			Defaulted:    nil,
			RefProtected: false,
		},
	}
}

// def returns an approval default of scope with count and groups.
func def(scope gate.Scope, count int, groups ...string) gate.ApprovalDefault {
	ids := make([]string, len(groups))
	for i, g := range groups {
		ids[i] = "id-" + g
	}

	return gate.ApprovalDefault{
		Scope:     scope,
		Version:   1,
		Count:     count,
		FreshAuth: gate.NoFreshAuth(),
		Approvers: gate.Approvers{
			Groups:     groups,
			GroupIDs:   ids,
			Users:      nil,
			UnitOwners: false,
			UserIDs:    nil, MachineIDs: nil, HumansOnly: false,
		},
		Unless: "",
		Reads:  nil,
	}
}

func newDecider(t *testing.T, src *source, m members) *jobgate.Decider {
	t.Helper()

	d, err := jobgate.New(jobgate.Config{Config: src, Members: m})
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	return d
}

func nsScope() gate.Scope { return gate.NamespaceScope("acme") }

func colScope() gate.Scope { return gate.CollectionScope("acme", "prod") }

func unitScope(t *testing.T) gate.Scope {
	t.Helper()

	s, err := gate.UnitScope("acme", "pulumi", "web/prod")
	if err != nil {
		t.Fatalf("unit scope: %v", err)
	}

	return s
}

// TestDecideWithNoDefaultNeedsNoApproval proves the opt-in: with no default
// set, a start is allowed and no phase gets a gate.
func TestDecideWithNoDefaultNeedsNoApproval(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		exec job.ExecutorKind
		op   job.Operation
	}{
		{"runner apply", job.ExecutorRunner, job.OperationApply},
		{"runner destroy", job.ExecutorRunner, job.OperationDestroy},
		{"write-back apply", job.ExecutorWriteBack, job.OperationApply},
	}

	for _, tt := range tests {
		d := newDecider(t, withDefaults(), inCollection(""))

		got, err := d.Decide(t.Context(), input(t, tt.exec, tt.op))
		if err != nil || !got.Allow || len(got.Gates) != 0 {
			t.Fatalf("%s: Decide() = %+v, %v; want allow with no gate", tt.name, got, err)
		}
	}
}

// gateCase is one case of TestDecideGatesTheApplyPhase.
type gateCase struct {
	name     string
	exec     job.ExecutorKind
	op       job.Operation
	defaults []gate.ApprovalDefault
	kind     job.PhaseKind
	count    int
	groups   int
	bind     bool
}

// TestDecideGatesTheApplyPhase proves that a default gives the phase that
// changes a gate with its count, and leaves the plan phase open.
func TestDecideGatesTheApplyPhase(t *testing.T) {
	t.Parallel()

	run, wb := job.ExecutorRunner, job.ExecutorWriteBack
	apply, destroy, refresh := job.OperationApply, job.OperationDestroy, job.OperationRefresh

	tests := []gateCase{
		{"namespace default", run, apply, []gate.ApprovalDefault{def(nsScope(), 2)}, job.PhaseApply, 2, 0, true},
		{"destroy is gated too", run, destroy, []gate.ApprovalDefault{def(nsScope(), 1)}, job.PhaseApply, 1, 0, true},
		{
			"refresh has no plan to bind",
			run,
			refresh,
			[]gate.ApprovalDefault{def(nsScope(), 1)},
			job.PhaseApply,
			1,
			0,
			false,
		},
		{"write-back deliver", wb, apply, []gate.ApprovalDefault{def(nsScope(), 1)}, job.PhaseDeliver, 1, 0, false},
		{
			"strictest of three scopes", run, apply,
			[]gate.ApprovalDefault{def(nsScope(), 3), def(colScope(), 1), def(unitScope(t), 2)},
			job.PhaseApply, 3, 0, true,
		},
		{
			"a narrower default raises", run, apply,
			[]gate.ApprovalDefault{def(nsScope(), 1), def(colScope(), 4)},
			job.PhaseApply, 4, 0, true,
		},
		{
			"one named group",
			run,
			apply,
			[]gate.ApprovalDefault{def(nsScope(), 2, "platform")},
			job.PhaseApply,
			2,
			1,
			true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkGate(t, tt)
		})
	}
}

func checkGate(t *testing.T, tt gateCase) {
	t.Helper()

	d := newDecider(t, withDefaults(tt.defaults...), inCollection("prod"))

	got, err := d.Decide(t.Context(), input(t, tt.exec, tt.op))
	if err != nil || !got.Allow {
		t.Fatalf("Decide() = %+v, %v; want allow", got, err)
	}

	if len(got.Gates) != 1 || len(got.Gates[tt.kind]) != 1 {
		t.Fatalf("gates = %+v, want one gate for %s", got.Gates, tt.kind)
	}

	g := got.Gates[tt.kind][0]
	if g.Type != job.GateApproval || g.Approvals != tt.count || g.AllowSelf || g.BindPlan != tt.bind ||
		len(g.Groups) != tt.groups {
		t.Fatalf("gate of %s = %+v, want %d approvals, %d groups, bind %t, no self approval", tt.kind, g,
			tt.count, tt.groups, tt.bind)
	}

	if g.Timeout != gate.DefaultApprovalWait {
		t.Fatalf("timeout = %s, want %s", g.Timeout, gate.DefaultApprovalWait)
	}
}

// TestDecideNamesTheGroupsAndNeverCountsTheAuthor proves that the gate lists
// the groups of the default by name, and that the author never counts as an
// approver, also when the author is in an approver group: the default sets no
// way to let the author approve.
func TestDecideNamesTheGroupsAndNeverCountsTheAuthor(t *testing.T) {
	t.Parallel()

	d := newDecider(t, withDefaults(def(nsScope(), 2, "platform", "bo-team")), inCollection("prod"))
	in := input(t, job.ExecutorRunner, job.OperationApply)

	got, err := d.Decide(t.Context(), in)
	if err != nil || !got.Allow {
		t.Fatalf("Decide() = %+v, %v; want allow", got, err)
	}

	if len(got.Gates[job.PhaseApply]) != 1 {
		t.Fatalf("gates = %+v, want one gate on the apply phase", got.Gates)
	}

	g := got.Gates[job.PhaseApply][0]

	if !slices.Equal(g.Groups, []string{"platform", "bo-team"}) {
		t.Fatalf("groups = %v, want [platform bo-team]", g.Groups)
	}

	if !slices.Equal(g.GroupIDs, []string{"id-platform", "id-bo-team"}) {
		t.Fatalf(
			"group IDs = %v, want [id-platform id-bo-team]: the gate keeps the IDs, not only the names",
			g.GroupIDs,
		)
	}

	if g.AllowSelf {
		t.Fatalf("gate = %+v, want no self approval for %s", g, in.Principal.Subject)
	}
}

func TestDecideCopiesUsersAndIDs(t *testing.T) {
	t.Parallel()

	ns := def(nsScope(), 1, "platform")
	ns.Approvers.Users = []string{"bo", "carol"}
	ns.Approvers.UserIDs = []string{"prn-bo", "prn-carol"}
	d := newDecider(t, withDefaults(ns), inCollection("prod"))

	got, err := d.Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationApply))
	if err != nil || !got.Allow || len(got.Gates[job.PhaseApply]) != 1 {
		t.Fatalf("Decide = %+v, %v, want one gate on the apply phase", got, err)
	}

	ns.Approvers.Users[0], ns.Approvers.UserIDs[0] = "changed", "changed"
	g := got.Gates[job.PhaseApply][0]

	if !slices.Equal(g.Users, []string{"bo", "carol"}) || !slices.Equal(g.UserIDs, []string{"prn-bo", "prn-carol"}) ||
		!slices.Equal(g.GroupIDs, []string{"id-platform"}) {
		t.Fatalf("gate = %+v, want both users with their original IDs and the group", g)
	}
}

// TestDecideKeepsTheWindowOfEachRequirement proves that each gate gets the
// window of its own requirement, and never the one of another requirement.
func TestDecideKeepsTheWindowOfEachRequirement(t *testing.T) {
	t.Parallel()

	ns, col := def(nsScope(), 2, "platform"), def(colScope(), 1, "dba")
	ns.FreshAuth = gate.FreshAuth{Set: true, Seconds: 300}

	got, err := newDecider(t, withDefaults(ns, col), inCollection("prod")).
		Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationApply))
	if err != nil || !got.Allow || len(got.Gates[job.PhaseApply]) != 2 {
		t.Fatalf("Decide = %+v, %v, want two gates on the apply phase", got, err)
	}

	want := map[string]gate.FreshAuth{
		string(gate.ScopedDefaultRequirement(nsScope())):  ns.FreshAuth,
		string(gate.ScopedDefaultRequirement(colScope())): gate.NoFreshAuth(),
	}
	for _, g := range got.Gates[job.PhaseApply] {
		if w, ok := want[g.Name]; !ok || g.FreshAuth != w {
			t.Errorf("gate %s has the window %+v, want %+v", g.Name, g.FreshAuth, w)
		}
	}
}

func TestDecideRefusesIncompleteUserIDs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		ids  []string
	}{
		{"fewer IDs", []string{"prn-bo"}},
		{"extra ID", []string{"prn-bo", "prn-carol", "prn-dave"}},
		{"empty ID", []string{"prn-bo", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ns := def(nsScope(), 1)
			ns.Approvers.Users, ns.Approvers.UserIDs = []string{"bo", "carol"}, tc.ids
			d := newDecider(t, withDefaults(ns), inCollection("prod"))

			got, err := d.Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationApply))
			if !errors.Is(err, gate.ErrUnavailable) || got.Allow || len(got.Gates) != 0 {
				t.Fatalf("Decide = %+v, %v, want a refusal with ErrUnavailable", got, err)
			}
		})
	}
}

// TestDecideRefusesGroupsWithoutIDs proves that a default that names groups
// and holds no group IDs, as a default saved before the IDs existed, makes the
// start fail: the gate never falls back to the group names.
func TestDecideRefusesGroupsWithoutIDs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		ids  []string
		want error
	}{
		{"no IDs", nil, gate.ErrUnavailable},
		// Defense in depth: the validation of the default refuses this too.
		{"fewer IDs than names", []string{"id-platform"}, gate.ErrInvalid},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d0 := def(nsScope(), 2, "platform", "bo-team")
			d0.Approvers.GroupIDs = tt.ids

			d := newDecider(t, withDefaults(d0), inCollection("prod"))

			got, err := d.Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationApply))
			if !errors.Is(err, tt.want) || got.Allow {
				t.Fatalf("Decide() = %+v, %v; want %v and no allow", got, err, tt.want)
			}
		})
	}
}

// TestDecideReadsTheChainOfTheUnit proves that the decider asks for the
// installation, the namespace, the collection and the unit, and for no
// collection scope when the unit is in none.
func TestDecideReadsTheChainOfTheUnit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		col  collection.Name
		want int
	}{
		{"unit in a collection", "prod", 4},
		{"unit in no collection", "", 3},
	}

	for _, tt := range tests {
		src := withDefaults()
		d := newDecider(t, src, inCollection(tt.col))

		if _, err := d.Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationApply)); err != nil {
			t.Fatalf("%s: Decide() = %v", tt.name, err)
		}

		if len(src.scopes) != tt.want || src.scopes[1] != nsScope() {
			t.Fatalf("%s: scopes = %v, want %d with the namespace second", tt.name, src.scopes, tt.want)
		}
	}
}

// TestDecideIgnoresADefaultOutsideTheChain proves that a default of another
// namespace, which a source returned by mistake, adds no requirement.
func TestDecideIgnoresADefaultOutsideTheChain(t *testing.T) {
	t.Parallel()

	src := withDefaults(def(gate.NamespaceScope("beta"), 9), def(gate.CollectionScope("acme", "dev"), 9))
	d := newDecider(t, src, inCollection("prod"))

	got, err := d.Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationApply))
	if err != nil || len(got.Gates) != 0 {
		t.Fatalf("Decide() = %+v, %v; want no gate", got, err)
	}
}

// TestDecideAPlanReadsNothing proves that a job that only plans needs no
// approval and never reads the store.
func TestDecideAPlanReadsNothing(t *testing.T) {
	t.Parallel()

	src := withDefaults(def(nsScope(), 5))
	d := newDecider(t, src, inCollection(""))

	got, err := d.Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationPlan))
	if err != nil || !got.Allow || len(got.Gates) != 0 || src.calls != 0 {
		t.Fatalf("Decide(plan) = %+v, %v after %d reads; want allow, no gate and no read", got, err, src.calls)
	}
}

// TestDecideADriftCheckNeedsNoApproval proves that a drift check has no gate,
// also when a default asks for approvals and the start comes from a schedule:
// a drift check has the plan phase alone and changes nothing, so the decider
// reads no default for it.
func TestDecideADriftCheckNeedsNoApproval(t *testing.T) {
	t.Parallel()

	for _, source := range []job.SourceKind{job.SourceAPI, job.SourceSchedule, job.SourceTrigger} {
		src := withDefaults(def(nsScope(), 5), def(colScope(), 2), def(unitScope(t), 3))
		d := newDecider(t, src, inCollection("prod"))

		in := input(t, job.ExecutorRunner, job.OperationRefresh)
		in.Spec.Purpose, in.Source = job.PurposeDriftCheck, source

		got, err := d.Decide(t.Context(), in)
		if err != nil || !got.Allow || len(got.Gates) != 0 || src.calls != 0 {
			t.Fatalf("Decide(drift check from %s) = %+v, %v after %d reads; want allow, no gate and no read", source,
				got, err, src.calls)
		}
	}

	// The same refresh with no purpose writes state, so the default gates it.
	src := withDefaults(def(nsScope(), 2))
	d := newDecider(t, src, inCollection(""))

	got, err := d.Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationRefresh))
	if err != nil || len(got.Gates) != 1 {
		t.Fatalf("Decide(refresh) = %+v, %v; want one gate on the apply phase", got, err)
	}
}

// TestDecideFailsClosed proves that defaults which a job cannot enforce make
// the start fail with ErrUnavailable, and that a stored default which is not
// valid fails with ErrInvalid. No case returns a decision that allows.
func TestDecideFailsClosed(t *testing.T) {
	t.Parallel()

	users := def(nsScope(), 1)
	users.Approvers.Users = []string{"bo"}

	fresh := def(nsScope(), 1)
	fresh.FreshAuth = gate.FreshAuth{Set: true, Seconds: 0}

	unless := def(nsScope(), 1)
	unless.Unless = "true"

	colUsers := def(colScope(), 1, "dba")
	colUsers.Approvers.Users = []string{"bo"}

	colFresh := def(colScope(), 1, "dba")
	colFresh.FreshAuth = gate.FreshAuth{Set: true, Seconds: 0}

	colUnless := def(colScope(), 1, "dba")
	colUnless.Unless = "true"

	tests := []struct {
		name     string
		defaults []gate.ApprovalDefault
		want     error
	}{
		{
			"users without IDs in the second requirement",
			[]gate.ApprovalDefault{def(nsScope(), 2, "platform"), colUsers},
			gate.ErrUnavailable,
		},
		{
			"a new sign-in at each approval in the second requirement",
			[]gate.ApprovalDefault{def(nsScope(), 2, "platform"), colFresh},
			gate.ErrUnavailable,
		},
		{
			"unless body in the second requirement",
			[]gate.ApprovalDefault{def(nsScope(), 2, "platform"), colUnless},
			gate.ErrUnavailable,
		},
		{"users without IDs", []gate.ApprovalDefault{users}, gate.ErrUnavailable},
		{"a new sign-in at each approval", []gate.ApprovalDefault{fresh}, gate.ErrUnavailable},
		{"unless body", []gate.ApprovalDefault{unless}, gate.ErrUnavailable},
		{"count zero in a stored row", []gate.ApprovalDefault{def(nsScope(), 0)}, gate.ErrInvalid},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d := newDecider(t, withDefaults(tt.defaults...), inCollection("prod"))

			got, err := d.Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationApply))
			if !errors.Is(err, tt.want) || got.Allow || len(got.Gates) != 0 {
				t.Fatalf("Decide() = %+v, %v; want a refusal that wraps %v", got, err, tt.want)
			}
		})
	}
}

func TestDecideNamesRequirementWithUnless(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		groups []string
		want   string
	}{
		{"merged", nil, "requirement default."},
		{"scoped", []string{"dba"}, "requirement default/collection/acme/prod."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			bad := def(colScope(), 1, tt.groups...)
			bad.Unless = "context.change.replace == 0"

			d := newDecider(t, withDefaults(def(nsScope(), 2, "platform"), bad), inCollection("prod"))
			got, err := d.Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationApply))
			if !errors.Is(err, gate.ErrUnavailable) || got.Allow || len(got.Gates) != 0 {
				t.Fatalf("Decide() = %+v, %v; want a refusal that wraps ErrUnavailable", got, err)
			}
			if !strings.Contains(err.Error(), "approval default of collection/acme/prod") ||
				!strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "remove the unless body") ||
				strings.Contains(err.Error(), bad.Unless) {
				t.Fatalf("got %q, want %q and the remedy without the expression", err, tt.want)
			}
		})
	}
}

// gateSummary returns the sorted texts "name=count" of the gates, and fails t
// for a gate that is not an approval gate that binds the plan.
func gateSummary(t *testing.T, gates []job.Gate) []string {
	t.Helper()

	out := make([]string, 0, len(gates))

	for i := range gates {
		g := &gates[i]
		if g.Type != job.GateApproval || !g.BindPlan {
			t.Errorf("gate %q = %+v, want an approval gate that binds the plan", g.Name, *g)
		}

		out = append(out, fmt.Sprintf("%s=%d", g.Name, g.Approvals))
	}

	slices.Sort(out)

	return out
}

// TestDecideSeveralRequirements proves that two defaults give two gates with
// the names of their requirements, on every phase that changes.
func TestDecideSeveralRequirements(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		defaults []gate.ApprovalDefault
		want     []string
	}{
		{
			"a namespace default with groups and a collection default with none",
			[]gate.ApprovalDefault{def(nsScope(), 2, "platform"), def(colScope(), 1)},
			[]string{"default/namespace/acme=2", "default=1"},
		},
		{
			"two defaults with groups",
			[]gate.ApprovalDefault{def(nsScope(), 2, "platform"), def(colScope(), 1, "dba")},
			[]string{"default/collection/acme/prod=1", "default/namespace/acme=2"},
		},
		{
			"three defaults",
			[]gate.ApprovalDefault{def(nsScope(), 2, "platform"), def(colScope(), 1, "dba"), def(unitScope(t), 1)},
			[]string{"default/collection/acme/prod=1", "default/namespace/acme=2", "default=1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d := newDecider(t, withDefaults(tt.defaults...), inCollection("prod"))

			got, err := d.Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationApply))
			if err != nil || !got.Allow {
				t.Fatalf("Decide() = %+v, %v; want allow", got, err)
			}

			if summary := gateSummary(t, got.Gates[job.PhaseApply]); !slices.Equal(summary, tt.want) {
				t.Fatalf("gates = %v, want %v", summary, tt.want)
			}
		})
	}
}

// TestDecideStoreErrorsRefuse proves that an error of the store or of the
// membership refuses the start, and that a bad unit is refused.
func TestDecideStoreErrorsRefuse(t *testing.T) {
	t.Parallel()

	apply := input(t, job.ExecutorRunner, job.OperationApply)

	d := newDecider(t, failingSource(errBoom), inCollection(""))

	got, err := d.Decide(t.Context(), apply)
	if !errors.Is(err, errBoom) || got.Allow {
		t.Fatalf("store error: Decide() = %+v, %v; want the error and no allow", got, err)
	}

	d = newDecider(t, withDefaults(), failingMembers(errBoom))

	got, err = d.Decide(t.Context(), apply)
	if !errors.Is(err, errBoom) || got.Allow {
		t.Fatalf("membership error: Decide() = %+v, %v; want the error and no allow", got, err)
	}

	d = newDecider(t, withDefaults(), inCollection(""))

	notUnit := apply
	notUnit.Spec.Unit = identity.NamespaceObject("acme")

	got, err = d.Decide(t.Context(), notUnit)
	if !errors.Is(err, gate.ErrInvalid) || got.Allow {
		t.Fatalf("not a unit: Decide() = %+v, %v; want ErrInvalid and no allow", got, err)
	}
}

// TestNewNeedsPorts proves that a decider without a port is refused.
func TestNewNeedsPorts(t *testing.T) {
	t.Parallel()

	if _, err := jobgate.New(jobgate.Config{Config: nil, Members: inCollection("")}); !errors.Is(err, gate.ErrInvalid) {
		t.Fatalf("no source = %v, want ErrInvalid", err)
	}

	if _, err := jobgate.New(jobgate.Config{Config: withDefaults(), Members: nil}); !errors.Is(err, gate.ErrInvalid) {
		t.Fatalf("no members = %v, want ErrInvalid", err)
	}
}

// zeroTime returns the zero time, for the fields that a test leaves unset.
func zeroTime() time.Time { return time.Time{} }

func TestDecideScopesUnitOwners(t *testing.T) {
	t.Parallel()

	for _, scope := range []gate.Scope{nsScope(), colScope(), unitScope(t)} {
		t.Run(scope.Key(), func(t *testing.T) {
			t.Parallel()

			owners := def(scope, 1)
			owners.Approvers.UnitOwners = true
			d := newDecider(t, withDefaults(owners), inCollection("prod"))
			got, err := d.Decide(t.Context(), input(t, job.ExecutorRunner, job.OperationApply))
			if err != nil || !got.Allow || len(got.Gates[job.PhaseApply]) != 1 {
				t.Fatalf("Decide = %+v, %v, want one owner gate", got, err)
			}

			g := got.Gates[job.PhaseApply][0]
			if !g.UnitOwners || g.Scope.Key() != scope.Key() || g.Name != string(gate.ScopedDefaultRequirement(scope)) {
				t.Fatalf("gate = %+v, want owners at %s", g, scope.Key())
			}
		})
	}
}

func TestRecheckRejectsBadSnapshots(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		src  *source
	}{
		{"foreign", withDefaults(def(gate.NamespaceScope("other"), 1))},
		{"duplicate", withDefaults(def(nsScope(), 1), def(nsScope(), 2))},
		{"invalid", withDefaults(def(nsScope(), 0))},
		{"read failure", failingSource(gate.ErrUnavailable)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newDecider(t, tc.src, inCollection("prod"))
			var j job.Job
			j.Spec = input(t, job.ExecutorRunner, job.OperationApply).Spec
			j.Spec.Unit = j.Spec.Unit.WithUnitID("unt-abc")
			got, err := d.Recheck(t.Context(), &j)
			if err == nil || got.Allow || len(got.Gates) != 0 {
				t.Fatal("accepted a bad snapshot")
			}
		})
	}
}
