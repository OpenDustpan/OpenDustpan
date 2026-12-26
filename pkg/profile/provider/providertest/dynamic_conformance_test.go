package providertest_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/provider"
	"opendustpan.org/opendustpan/pkg/profile/provider/providertest"
)

const (
	inputNames = "names"
	slowName   = "slow"
)

var errNames = errors.New("names holds one or more texts")

// namedOutputs is an adapter that needs an origin and whose outputs are the names in
// its inputs. The name slowName makes Open wait for the end of its context.
type namedOutputs struct{}

func (*namedOutputs) Kind() provider.Kind { return provider.KindOutputs }
func (*namedOutputs) Adapter() string     { return "named" }

func (*namedOutputs) Spec() provider.Spec {
	return provider.Spec{
		Inputs: []provider.Field{{
			Name: inputNames, Type: provider.TypeList, Required: true, Secret: false, Description: "The names to read.",
		}},
		Outputs: nil, MintsTokens: false,
	}
}

func (p *namedOutputs) Check(in provider.Value) error {
	_, err := p.Outputs(in)

	return err
}

func (p *namedOutputs) Outputs(in provider.Value) ([]provider.Output, error) {
	spec := p.Spec()
	if err := provider.CheckInputs(&spec, in); err != nil {
		return nil, fmt.Errorf("named: %w", err)
	}

	names, ok := in[inputNames].Value.([]any)
	if !ok || len(names) == 0 {
		return nil, fmt.Errorf("%w: %w", profile.ErrInvalid, errNames)
	}

	outs := make([]provider.Output, 0, len(names))

	for _, n := range names {
		name, ok := n.(string)
		if !ok {
			return nil, fmt.Errorf("%w: %w", profile.ErrInvalid, errNames)
		}

		outs = append(outs, provider.Output{Path: []string{"unit", name}, Secret: false})
	}

	return outs, nil
}

func (p *namedOutputs) Open(ctx context.Context, r provider.Request) (provider.Result, error) {
	outs, err := p.Outputs(r.Inputs)
	if err != nil {
		return provider.Result{}, err
	}

	if r.Origin.IsZero() {
		return provider.Result{}, fmt.Errorf("%w: the call has no origin", profile.ErrMissingDependency)
	}

	unit := make(map[string]any, len(outs))

	for _, o := range outs {
		if o.Path[1] == slowName {
			<-ctx.Done()

			return provider.Result{}, fmt.Errorf("%w: the read did not end", provider.ErrUnavailable)
		}

		unit[o.Path[1]] = "value"
	}

	return provider.Result{
		Value: provider.Value{"unit": {Value: unit, Secret: false}}, Expires: time.Time{}, Identity: "",
	}, nil
}

// TestDynamicProviderConformance runs the suite on an adapter with DynamicOutputs that
// needs an origin.
func TestDynamicProviderConformance(t *testing.T) {
	t.Parallel()

	env := func(names ...any) func(*testing.T) providertest.Env {
		return func(*testing.T) providertest.Env {
			origin := noOrigin()
			origin.Principal.Subject = "operator"

			return providertest.Env{
				Inputs: provider.Value{inputNames: {Value: names, Secret: false}},
				Tokens: nil, Origin: origin, Secrets: nil,
			}
		}
	}

	providertest.RunProvider(t, &providertest.Harness{
		New:         func(*testing.T) provider.Provider { return &namedOutputs{} },
		Valid:       env("a", "b"),
		Slow:        env(slowName),
		CheckResult: nil,
		Now:         clock,
		Audience:    "",
		NeedsOrigin: true,
		Refused: []provider.Value{
			{inputNames: {Value: []any{}, Secret: false}},
			{inputNames: {Value: []any{1}, Secret: false}},
		},
		Errors: nil,
	})
}
