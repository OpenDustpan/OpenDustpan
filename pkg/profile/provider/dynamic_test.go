package provider_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/provider"
)

// hidden is a value that no error text may hold.
const hidden = "private-value"

// dynamicFake is a fake adapter that declares its outputs for each block.
type dynamicFake struct {
	*fake

	outputs func(in provider.Value) ([]provider.Output, error)
}

func (d *dynamicFake) Outputs(in provider.Value) ([]provider.Output, error) { return d.outputs(in) }

// newDynamic returns an adapter that declares outs and answers value.
func newDynamic(log *calls, outs []provider.Output, value provider.Value) *dynamicFake {
	return &dynamicFake{
		fake: &fake{
			open: func(context.Context, provider.Request) (provider.Result, error) {
				return provider.Result{Value: value, Expires: time.Time{}, Identity: ""}, nil
			},
			check: nil, log: log, name: "test", kind: provider.KindOutputs,
			spec: provider.Spec{
				Inputs:  []provider.Field{field("unit", provider.TypeString, true, false)},
				Outputs: nil, MintsTokens: false,
			},
		},
		outputs: func(provider.Value) ([]provider.Output, error) { return outs, nil },
	}
}

func plain(path ...string) provider.Output { return provider.Output{Path: path, Secret: false} }

func marked(path ...string) provider.Output { return provider.Output{Path: path, Secret: true} }

func outputsBlock(name string) provider.Block {
	return provider.Block{
		Name: name, Use: "outputs/test", Inputs: provider.Value{"unit": {Value: "u", Secret: false}},
		Login: "", Timeout: 0, Origin: noOrigin(),
	}
}

func numbered(n int) []provider.Output {
	outs := make([]provider.Output, n)
	for i := range outs {
		outs[i] = plain("core", strconv.Itoa(i))
	}

	return outs
}

func deepPath(n int) []string { return strings.Split(strings.Repeat("a", n), "") }

// TestDynamicOutputs sends each bad declaration to Run. It fails before any adapter
// opens, and the error does not hold a name that is not valid.
func TestDynamicOutputs(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("n", provider.MaxOutputNameBytes)

	for _, tc := range []struct {
		name string
		outs []provider.Output
		// opens says that the declaration passes, so that the adapter opens.
		opens bool
	}{
		{"one output", []provider.Output{plain("vpc_id")}, true},
		{"longest name", []provider.Output{plain("core", long)}, true},
		{"deepest path", []provider.Output{plain(deepPath(provider.MaxOutputDepth)...)}, true},
		{"most outputs", numbered(provider.MaxDynamicOutputs), true},
		{"a name that starts with another name", []provider.Output{plain("core", "a"), plain("core", "ab")}, true},
		{"two leaves with different marks", []provider.Output{plain("a", "x"), marked("b", "x")}, true},
		{"none", []provider.Output{}, false},
		{"nil", nil, false},
		{"too many outputs", numbered(provider.MaxDynamicOutputs + 1), false},
		{"empty path", []provider.Output{plain()}, false},
		{"path too deep", []provider.Output{plain(deepPath(provider.MaxOutputDepth + 1)...)}, false},
		{"empty name", []provider.Output{plain("core", "")}, false},
		{"name too long", []provider.Output{plain("core", long+"n")}, false},
		{"name not UTF-8", []provider.Output{plain("core", hidden+"\xff")}, false},
		{"name with a newline", []provider.Output{plain("core", hidden+"\n")}, false},
		{"name with a hidden rune", []provider.Output{plain("core", hidden+"\u202e")}, false},
		{"same path", []provider.Output{plain("core", "a"), plain("core", "b"), plain("core", "a")}, false},
		{"below another output", []provider.Output{plain("core", "a", "b"), plain("other"), plain("core", "a")}, false},
		{
			"below with a name between them",
			[]provider.Output{plain("core", "a", "z"), plain("core", "a-b"), plain("core", "a")},
			false,
		},
		{"different marks in one leaf", []provider.Output{plain("core", "a"), marked("core", "b")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			log := &calls{list: nil, mu: sync.Mutex{}}
			adapter := newDynamic(log, tc.outs, provider.Value{})
			_, err := registry(t, adapter).Run(t.Context(), []provider.Block{outputsBlock("a")}, noCall())

			want, wantCalls := profile.ErrInvalid, []string{"check test"}
			if tc.opens {
				// The adapter answers an empty result, which then fails.
				want, wantCalls = provider.ErrAdapter, []string{"check test", "open test"}
			}

			if !errors.Is(err, want) || strings.Contains(err.Error(), hidden) {
				t.Errorf("Run = %v, want %v without the name", err, want)
			}

			if got := log.get(); !slices.Equal(got, wantCalls) {
				t.Errorf("calls = %v, want %v", got, wantCalls)
			}
		})
	}
}

// TestDynamicOutputsOfAnAdapterThatFails covers an error, a panic and a block in
// Outputs. A login adapter needs a secret output.
func TestDynamicOutputsOfAnAdapterThatFails(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	for _, tc := range []struct {
		outputs func(provider.Value) ([]provider.Output, error)
		want    error
		name    string
		kind    provider.Kind
	}{
		{
			func(provider.Value) ([]provider.Output, error) { return nil, profile.ErrInvalid },
			profile.ErrInvalid, "error", provider.KindOutputs,
		},
		{
			func(provider.Value) ([]provider.Output, error) { panic(hidden) },
			provider.ErrAdapter, "panic", provider.KindOutputs,
		},
		{
			func(provider.Value) ([]provider.Output, error) { <-release; return nil, nil },
			provider.ErrUnavailable, "blocks", provider.KindOutputs,
		},
		{
			func(provider.Value) ([]provider.Output, error) { return []provider.Output{plain("note")}, nil },
			profile.ErrInvalid, "login with no secret output", provider.KindLogin,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			log := &calls{list: nil, mu: sync.Mutex{}}
			adapter := newDynamic(log, nil, nil)
			adapter.outputs = tc.outputs
			adapter.kind = tc.kind
			adapter.spec.Outputs = loginSpec().Outputs

			b := outputsBlock("a")
			b.Use = string(tc.kind) + "/test"

			call := noCall()
			call.Limit = 200 * time.Millisecond

			_, err := registry(t, adapter).Run(t.Context(), []provider.Block{b}, call)
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), hidden) {
				t.Errorf("Run = %v, want %v without the text of the panic", err, tc.want)
			}

			if got := log.get(); len(got) != 1 {
				t.Errorf("calls = %v, want the check only", got)
			}
		})
	}
}

// TestCheckDynamicResult gives Run a result that is not the declared one.
func TestCheckDynamicResult(t *testing.T) {
	t.Parallel()

	outs := []provider.Output{plain("core", "vpc"), plain("core", "nets"), marked("key")}
	core := func(m map[string]any) provider.Value {
		return provider.Value{"core": {Value: m, Secret: false}, "key": {Value: hidden, Secret: true}}
	}
	good := func() map[string]any {
		// A value below a declared output is free.
		return map[string]any{"vpc": "vpc-1", "nets": map[string]any{"any": []any{"n"}}}
	}
	with := func(name string, v any) map[string]any {
		m := good()
		m[name] = v

		return m
	}
	leaf := func(name string, l provider.Leaf) provider.Value {
		v := core(good())
		v[name] = l

		return v
	}

	for _, tc := range []struct {
		value provider.Value
		want  error
		name  string
	}{
		{core(good()), nil, "the declared outputs"},
		{core(with("vpc", nil)), nil, "an output with no value"},
		{core(map[string]any{"vpc": "vpc-1"}), provider.ErrAdapter, "a missing output"},
		{provider.Value{"core": {Value: good(), Secret: false}}, provider.ErrAdapter, "a missing leaf"},
		{nil, provider.ErrAdapter, "no result"},
		{core(with(hidden, "x")), provider.ErrAdapter, "a value that nobody declared"},
		{leaf(hidden, provider.Leaf{Value: "x", Secret: false}), provider.ErrAdapter, "a leaf that nobody declared"},
		{leaf("core", provider.Leaf{Value: hidden, Secret: false}), provider.ErrAdapter, "a leaf that is no map"},
		{leaf("core", provider.Leaf{Value: nil, Secret: false}), provider.ErrAdapter, "a leaf with no value"},
		{leaf("core", provider.Leaf{Value: good(), Secret: true}), provider.ErrAdapter, "a mark that nobody declared"},
		{leaf("key", provider.Leaf{Value: hidden, Secret: false}), provider.ErrAdapter, "a missing mark"},
		{core(with("vpc", []string{hidden})), provider.ErrAdapter, "a value of another type"},
		{core(with("vpc", strings.Repeat("x", provider.MaxResultBytes))), provider.ErrTooLarge, "too large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reg := registry(t, newDynamic(nil, outs, tc.value))

			out, err := reg.Run(t.Context(), []provider.Block{outputsBlock("a")}, noCall())
			if tc.want == nil {
				if err != nil || out.Results["a"].Value["key"].Value != hidden {
					t.Fatalf("Run = %v, want the result", err)
				}

				return
			}

			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), hidden) || out.Results != nil {
				t.Errorf("Run = %v, want %v with no value and no result", err, tc.want)
			}
		})
	}
}

// TestCheckDynamicResultRefusesABadDeclaration calls the check directly, with no help
// from the check that Run makes first.
func TestCheckDynamicResultRefusesABadDeclaration(t *testing.T) {
	t.Parallel()

	res := provider.Result{Value: provider.Value{}, Expires: time.Time{}, Identity: ""}
	err := provider.CheckDynamicResult(
		provider.KindOutputs,
		nil,
		&res,
		clock(),
	)
	if !errors.Is(
		err,
		provider.ErrAdapter,
	) {
		t.Errorf("CheckDynamicResult = %v, want provider.ErrAdapter", err)
	}
}

// TestDynamicOutputsAreCopied changes the declared outputs during the open.
func TestDynamicOutputsAreCopied(t *testing.T) {
	t.Parallel()

	outs := []provider.Output{plain("core", "vpc")}
	adapter := newDynamic(nil, outs, nil)
	adapter.open = func(context.Context, provider.Request) (provider.Result, error) {
		outs[0].Path[1] = "other"
		outs[0].Secret = true

		return provider.Result{
			Value:   provider.Value{"core": {Value: map[string]any{"vpc": "v"}, Secret: false}},
			Expires: time.Time{}, Identity: "",
		}, nil
	}

	if _, err := registry(t, adapter).Run(t.Context(), []provider.Block{outputsBlock("a")}, noCall()); err != nil {
		t.Errorf("Run = %v, want the outputs of the first answer", err)
	}
}

// TestRunGivesEachCallItsOwnInputs has an adapter that changes its inputs in each call.
func TestRunGivesEachCallItsOwnInputs(t *testing.T) {
	t.Parallel()

	var seen []any

	// take records the nested value and changes it.
	take := func(in provider.Value) {
		tags, ok := in["tags"].Value.([]any)
		if !ok {
			t.Errorf("tags = %v, want a list", in["tags"].Value)

			return
		}

		seen = append(seen, tags[0])
		tags[0] = "changed"
	}

	outs := []provider.Output{plain("v")}
	adapter := newDynamic(nil, outs, nil)
	adapter.spec.Inputs = append(adapter.spec.Inputs, field("tags", provider.TypeList, true, false))
	adapter.check = func(in provider.Value) error { take(in); return nil }
	adapter.outputs = func(in provider.Value) ([]provider.Output, error) { take(in); return outs, nil }
	adapter.open = func(_ context.Context, r provider.Request) (provider.Result, error) {
		take(r.Inputs)

		return provider.Result{
			Value: provider.Value{"v": {Value: "x", Secret: false}}, Expires: time.Time{}, Identity: "",
		}, nil
	}

	b := outputsBlock("a")
	b.Inputs["tags"] = provider.Leaf{Value: []any{"team"}, Secret: false}

	if _, err := registry(t, adapter).Run(t.Context(), []provider.Block{b}, noCall()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	take(b.Inputs)

	if !slices.Equal(seen, []any{"team", "team", "team", "team"}) {
		t.Errorf("Check, Outputs, Open and the caller see %v, want team each time", seen)
	}
}
