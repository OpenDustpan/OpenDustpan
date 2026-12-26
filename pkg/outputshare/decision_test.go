package outputshare_test

import (
	"reflect"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/outputshare"
)

func mustSelect(t *testing.T, plain, secret []string) outputshare.Selection {
	t.Helper()

	s, err := outputshare.OnlyNamed(plain, secret)
	if err != nil {
		t.Fatalf("OnlyNamed: %v", err)
	}

	return s
}

// sharingRule returns a rule with only the parts that a decision reads.
func sharingRule(id outputshare.ID, s outputshare.Selection) outputshare.Rule {
	var r outputshare.Rule
	r.ID, r.Shares = id, s

	return r
}

// TestDecisionShares proves which outputs a job gets for the rules that match,
// and which rule gave each one. A decision that nobody filled, and a name that
// the caller did not load, share nothing.
func TestDecisionShares(t *testing.T) {
	t.Parallel()

	plain := func(name string) outputshare.OutputName { return outputshare.OutputName{Name: name, Secret: false} }
	secret := func(name string) outputshare.OutputName { return outputshare.OutputName{Name: name, Secret: true} }
	loaded := []outputshare.OutputName{plain("vpc"), plain("zone"), secret("password")}

	for _, tt := range []struct {
		name   string
		rules  []outputshare.Rule
		loaded []outputshare.OutputName
		want   []sharedOutput
		gave   []outputshare.ID
	}{
		{"no rule", nil, loaded, nil, nil},
		{"each plain output", []outputshare.Rule{sharingRule("a", outputshare.AllPlain())}, loaded, []sharedOutput{
			{Name: "vpc", Rules: []outputshare.ID{"a"}}, {Name: "zone", Rules: []outputshare.ID{"a"}},
		}, []outputshare.ID{"a"}},
		{
			"two rules, and a third that gives nothing",
			[]outputshare.Rule{
				sharingRule("c", mustSelect(t, []string{"gone"}, nil)),
				sharingRule("b", mustSelect(t, []string{"vpc", "zone"}, nil)),
				sharingRule("a", mustSelect(t, []string{"vpc"}, nil)),
			},
			loaded,
			[]sharedOutput{
				{Name: "vpc", Rules: []outputshare.ID{"a", "b"}}, {Name: "zone", Rules: []outputshare.ID{"b"}},
			},
			[]outputshare.ID{"a", "b"},
		},
		{
			"a secret in the plain list",
			[]outputshare.Rule{sharingRule("a", mustSelect(t, []string{"password"}, nil))},
			loaded, nil, nil,
		},
		{
			"a named secret",
			[]outputshare.Rule{sharingRule("a", mustSelect(t, nil, []string{"password"}))},
			loaded,
			[]sharedOutput{{Name: "password", Rules: []outputshare.ID{"a"}}},
			[]outputshare.ID{"a"},
		},
		{"nothing loaded", []outputshare.Rule{sharingRule("a", outputshare.AllPlain())}, nil, nil, nil},
		{
			"one name, plain and secret",
			[]outputshare.Rule{sharingRule("a", outputshare.AllPlain())},
			[]outputshare.OutputName{plain("vpc"), secret("vpc")},
			nil, nil,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkDecision(t, outputshare.SharedBy(outputshare.ReadByJob, tt.rules, tt.loaded), tt.want, tt.gave)
		})
	}
}

// sharedOutput is one output that a decision shares, with the rules that share it.
type sharedOutput struct {
	Name  string
	Rules []outputshare.ID
}

// checkDecision requires that d shares the outputs of want and no other name, and
// that the rules in gave shared them.
func checkDecision(t *testing.T, d outputshare.Decision, want []sharedOutput, gave []outputshare.ID) {
	t.Helper()

	var got []sharedOutput
	for name, rules := range d.Shared() {
		got = append(got, sharedOutput{Name: name, Rules: rules})
	}

	if len(got) != len(want) || len(want) > 0 && !reflect.DeepEqual(got, want) {
		t.Errorf("Shared = %+v, want %+v", got, want)
	}

	if !slices.Equal(d.Rules, gave) || d.Secrets {
		t.Errorf("Rules = %q, Secrets = %t, want %q and false", d.Rules, d.Secrets, gave)
	}

	for _, name := range []string{"vpc", "zone", "password", "not-loaded"} {
		shared := slices.ContainsFunc(want, func(s sharedOutput) bool { return s.Name == name })
		if d.Shares(name) != shared {
			t.Errorf("Shares(%q) = %t, want %t", name, !shared, shared)
		}
	}
}

// TestDecisionSharesWithoutRules proves the zero decision, which shares nothing,
// and the decision of a read that no rule limits.
func TestDecisionSharesWithoutRules(t *testing.T) {
	t.Parallel()

	var zero outputshare.Decision
	if zero.Shares("") || zero.Shares("vpc") {
		t.Error("the zero decision shares an output")
	}

	if d := outputshare.Unfiltered(outputshare.ReadByPrincipal, true); !d.Shares("vpc") || !d.Secrets {
		t.Errorf("Unfiltered = %+v, want each output", d)
	}
}
