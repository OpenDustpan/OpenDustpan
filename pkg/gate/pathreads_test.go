package gate_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
)

// planGate returns a gate at change.planned with a condition and an unless.
func planGate(condition, unless string) gate.Gate {
	g := goodGate(gate.NamespaceScope("acme"))
	g.DecisionPoint = gate.PointChangePlanned
	g.Condition, g.Unless = condition, unless

	return g
}

// plannedPolicy returns the policy of a gate of planGate.
func plannedPolicy(g gate.Gate) gate.Policy {
	return gate.Policy{
		ID: gate.PolicyID{Scope: g.Scope, ID: g.ID}, Version: 1, Kind: gate.PolicyGate, Point: g.DecisionPoint,
		Condition: g.Condition, Unless: g.Unless, Text: "",
	}
}

// TestGateReadsPathSets proves, with the real engine, that a save stores the
// path sets that the gate reads: the store refuses the delete of a set by this
// list.
func TestGateReadsPathSets(t *testing.T) {
	t.Parallel()

	const available = "context.paths.available && "

	for name, tt := range map[string]struct {
		condition, unless string
		want              []gate.ID
	}{
		"touches":              {available + `context.paths.touches["network"]`, "", []gate.ID{"network"}},
		"only, dot form":       {available + `context.paths.only.docs`, "", []gate.ID{"docs"}},
		"index form of groups": {`context["paths"].available && context["paths"]["touches"]["network"]`, "", []gate.ID{"network"}},
		"spaces":               {available + "context.paths.touches [ \"net-2\" ]", "", []gate.ID{"net-2"}},
		"condition and unless": {
			available + `context.paths.touches["network"]`, available + `context.paths.only["docs"]`,
			[]gate.ID{"docs", "network"},
		},
		"one set two times": {
			available + `(context.paths.touches["network"] || context.paths.only["network"])`, "", []gate.ID{"network"},
		},
		"no path set":      {"context.plan.available && context.plan.destroy > 0", "", nil},
		"name in a string": {`context.unit.tool == "touches.docs"`, "", nil},
	} {
		svc, st := newObjectService(t, cedargo.New())

		if _, err := svc.PutGate(t.Context(), planGate(tt.condition, tt.unless), 0, "", callerEntry()); err != nil {
			t.Errorf("%s: PutGate() = %v", name, err)

			continue
		}

		if !slices.Equal(st.stored.Reads, tt.want) {
			t.Errorf("%s: the stored gate reads %v, want %v", name, st.stored.Reads, tt.want)
		}
	}
}

// TestGateReadsHostilePolicies proves that a gate cannot read a path set in a
// form that the server does not see, and that it cannot name too many. A
// refused gate does not reach the store.
func TestGateReadsHostilePolicies(t *testing.T) {
	t.Parallel()

	const available = "context.paths.available && "

	many := make([]string, 0, gate.MaxPathSetsPerScope+1)
	for i := range gate.MaxPathSetsPerScope + 1 {
		many = append(many, fmt.Sprintf(`context.paths.only["s%d"]`, i))
	}

	stateWrite := planGate(available+`context.paths.touches["network"]`, "")
	stateWrite.DecisionPoint = gate.PointStateWrite

	for name, tt := range map[string]struct {
		g    gate.Gate
		want error
	}{
		"escaped name": {planGate(available+`context.paths.touches["\u{6e}etwork"]`, ""), gate.ErrInvalid},
		"name behind an if": {
			planGate(available+`(if context.unit.tool == "pulumi" then context.paths.touches else context.paths.only)["network"]`, ""),
			gate.ErrInvalid,
		},
		"has on a path set": {planGate(available+`context.paths.touches has "network"`+` && context.paths.touches["network"]`, ""), gate.ErrInvalid},
		"two whole records": {planGate(available+`context.paths.touches == context.paths.only`, ""), gate.ErrInvalid},
		"whole records in a set": {
			planGate(available+`[context.paths.touches].contains(context.paths.only)`, ""), gate.ErrInvalid,
		},
		"a whole record and a name": {
			planGate(available+`context.paths.touches["network"] && context.paths.touches == context.paths.only`, ""),
			gate.ErrInvalid,
		},
		"no check of available": {planGate(`context.paths.touches["network"]`, ""), gate.ErrInvalid},
		"upper-case name":       {planGate(available+`context.paths.touches["Network"]`, ""), gate.ErrInvalid},
		"no paths at the point": {stateWrite, gate.ErrInvalid},
		"too many names":        {planGate(available+"("+strings.Join(many, " || ")+")", ""), gate.ErrLimit},
	} {
		svc, st := newObjectService(t, cedargo.New())

		if _, err := svc.PutGate(t.Context(), tt.g, 0, "", callerEntry()); !errors.Is(err, tt.want) {
			t.Errorf("%s: PutGate() = %v, want %v", name, err, tt.want)
		}

		if len(st.writes) != 0 {
			t.Errorf("%s: the refused gate reached the store", name)
		}
	}
}

// TestPathFactsReachTheGate evaluates gates with facts that come from changed
// paths, and proves that a gate that fails closed matches when the server does
// not know the paths.
func TestPathFactsReachTheGate(t *testing.T) {
	t.Parallel()

	acme := gate.NamespaceScope("acme")
	sets := []gate.PathSet{pathSet(acme, "network", "modules/net/**"), pathSet(acme, "docs", "docs/**")}
	schema := gate.Schema{
		Version:  gate.SchemaVersion{Subject: string(gate.PointChangePlanned), Major: 1, Minor: 1},
		PathSets: []gate.ID{"network", "docs"},
	}

	review := planGate(`!context.paths.available || context.paths.touches["network"]`, "")
	review.ID = "network-review"
	notDocs := planGate("true", `context.paths.available && context.paths.only["docs"]`)
	notDocs.ID = "not-docs"

	docsFile := planGate(`context.paths.available && context.paths.changed.contains("docs/a.md")`, "")
	docsFile.ID = "docs-file"
	set := gate.PolicySet{
		Schema:   schema,
		Policies: []gate.Policy{plannedPolicy(review), plannedPolicy(notDocs), plannedPolicy(docsFile)},
	}

	for name, tt := range map[string]struct {
		paths     []string
		truncated bool
		want      []string
	}{
		"network file":     {[]string{"modules/net/main.tf"}, false, []string{"network-review", "not-docs"}},
		"docs only":        {[]string{"docs/a.md"}, false, []string{"docs-file"}},
		"docs and network": {[]string{"docs/a.md", "modules/net/main.tf"}, false, []string{"docs-file", "network-review", "not-docs"}},
		"truncated list":   {[]string{"docs/a.md"}, true, []string{"network-review", "not-docs"}},
		"missing list":     {nil, true, []string{"network-review", "not-docs"}},
	} {
		changed, err := gate.NewChangedPathsForTest(gate.PathList{Paths: tt.paths, Complete: !tt.truncated})
		if tt.truncated != errors.Is(err, gate.ErrUnavailable) || !tt.truncated && err != nil {
			t.Fatalf("%s: NewChangedPathsForTest() = %v", name, err)
		}

		f := plannedFacts()

		if f.Paths, err = gate.ComputePathFactsForTest(t.Context(), changed, sets); err != nil {
			t.Fatalf("%s: ComputePathFactsForTest() = %v", name, err)
		}

		req := gate.Request{
			ID: "planned", Principal: "alice", Groups: nil, Action: f.Schema.Subject,
			Resource: unitRef(t).Object, Facts: &f, Access: nil,
		}

		answers, err := cedargo.New().Evaluate(t.Context(), set, []gate.Request{req})
		if err != nil || len(answers[0].Diagnostics) != 0 {
			t.Fatalf("%s: Evaluate() = %+v, %v", name, answers, err)
		}

		got := make([]string, 0, len(answers[0].Matched))
		for _, id := range answers[0].Matched {
			got = append(got, string(id.ID))
		}

		slices.Sort(got)

		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: the gates %v match, want %v", name, got, tt.want)
		}
	}
}

// secondCheckFails is an engine whose first check passes and whose next check
// cannot run.
type secondCheckFails struct {
	gate.Engine

	checks int
}

func (e *secondCheckFails) Check(ctx context.Context, s gate.Schema, p []gate.Policy) ([]gate.Diagnostic, error) {
	e.checks++
	if e.checks > 1 {
		return nil, gate.ErrUnavailable
	}

	return e.Engine.Check(ctx, s, p)
}

// TestGateReadsEngineFails proves that a save does not guess the reads of a gate
// when the engine fails after the first check.
func TestGateReadsEngineFails(t *testing.T) {
	t.Parallel()

	svc, st := newObjectService(t, &secondCheckFails{Engine: cedargo.New(), checks: 0})
	g := planGate(`context.paths.available && context.paths.touches["network"]`, "")

	if _, err := svc.PutGate(t.Context(), g, 0, "", callerEntry()); !errors.Is(err, gate.ErrUnavailable) {
		t.Errorf("PutGate() = %v, want ErrUnavailable", err)
	}

	if len(st.writes) != 0 {
		t.Error("the gate reached the store")
	}
}
