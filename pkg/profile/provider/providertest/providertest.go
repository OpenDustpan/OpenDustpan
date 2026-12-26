// Package providertest is the conformance suite of the profile provider port.
// Each adapter runs RunProvider with a fake of its remote system.
package providertest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/provider"
)

// Env is one call of Open: the inputs, the token source, the origin and the texts that no
// error and no identity may hold.
type Env struct {
	Inputs provider.Value
	Tokens provider.TokenSource
	// Origin says for whom the call runs. It is zero for an adapter that needs none.
	Origin provider.Origin
	// Secrets are texts of the fake that must not leave in an error, for
	// example a credential or a byte of an answer. The suite adds each
	// secret input and each token that the adapter got.
	Secrets []string
}

// ErrorCase makes the fake fail in one way.
type ErrorCase struct {
	Env  func(t *testing.T) Env
	Want error
	Name string
}

// Harness tells the suite how to run one adapter.
type Harness struct {
	// New returns the adapter under test.
	New func(t *testing.T) provider.Provider
	// Valid returns an Env that Open accepts.
	Valid func(t *testing.T) Env
	// Slow returns an Env whose remote system answers only after the
	// context of the call ends.
	Slow func(t *testing.T) Env
	// CheckResult runs the checks of the adapter on the result of Valid. It
	// may be nil.
	CheckResult func(t *testing.T, env Env, r provider.Result)
	// Now is the clock of the result check.
	Now func() time.Time
	// Audience is the audience that the adapter asks the token source for,
	// with the inputs of Valid. It is empty for an adapter that mints no
	// token.
	Audience string
	// NeedsOrigin says that the adapter refuses a call with the zero Origin.
	NeedsOrigin bool
	// Refused holds inputs that Check refuses. Open must refuse them too,
	// with no call to the token source.
	Refused []provider.Value
	// Errors holds one case for each error class that the fake can give.
	Errors []ErrorCase
}

// RunProvider runs the conformance suite on the adapter of h.
func RunProvider(t *testing.T, h *Harness) {
	t.Helper()

	t.Run("spec", func(t *testing.T) { t.Parallel(); testSpec(t, h) })
	t.Run("invalid inputs", func(t *testing.T) { t.Parallel(); testCheckInputs(t, h) })
	t.Run("refused inputs request no token", func(t *testing.T) { t.Parallel(); testRefused(t, h) })
	t.Run("open", func(t *testing.T) { t.Parallel(); testOpen(t, h) })
	t.Run("dynamic outputs", func(t *testing.T) { t.Parallel(); testDynamicOutputs(t, h) })
	t.Run("zero origin", func(t *testing.T) { t.Parallel(); testZeroOrigin(t, h) })
	t.Run("errors", func(t *testing.T) { t.Parallel(); testErrors(t, h) })
	t.Run("deadline", func(t *testing.T) { t.Parallel(); testDeadline(t, h) })
}

func testSpec(t *testing.T, h *Harness) {
	t.Helper()

	p := h.New(t)
	spec := p.Spec()

	if !p.Kind().Valid() {
		t.Fatal("the provider kind is invalid")
	}

	if err := provider.CheckSpec(p.Kind(), &spec); err != nil {
		t.Fatal("CheckSpec refused the adapter spec")
	}

	adapters := provider.Adapters{Providers: []provider.Provider{p}, Rotators: nil}
	if _, err := provider.NewRegistry(h.Now, adapters); err != nil {
		t.Fatal("NewRegistry refused the adapter")
	}

	if spec.MintsTokens != (h.Audience != "") {
		t.Error("MintsTokens does not match the harness audience")
	}
}

// badInputs returns, for each input of the spec, inputs with one fault:
// a missing required input, a value of another type, a plain value for a
// secret input, and an input that the spec does not name.
func badInputs(spec *provider.Spec, valid provider.Value) map[string]provider.Value {
	out := make(map[string]provider.Value)

	for i := range spec.Inputs {
		f := &spec.Inputs[i]

		if f.Required {
			in := maps.Clone(valid)
			delete(in, f.Name)
			out["missing "+f.Name] = in
		}

		in := maps.Clone(valid)
		in[f.Name] = provider.Leaf{Value: otherType(f.Type), Secret: f.Secret}
		out["wrong type "+f.Name] = in

		if f.Secret {
			in := maps.Clone(valid)
			leaf, ok := in[f.Name]
			if !ok {
				continue
			}

			leaf.Secret = false
			in[f.Name] = leaf
			out["plain secret "+f.Name] = in
		}
	}

	in := maps.Clone(valid)
	in["notAnInput"] = provider.Leaf{Value: "x", Secret: false}
	out["unknown input"] = in

	return out
}

// otherType returns a value that is not of the type t.
func otherType(t provider.Type) any {
	if t == provider.TypeBoolean {
		return "true"
	}

	return true
}

func testCheckInputs(t *testing.T, h *Harness) {
	t.Helper()

	p := h.New(t)
	spec := p.Spec()
	env := h.Valid(t)

	if err := p.Check(env.Inputs); err != nil {
		t.Fatal("Check refused valid inputs")
	}

	for name, in := range badInputs(&spec, env.Inputs) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkRefusal(t, h.New(t), in, env.Origin, secrets(env, nil))
		})
	}
}

func testRefused(t *testing.T, h *Harness) {
	t.Helper()

	for i, in := range h.Refused {
		t.Run(fmt.Sprintf("case %d", i), func(t *testing.T) {
			t.Parallel()
			checkRefusal(t, h.New(t), in, h.Valid(t).Origin, nil)
		})
	}
}

// Call Open directly so that neither Check nor the registry can hide a missing guard.
func checkRefusal(t *testing.T, p provider.Provider, in provider.Value, origin provider.Origin, hidden []string) {
	t.Helper()

	tokens := &Recorder{Next: nil, mu: sync.Mutex{}, calls: nil, values: nil}
	env := Env{Inputs: in, Tokens: nil, Origin: origin, Secrets: hidden}
	err := p.Check(maps.Clone(in))
	checkFailure(t, "Check", err, profile.ErrInvalid, secrets(env, tokens.Values()))

	if d, ok := p.(provider.DynamicOutputs); ok {
		outs, outErr := d.Outputs(maps.Clone(in))
		checkFailure(t, "Outputs", outErr, profile.ErrInvalid, secrets(env, nil))

		if outs != nil {
			t.Error("Outputs answered outputs for invalid inputs")
		}
	}

	res, err := p.Open(
		t.Context(),
		request(Env{Inputs: maps.Clone(in), Tokens: nil, Origin: origin, Secrets: nil}, tokens),
	)
	checkFailure(t, "Open", err, profile.ErrInvalid, secrets(env, tokens.Values()))
	checkEmpty(t, res)

	if len(tokens.Audiences()) != 0 {
		t.Error("Open requested a token for invalid inputs")
	}
}

func checkEmpty(t *testing.T, res provider.Result) {
	t.Helper()

	if res.Value != nil || res.Identity != "" || !res.Expires.IsZero() {
		t.Error("Open returned a partial result on failure")
	}
}

func testOpen(t *testing.T, h *Harness) {
	t.Helper()

	p := h.New(t)
	spec := p.Spec()
	env := h.Valid(t)
	tokens := &Recorder{Next: env.Tokens, mu: sync.Mutex{}, calls: nil, values: nil}

	res, err := p.Open(t.Context(), request(env, tokens))
	if err != nil {
		t.Fatal("Open failed for valid inputs")
	}

	if err := checkResult(p, env.Inputs, &res, h.Now()); err != nil {
		t.Error("the check of the result refused the result")
	}

	checkRequiredOutputs(t, &spec, res.Value)

	got := tokens.Audiences()
	if h.Audience == "" && len(got) != 0 {
		t.Error("the adapter requested an unexpected token")
	}

	if h.Audience != "" && !slices.Equal(got, []string{h.Audience}) {
		t.Error("the adapter must request one token for the expected audience")
	}

	for _, s := range secrets(env, tokens.Values()) {
		if strings.Contains(res.Identity, s) {
			t.Error("Identity holds a secret")
		}
	}

	if h.CheckResult != nil {
		h.CheckResult(t, env, res)
	}
}

// request returns the request of env. The adapter gets its token source from tokens.
func request(env Env, tokens provider.TokenSource) provider.Request {
	return provider.Request{Inputs: env.Inputs, Claims: nil, Tokens: tokens, Login: nil, Origin: env.Origin}
}

// checkResult checks res as Run does: against the outputs that the adapter declares for
// the inputs in, or against its spec.
func checkResult(p provider.Provider, in provider.Value, res *provider.Result, now time.Time) error {
	d, ok := p.(provider.DynamicOutputs)
	if !ok {
		spec := p.Spec()
		if err := provider.CheckResult(p.Kind(), &spec, res, now); err != nil {
			return fmt.Errorf("result: %w", err)
		}

		return nil
	}

	outs, err := d.Outputs(in)
	if err != nil {
		return fmt.Errorf("outputs: %w", err)
	}

	if err := provider.CheckDynamicResult(p.Kind(), outs, res, now); err != nil {
		return fmt.Errorf("result: %w", err)
	}

	return nil
}

// testDynamicOutputs checks that the declared outputs are valid, and that they depend
// on the inputs only.
func testDynamicOutputs(t *testing.T, h *Harness) {
	t.Helper()

	p := h.New(t)

	d, ok := p.(provider.DynamicOutputs)
	if !ok {
		return
	}

	outs, err := d.Outputs(h.Valid(t).Inputs)
	if err != nil {
		t.Fatal("Outputs refused valid inputs")
	}

	if provider.CheckDeclared(p.Kind(), outs) != nil {
		t.Error("CheckDeclared refused the declared outputs")
	}

	again, err := d.Outputs(h.Valid(t).Inputs)
	if err != nil || !sameOutputs(outs, again) {
		t.Error("Outputs answered other outputs for the same inputs")
	}
}

// sameOutputs reports whether a and b declare the same outputs in any order.
func sameOutputs(a, b []provider.Output) bool {
	byPath := func(x, y provider.Output) int { return slices.Compare(x.Path, y.Path) }

	return slices.EqualFunc(slices.SortedFunc(slices.Values(a), byPath), slices.SortedFunc(slices.Values(b), byPath),
		func(x, y provider.Output) bool { return x.Secret == y.Secret && slices.Equal(x.Path, y.Path) })
}

func zeroOrigin() provider.Origin {
	var o provider.Origin

	return o
}

// testZeroOrigin calls Open directly with no origin, as wiring with a fault would.
func testZeroOrigin(t *testing.T, h *Harness) {
	t.Helper()

	env := h.Valid(t)
	if !h.NeedsOrigin {
		if !env.Origin.IsZero() {
			t.Error("the harness has an origin for an adapter that needs none")
		}

		return
	}

	env.Origin = zeroOrigin()
	tokens := &Recorder{Next: env.Tokens, mu: sync.Mutex{}, calls: nil, values: nil}

	res, err := h.New(t).Open(t.Context(), request(env, tokens))
	checkFailure(t, "Open", err, profile.ErrMissingDependency, secrets(env, tokens.Values()))
	checkEmpty(t, res)

	if len(tokens.Audiences()) != 0 {
		t.Error("Open requested a token with no origin")
	}
}

func checkRequiredOutputs(t *testing.T, spec *provider.Spec, value provider.Value) {
	t.Helper()

	for _, f := range spec.Outputs {
		if _, ok := value[f.Name]; f.Required && !ok {
			t.Error("Open omitted a required output")
		}
	}
}

func testErrors(t *testing.T, h *Harness) {
	t.Helper()

	for _, tc := range h.Errors {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			p := h.New(t)
			env := tc.Env(t)
			tokens := &Recorder{Next: env.Tokens, mu: sync.Mutex{}, calls: nil, values: nil}

			res, err := p.Open(
				t.Context(),
				request(env, tokens),
			)
			checkFailure(t, "Open", err, tc.Want, secrets(env, tokens.Values()))
			checkEmpty(t, res)
		})
	}
}

func testDeadline(t *testing.T, h *Harness) {
	t.Helper()

	p := h.New(t)
	env := h.Slow(t)
	tokens := &Recorder{Next: env.Tokens, mu: sync.Mutex{}, calls: nil, values: nil}

	synctest.Test(t, func(t *testing.T) {
		const deadline = time.Second
		const grace = 5 * time.Second

		ctx, cancel := context.WithTimeout(t.Context(), deadline)
		defer cancel()

		// Both deadlines use the virtual clock. A late failure must not pass.
		limit, stop := context.WithTimeout(t.Context(), deadline+grace)
		defer stop()

		res, err := p.Open(ctx, request(env, tokens))
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Error("Open returned before the deadline")
		}

		if limit.Err() != nil {
			t.Error("Open took at least five seconds to return after the deadline")
		}

		checkFailure(t, "Open", err, provider.ErrUnavailable, secrets(env, tokens.Values()))
		checkEmpty(t, res)
	})
}

func checkFailure(t *testing.T, method string, err, want error, hidden []string) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Errorf("%s did not return the expected error class", method)
	}

	if err != nil {
		checkErrorText(t, err, hidden)
	}
}

// checkErrorText fails t when the message of err holds a secret or is above
// the limit.
func checkErrorText(t *testing.T, err error, secrets []string) {
	t.Helper()

	msg := err.Error()
	if len(msg) > provider.MaxErrorBytes {
		t.Errorf("the error message has %d bytes, want at most %d", len(msg), provider.MaxErrorBytes)
	}

	for _, s := range secrets {
		if strings.Contains(msg, s) {
			t.Error("the error message holds a secret")
		}
	}
}

func secrets(env Env, values []string) []string {
	out := slices.Clone(env.Secrets)

	for _, leaf := range env.Inputs {
		if s, ok := leaf.Value.(string); ok && leaf.Secret && s != "" {
			out = append(out, s)
		}
	}

	return append(out, values...)
}

// Recorder is a TokenSource that records the audience of each call and the
// value of each token that Next gives. With a nil Next it gives no token and
// returns profile.ErrMissingDependency.
type Recorder struct {
	Next   provider.TokenSource
	calls  []string
	values []string
	mu     sync.Mutex
}

// Token implements provider.TokenSource.
func (r *Recorder) Token(ctx context.Context, audience string, lifetime time.Duration) (profile.Token, error) {
	r.mu.Lock()
	r.calls = append(r.calls, audience)
	r.mu.Unlock()

	if r.Next == nil {
		return profile.Token{}, fmt.Errorf("%w: the call has no token source", profile.ErrMissingDependency)
	}

	tok, err := r.Next.Token(ctx, audience, lifetime)

	r.mu.Lock()
	if tok.Value != "" {
		r.values = append(r.values, tok.Value)
	}
	r.mu.Unlock()

	if err != nil {
		return profile.Token{}, fmt.Errorf("token source: %w", err)
	}

	return tok, nil
}

// Audiences returns the audience of each call.
func (r *Recorder) Audiences() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.calls)
}

// Values returns the value of each token that the recorder gave.
func (r *Recorder) Values() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.values)
}
