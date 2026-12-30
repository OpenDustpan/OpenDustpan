package providertest

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/provider"
)

// Remote is the view of the suite into the fake of the remote system of a
// rotator.
type Remote interface {
	// Accepts reports whether the remote system accepts the credential now,
	// for example whether a sign-in with it succeeds.
	Accepts(credential provider.Value) bool
	// Made returns how many credentials the remote system made or set.
	Made() int
}

// RotatorEnv is one rotator with a fake of its remote system.
type RotatorEnv struct {
	// Rotator is the adapter under test.
	Rotator provider.Rotator
	// Remote is the fake of the remote system of Rotator.
	Remote Remote
	// Inputs are inputs that Rotate accepts.
	Inputs provider.Value
	// Login is the result of the login block that the rotator names, or nil.
	Login *provider.Result
	// Break makes each later call of the fake fail in the way of an error
	// case. It is nil for the Env of Valid and Slow.
	Break func()
	// Secrets are texts of the fake that must not leave in an error. The
	// suite adds each secret input, each secret of Login and each credential.
	Secrets []string
}

// RotatorErrorCase makes the fake fail in one way after a first rotation.
type RotatorErrorCase struct {
	// Env returns a rotator whose fake accepts calls until Break.
	Env  func(t *testing.T) RotatorEnv
	Want error
	Name string
}

// RotatorHarness tells the suite how to run one rotator.
type RotatorHarness struct {
	// Valid returns a rotator with a fake that accepts each call.
	Valid func(t *testing.T) RotatorEnv
	// Slow returns a rotator whose remote system answers only after the
	// context of the call ends.
	Slow func(t *testing.T) RotatorEnv
	// Refused holds inputs that Check refuses. Rotate must refuse them too,
	// and make no credential.
	Refused []provider.Value
	// Errors holds one case for each error class that the fake can give.
	Errors []RotatorErrorCase
}

// RunRotator runs the conformance suite on the rotator of h.
func RunRotator(t *testing.T, h *RotatorHarness) {
	t.Helper()

	t.Run("spec", func(t *testing.T) { t.Parallel(); testRotatorSpec(t, h) })
	t.Run("invalid inputs", func(t *testing.T) { t.Parallel(); testRotatorInputs(t, h) })
	t.Run("refused inputs make no credential", func(t *testing.T) { t.Parallel(); testRotatorRefused(t, h) })
	t.Run("invalid requests", func(t *testing.T) { t.Parallel(); testRotatorRequests(t, h) })
	t.Run("rotate", func(t *testing.T) { t.Parallel(); testRotate(t, h) })
	t.Run("same rotation ID makes one credential", func(t *testing.T) { t.Parallel(); testIdempotent(t, h) })
	t.Run("rotate keeps the current credential", func(t *testing.T) { t.Parallel(); testKeepsCurrent(t, h) })
	t.Run("full slots keep the other slots", func(t *testing.T) { t.Parallel(); testFullSlots(t, h) })
	t.Run("retire of a gone credential", func(t *testing.T) { t.Parallel(); testRetireGone(t, h) })
	t.Run("failure leaves the state", func(t *testing.T) { t.Parallel(); testRotatorErrors(t, h) })
	t.Run("deadline", func(t *testing.T) { t.Parallel(); testRotatorDeadline(t, h) })
}

// rotation drives one rotator through its calls and keeps each credential
// that it made, so that the error checks can look for them.
type rotation struct {
	env   RotatorEnv
	spec  provider.RotatorSpec
	state provider.Value
	ids   map[int]string
	seen  []string
	next  int
}

func newRotation(t *testing.T, env RotatorEnv) *rotation {
	t.Helper()

	return &rotation{env: env, spec: env.Rotator.Spec(), state: nil, ids: map[int]string{}, seen: nil, next: 0}
}

// request returns a request into slot with a new rotation ID, and a new
// server-made credential when the spec names one.
func (r *rotation) request(slot int) provider.RotateRequest {
	r.next++

	var credential provider.Value

	if len(r.spec.ServerMade) > 0 {
		credential = provider.Value{}
		for _, name := range r.spec.ServerMade {
			credential[name] = provider.Leaf{Value: rand.Text(), Secret: true}
		}
	}

	return provider.RotateRequest{
		RotationID: fmt.Sprintf("rotation-%d", r.next), Inputs: cloneTree(r.env.Inputs), State: cloneTree(r.state),
		Login: r.env.Login, Credential: credential, Slot: slot,
	}
}

// rotate calls Rotate, checks a success and keeps the new state.
func (r *rotation) rotate(t *testing.T, req provider.RotateRequest) provider.Value {
	t.Helper()

	r.seen = append(r.seen, secretTexts(req.Credential)...)

	rot, err := r.env.Rotator.Rotate(t.Context(), req)
	if err != nil {
		checkErrorText(t, err, r.secrets())
		t.Fatalf("Rotate into slot %d failed for a valid request", req.Slot)
	}

	r.seen = append(r.seen, secretTexts(rot.Credential)...)
	r.seen = append(r.seen, secretTexts(rot.State)...)

	if err := provider.CheckRotation(&r.spec, &req, &rot); err != nil {
		t.Fatal("CheckRotation refused the rotation")
	}

	for _, s := range r.secrets() {
		if s != "" && strings.Contains(rot.Identity, s) {
			t.Error("Identity holds a secret")
		}
	}

	if !r.env.Remote.Accepts(rot.Credential) {
		t.Error("the remote system does not accept the new credential")
	}

	r.state = rot.State
	r.ids[req.Slot] = req.RotationID

	return rot.Credential
}

// retire calls Retire for the credential of slot, with the ID of the
// rotation that made it.
func (r *rotation) retire(ctx context.Context, slot int, credential provider.Value) error {
	id, ok := r.ids[slot]
	if !ok {
		id = fmt.Sprintf("rotation-%d", r.next)
	}

	return r.env.Rotator.Retire(ctx, provider.RetireRequest{
		RotationID: id, Inputs: cloneTree(r.env.Inputs), State: cloneTree(r.state),
		Login: r.env.Login, Credential: cloneTree(credential), Slot: slot,
	})
}

// secrets returns the texts that no error and no identity may hold.
func (r *rotation) secrets() []string {
	out := secrets(Env{Inputs: r.env.Inputs, Tokens: nil, Origin: zeroOrigin(), Secrets: r.env.Secrets}, r.seen)
	if r.env.Login != nil {
		out = append(out, secretTexts(r.env.Login.Value)...)
	}

	return out
}

func testRotatorSpec(t *testing.T, h *RotatorHarness) {
	t.Helper()

	env := h.Valid(t)
	spec := env.Rotator.Spec()

	if err := provider.CheckRotatorSpec(&spec); err != nil {
		t.Fatal("CheckRotatorSpec refused the rotator spec")
	}

	adapters := provider.Adapters{Providers: nil, Rotators: []provider.Rotator{env.Rotator}}
	if _, err := provider.NewRegistry(nil, adapters); err != nil {
		t.Fatal("NewRegistry refused the rotator")
	}

	if err := env.Rotator.Check(env.Inputs); err != nil {
		t.Fatal("Check refused valid inputs")
	}
}

func testRotatorInputs(t *testing.T, h *RotatorHarness) {
	t.Helper()

	env := h.Valid(t)
	spec := env.Rotator.Spec()
	inputs := provider.Spec{Inputs: spec.Inputs, Outputs: nil, MintsTokens: false}

	for name, in := range badInputs(&inputs, env.Inputs) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkRotatorRefusal(t, h.Valid(t), in)
		})
	}
}

func testRotatorRefused(t *testing.T, h *RotatorHarness) {
	t.Helper()

	for i, in := range h.Refused {
		t.Run(fmt.Sprintf("case %d", i), func(t *testing.T) {
			t.Parallel()
			checkRotatorRefusal(t, h.Valid(t), in)
		})
	}
}

// checkRotatorRefusal calls Check and Rotate directly, so that no registry
// can hide a missing guard.
func checkRotatorRefusal(t *testing.T, env RotatorEnv, in provider.Value) {
	t.Helper()

	r := newRotation(t, env)
	hidden := secrets(Env{Inputs: in, Tokens: nil, Origin: zeroOrigin(), Secrets: env.Secrets}, nil)

	checkFailure(t, "Check", env.Rotator.Check(maps.Clone(in)), profile.ErrInvalid, hidden)

	req := r.request(0)
	req.Inputs = maps.Clone(in)
	rot, err := env.Rotator.Rotate(t.Context(), req)
	checkFailure(t, "Rotate", err, profile.ErrInvalid, append(hidden, secretTexts(req.Credential)...))
	checkNoRotation(t, rot)

	if env.Remote.Made() != 0 {
		t.Error("Rotate made a credential for invalid inputs")
	}
}

func testRotatorRequests(t *testing.T, h *RotatorHarness) {
	t.Helper()

	spec := h.Valid(t).Rotator.Spec()

	cases := map[string]func(r *provider.RotateRequest){
		"empty rotation ID":    func(r *provider.RotateRequest) { r.RotationID = "" },
		"rotation ID with NUL": func(r *provider.RotateRequest) { r.RotationID = "rotation\x00" },
		"long rotation ID": func(r *provider.RotateRequest) {
			r.RotationID = string(make([]byte, provider.MaxRotationIDBytes+1))
		},
		"negative slot":   func(r *provider.RotateRequest) { r.Slot = -1 },
		"slot past slots": func(r *provider.RotateRequest) { r.Slot = max(spec.Slots, 1) },
	}

	if len(spec.ServerMade) == 0 {
		cases["credential from the server"] = func(r *provider.RotateRequest) {
			r.Credential = provider.Value{"password": {Value: "server-made", Secret: true}}
		}
	} else {
		cases["no server-made credential"] = func(r *provider.RotateRequest) { r.Credential = nil }
		cases["plain server-made credential"] = func(r *provider.RotateRequest) {
			for name, leaf := range r.Credential {
				r.Credential[name] = provider.Leaf{Value: leaf.Value, Secret: false}
			}
		}
	}

	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := h.Valid(t)
			r := newRotation(t, env)
			req := r.request(0)
			mod(&req)

			rot, err := env.Rotator.Rotate(t.Context(), req)
			checkFailure(t, "Rotate", err, profile.ErrInvalid, append(r.secrets(), secretTexts(req.Credential)...))
			checkNoRotation(t, rot)

			if env.Remote.Made() != 0 {
				t.Error("Rotate made a credential for an invalid request")
			}
		})
	}
}

func testRotate(t *testing.T, h *RotatorHarness) {
	t.Helper()

	env := h.Valid(t)
	r := newRotation(t, env)
	req := r.request(0)
	credential := r.rotate(t, req)

	if env.Remote.Made() != 1 {
		t.Error("one rotation must make one credential")
	}

	// A rotator with a credential that the server makes uses that
	// credential and makes no other one. CheckRotation compares each
	// server-made output with the request.
	for _, name := range r.spec.ServerMade {
		if credential[name] != req.Credential[name] {
			t.Error("the rotation does not hold the credential that the server made")
		}
	}
}

func testIdempotent(t *testing.T, h *RotatorHarness) {
	t.Helper()

	env := h.Valid(t)
	r := newRotation(t, env)
	req := r.request(0)
	before := r.state
	first := r.rotate(t, req)

	r.state = before
	second := r.rotate(t, req)

	if !reflect.DeepEqual(first, second) {
		t.Error("a second Rotate with one rotation ID returned another credential")
	}

	if env.Remote.Made() != 1 {
		t.Error("a second Rotate with one rotation ID made a second credential")
	}

	// A free slot: the remote system holds the first credential in slot 0.
	r.rotate(t, r.request(min(1, max(r.spec.Slots, 1)-1)))

	// Two rotation IDs: the first one twice, then a new one.
	const rotations = 2
	if env.Remote.Made() != rotations {
		t.Error("a Rotate with a new rotation ID made no new credential")
	}
}

func testKeepsCurrent(t *testing.T, h *RotatorHarness) {
	t.Helper()

	env := h.Valid(t)
	r := newRotation(t, env)

	if r.spec.Slots < provider.MinSlots {
		t.Skip("the rotator holds no remote credential")
	}

	current := r.rotate(t, r.request(0))
	next := r.rotate(t, r.request(1))

	if !env.Remote.Accepts(current) || !env.Remote.Accepts(next) {
		t.Error("Rotate into a free slot made the current credential stop working")
	}
}

func testFullSlots(t *testing.T, h *RotatorHarness) {
	t.Helper()

	env := h.Valid(t)
	r := newRotation(t, env)

	if r.spec.Slots < provider.MinSlots {
		t.Skip("the rotator holds no remote credential")
	}

	held := make([]provider.Value, r.spec.Slots)
	for slot := range held {
		held[slot] = r.rotate(t, r.request(slot))
	}

	for slot := range held {
		// The server retires the credential of a slot before it rotates
		// into it.
		if err := r.retire(t.Context(), slot, held[slot]); err != nil {
			t.Fatalf("Retire of slot %d failed", slot)
		}

		if env.Remote.Accepts(held[slot]) {
			t.Errorf("the credential of slot %d works after Retire", slot)
		}

		held[slot] = r.rotate(t, r.request(slot))

		for other := range held {
			if !env.Remote.Accepts(held[other]) {
				t.Errorf("a Rotate into slot %d made the credential of slot %d stop working", slot, other)
			}
		}
	}
}

func testRetireGone(t *testing.T, h *RotatorHarness) {
	t.Helper()

	env := h.Valid(t)
	r := newRotation(t, env)
	credential := r.rotate(t, r.request(0))

	for i := range 2 {
		if err := r.retire(t.Context(), 0, credential); err != nil {
			checkErrorText(t, err, r.secrets())
			t.Fatalf("Retire %d of one credential failed", i+1)
		}
	}
}

func testRotatorErrors(t *testing.T, h *RotatorHarness) {
	t.Helper()

	for _, tc := range h.Errors {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			env := tc.Env(t)
			if env.Break == nil {
				t.Fatal("the error case has no Break")
			}

			r := newRotation(t, env)
			current := r.rotate(t, r.request(0))
			made := env.Remote.Made()

			env.Break()

			req := r.request(min(1, max(r.spec.Slots, 1)-1))
			state := cloneTree(req.State)
			hidden := append(r.secrets(), secretTexts(req.Credential)...)

			rot, err := env.Rotator.Rotate(t.Context(), req)
			checkFailure(t, "Rotate", err, tc.Want, hidden)
			checkNoRotation(t, rot)

			if !reflect.DeepEqual(req.State, state) {
				t.Error("a Rotate that failed changed the state of the request")
			}

			if env.Remote.Made() != made || !env.Remote.Accepts(current) {
				t.Error("a Rotate that failed changed the credentials of the remote system")
			}

			if errors.Is(tc.Want, provider.ErrRemoteDenied) || errors.Is(tc.Want, provider.ErrUnavailable) {
				checkFailure(t, "Retire", r.retire(t.Context(), 0, current), tc.Want, hidden)
			}
		})
	}
}

func testRotatorDeadline(t *testing.T, h *RotatorHarness) {
	t.Helper()

	env := h.Slow(t)
	r := newRotation(t, env)
	req := r.request(0)
	hidden := append(r.secrets(), secretTexts(req.Credential)...)
	credential := provider.Value{}

	for _, f := range r.spec.Outputs {
		credential[f.Name] = provider.Leaf{Value: sample(f.Type), Secret: f.Secret}
	}

	synctest.Test(t, func(t *testing.T) {
		const deadline = time.Second
		const grace = 5 * time.Second

		for _, call := range []struct {
			name string
			run  func(ctx context.Context) error
		}{
			{"Rotate", func(ctx context.Context) error {
				rot, err := env.Rotator.Rotate(ctx, req)
				checkNoRotation(t, rot)

				return err
			}},
			{"Retire", func(ctx context.Context) error { return r.retire(ctx, 0, credential) }},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), deadline)
			limit, stop := context.WithTimeout(t.Context(), deadline+grace)

			err := call.run(ctx)
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Errorf("%s returned before the deadline", call.name)
			}

			if limit.Err() != nil {
				t.Errorf("%s took at least five seconds to return after the deadline", call.name)
			}

			checkFailure(t, call.name, err, provider.ErrUnavailable, hidden)
			cancel()
			stop()
		}
	})
}

func checkNoRotation(t *testing.T, rot provider.Rotation) {
	t.Helper()

	if rot.Credential != nil || rot.State != nil || rot.Identity != "" {
		t.Error("Rotate returned a partial rotation on failure")
	}
}

// sampleText is the text of a sample value.
const sampleText = "sample"

// sample returns a value of the type t.
func sample(t provider.Type) any {
	switch t {
	case provider.TypeNumber:
		return 1.0
	case provider.TypeBoolean:
		return true
	case provider.TypeList:
		return []any{sampleText}
	case provider.TypeMap:
		return map[string]any{sampleText: sampleText}
	case provider.TypeDuration:
		return "1m"
	case provider.TypeString:
		return sampleText
	default:
		return nil
	}
}

// secretTexts returns each text of a leaf with the secret mark.
func secretTexts(v provider.Value) []string {
	var out []string

	for _, leaf := range v {
		if leaf.Secret {
			out = appendTexts(out, leaf.Value)
		}
	}

	return out
}

func appendTexts(out []string, v any) []string {
	switch x := v.(type) {
	case string:
		if x != "" {
			out = append(out, x)
		}
	case []any:
		for _, e := range x {
			out = appendTexts(out, e)
		}
	case map[string]any:
		for _, e := range x {
			out = appendTexts(out, e)
		}
	default:
	}

	return out
}

// cloneTree returns a deep copy of v, so that the suite sees a change that a
// rotator makes to its request.
func cloneTree(v provider.Value) provider.Value {
	if v == nil {
		return nil
	}

	out := make(provider.Value, len(v))
	for k, leaf := range v {
		out[k] = provider.Leaf{Value: cloneAnyValue(leaf.Value), Secret: leaf.Secret}
	}

	return out
}

func cloneAnyValue(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = cloneAnyValue(e)
		}

		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = cloneAnyValue(e)
		}

		return out
	default:
		return v
	}
}
