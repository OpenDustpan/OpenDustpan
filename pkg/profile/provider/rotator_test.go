package provider_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/provider"
)

const rotatorSecret = "rotator-secret-marker"

// errRemoteText stands for the text of an error of a remote system.
var errRemoteText = errors.New("remote error")

func rotatorSpec() provider.RotatorSpec {
	return provider.RotatorSpec{
		Inputs: []provider.Field{
			{Name: "user", Type: provider.TypeString, Description: "The user.", Required: true, Secret: false},
			{Name: "key", Type: provider.TypeString, Description: "The managing key.", Required: true, Secret: true},
		},
		Targets: []string{"user"},
		Outputs: []provider.Field{
			{Name: "user", Type: provider.TypeString, Description: "The user.", Required: true, Secret: false},
			{Name: "password", Type: provider.TypeString, Description: "The password.", Required: true, Secret: true},
		},
		ServerMade: []string{"password"},
		Slots:      2,
	}
}

func rotateRequest() provider.RotateRequest {
	return provider.RotateRequest{
		RotationID: "rot-1",
		Inputs: provider.Value{
			"user": {Value: "app", Secret: false},
			"key":  {Value: rotatorSecret, Secret: true},
		},
		State:      nil,
		Login:      nil,
		Credential: provider.Value{"password": {Value: rotatorSecret + "-new", Secret: true}},
		Slot:       1,
	}
}

func TestCheckRotatorSpec(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		mod  func(s *provider.RotatorSpec)
		want error
		name string
	}{
		{func(*provider.RotatorSpec) {}, nil, "valid"},
		{func(s *provider.RotatorSpec) { s.Slots = 0 }, nil, "no slots"},
		{func(s *provider.RotatorSpec) { s.Slots = provider.MaxSlots }, nil, "most slots"},
		{func(s *provider.RotatorSpec) { s.Slots = 1 }, profile.ErrInvalid, "one slot"},
		{func(s *provider.RotatorSpec) { s.Slots = -1 }, profile.ErrInvalid, "negative slots"},
		{func(s *provider.RotatorSpec) { s.Slots = provider.MaxSlots + 1 }, profile.ErrInvalid, "too many slots"},
		{func(s *provider.RotatorSpec) { s.Targets = []string{"key"} }, profile.ErrInvalid, "secret target"},
		{func(s *provider.RotatorSpec) { s.Targets = []string{"host"} }, profile.ErrInvalid, "unknown target"},
		{func(s *provider.RotatorSpec) { s.Targets = []string{"user", "user"} }, profile.ErrInvalid, "target repeats"},
		{func(s *provider.RotatorSpec) { s.ServerMade = []string{"user"} }, profile.ErrInvalid, "plain server-made"},
		{func(s *provider.RotatorSpec) { s.ServerMade = []string{"token"} }, profile.ErrInvalid, "unknown server-made"},
		{func(s *provider.RotatorSpec) { s.Outputs[1].Type = provider.TypeMap }, profile.ErrInvalid, "server-made map"},
		{
			func(s *provider.RotatorSpec) { s.Outputs[1].Secret = false; s.ServerMade = nil }, profile.ErrInvalid,
			"no secret output",
		},
		{func(s *provider.RotatorSpec) { s.Inputs[0].Name = "a b" }, profile.ErrInvalid, "bad input name"},
		{
			func(s *provider.RotatorSpec) { s.Outputs = append(s.Outputs, s.Outputs[0]) }, profile.ErrInvalid,
			"output repeats",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := rotatorSpec()
			tc.mod(&s)

			err := provider.CheckRotatorSpec(&s)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Errorf("CheckRotatorSpec = %v, want %v", err, tc.want)
			}
		})
	}
}

// hostileRequests are requests that each check of a request refuses. Each
// one holds the secret marker, so a message that echoes a value fails.
func hostileRequests() map[string]func(r *provider.RotateRequest) {
	return map[string]func(r *provider.RotateRequest){
		"empty rotation ID":  func(r *provider.RotateRequest) { r.RotationID = "" },
		"rotation ID secret": func(r *provider.RotateRequest) { r.RotationID = rotatorSecret + "/x" },
		"rotation ID CRLF":   func(r *provider.RotateRequest) { r.RotationID = "rot\r\n1" },
		"long rotation ID": func(r *provider.RotateRequest) {
			r.RotationID = strings.Repeat("a", provider.MaxRotationIDBytes+1)
		},
		"negative slot":   func(r *provider.RotateRequest) { r.Slot = -1 },
		"slot past slots": func(r *provider.RotateRequest) { r.Slot = 2 },
		"plain secret":    func(r *provider.RotateRequest) { r.Inputs["key"] = provider.Leaf{Value: rotatorSecret, Secret: false} },
		"missing input":   func(r *provider.RotateRequest) { delete(r.Inputs, "user") },
		"unknown input": func(r *provider.RotateRequest) {
			r.Inputs[rotatorSecret+" x"] = provider.Leaf{Value: "x", Secret: false}
		},
		"no credential": func(r *provider.RotateRequest) { r.Credential = nil },
		"plain credential": func(r *provider.RotateRequest) {
			r.Credential["password"] = provider.Leaf{Value: rotatorSecret, Secret: false}
		},
		"empty credential": func(r *provider.RotateRequest) { r.Credential["password"] = provider.Leaf{Value: "", Secret: true} },
		"credential is map": func(r *provider.RotateRequest) {
			r.Credential["password"] = provider.Leaf{Value: map[string]any{}, Secret: true}
		},
		"extra credential": func(r *provider.RotateRequest) {
			r.Credential["user"] = provider.Leaf{Value: rotatorSecret, Secret: true}
		},
		"state name secret": func(r *provider.RotateRequest) {
			r.State = provider.Value{rotatorSecret + " x": {Value: "x", Secret: false}}
		},
		"state holds a pointer": func(r *provider.RotateRequest) {
			r.State = provider.Value{"s": {Value: &struct{}{}, Secret: false}}
		},
	}
}

func TestCheckRotateRequest(t *testing.T) {
	t.Parallel()

	spec := rotatorSpec()

	valid := rotateRequest()
	if err := provider.CheckRotateRequest(&spec, &valid); err != nil {
		t.Fatalf("CheckRotateRequest refused a valid request: %v", err)
	}

	for name, mod := range hostileRequests() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			req := rotateRequest()
			mod(&req)

			err := provider.CheckRotateRequest(&spec, &req)
			if !errors.Is(err, profile.ErrInvalid) {
				t.Fatalf("CheckRotateRequest = %v, want ErrInvalid", err)
			}

			if strings.Contains(err.Error(), rotatorSecret) {
				t.Error("the error message holds a value of the request")
			}
		})
	}

	t.Run("credential for a rotator that makes its own", func(t *testing.T) {
		t.Parallel()

		own := rotatorSpec()
		own.ServerMade = nil
		req := rotateRequest()

		if err := provider.CheckRotateRequest(&own, &req); !errors.Is(err, profile.ErrInvalid) {
			t.Errorf("CheckRotateRequest = %v, want ErrInvalid", err)
		}
	})

	t.Run("slot of a rotator with no slots", func(t *testing.T) {
		t.Parallel()

		none := rotatorSpec()
		none.Slots = 0
		req := rotateRequest()

		if err := provider.CheckRotateRequest(&none, &req); !errors.Is(err, profile.ErrInvalid) {
			t.Errorf("CheckRotateRequest = %v, want ErrInvalid", err)
		}
	})
}

func retireRequest() provider.RetireRequest {
	r := rotateRequest()

	return provider.RetireRequest{
		RotationID: r.RotationID, Inputs: r.Inputs, State: nil, Login: nil, Slot: 0,
		Credential: provider.Value{
			"user":     {Value: "app", Secret: false},
			"password": {Value: rotatorSecret + "-old", Secret: true},
		},
	}
}

func TestCheckRetireRequest(t *testing.T) {
	t.Parallel()

	spec := rotatorSpec()

	for _, tc := range []struct {
		mod  func(r *provider.RetireRequest)
		want error
		name string
	}{
		{func(*provider.RetireRequest) {}, nil, "valid"},
		{func(r *provider.RetireRequest) { r.RotationID = "" }, profile.ErrInvalid, "empty rotation ID"},
		{func(r *provider.RetireRequest) { r.Slot = 5 }, profile.ErrInvalid, "slot past slots"},
		{func(r *provider.RetireRequest) { r.Credential = nil }, profile.ErrInvalid, "no credential"},
		{func(r *provider.RetireRequest) {
			r.Credential["password"] = provider.Leaf{Value: rotatorSecret, Secret: false}
		}, profile.ErrInvalid, "plain credential"},
		{func(r *provider.RetireRequest) {
			r.Credential[rotatorSecret+" x"] = provider.Leaf{Value: "x", Secret: true}
		}, profile.ErrInvalid, "unknown output"},
		{func(r *provider.RetireRequest) {
			r.Inputs = provider.Value{"user": {Value: "app", Secret: false}}
		}, profile.ErrInvalid, "missing input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := retireRequest()
			tc.mod(&req)

			err := provider.CheckRetireRequest(&spec, &req)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("CheckRetireRequest = %v, want %v", err, tc.want)
			}

			if err != nil && strings.Contains(err.Error(), rotatorSecret) {
				t.Error("the error message holds a value of the request")
			}
		})
	}
}

func validRotation() provider.Rotation {
	return provider.Rotation{
		Credential: provider.Value{
			"user":     {Value: "app", Secret: false},
			"password": {Value: rotatorSecret + "-new", Secret: true},
		},
		State:    provider.Value{"generation": {Value: 1.0, Secret: false}},
		Identity: "app",
	}
}

func TestCheckRotation(t *testing.T) {
	t.Parallel()

	spec := rotatorSpec()
	req := rotateRequest()

	for _, tc := range []struct {
		mod  func(r *provider.Rotation)
		want error
		name string
	}{
		{func(*provider.Rotation) {}, nil, "valid"},
		{func(r *provider.Rotation) {
			r.Credential["password"] = provider.Leaf{Value: rotatorSecret + "-new", Secret: false}
		}, provider.ErrAdapter, "secret output with no mark"},
		{func(r *provider.Rotation) {
			r.Credential["password"] = provider.Leaf{Value: "another", Secret: true}
		}, provider.ErrAdapter, "another credential than the server made"},
		{func(r *provider.Rotation) {
			r.Credential["password"] = provider.Leaf{Value: map[string]any{}, Secret: true}
		}, provider.ErrAdapter, "server-made output is a map"},
		{func(r *provider.Rotation) { delete(r.Credential, "user") }, provider.ErrAdapter, "missing output"},
		{func(r *provider.Rotation) {
			r.Credential["token"] = provider.Leaf{Value: "x", Secret: true}
		}, provider.ErrAdapter, "unknown output"},
		{
			func(r *provider.Rotation) { r.Identity = "app " + rotatorSecret + "-new" }, provider.ErrAdapter,
			"identity holds the credential",
		},
		{func(r *provider.Rotation) {
			r.State = provider.Value{"seed": {Value: "s3cr3t-state", Secret: true}}
			r.Identity = "s3cr3t-state"
		}, provider.ErrAdapter, "identity holds a secret of the state"},
		{func(r *provider.Rotation) {
			r.State = provider.Value{"bad name": {Value: "x", Secret: false}}
		}, provider.ErrAdapter, "bad state name"},
		{func(r *provider.Rotation) {
			r.State = provider.Value{"s": {Value: []string{"x"}, Secret: false}}
		}, provider.ErrAdapter, "state holds a shared slice"},
		{func(r *provider.Rotation) {
			r.State = provider.Value{"s": {Value: strings.Repeat("a", provider.MaxResultBytes), Secret: false}}
		}, provider.ErrTooLarge, "too large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rot := validRotation()
			tc.mod(&rot)

			err := provider.CheckRotation(&spec, &req, &rot)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Errorf("CheckRotation = %v, want %v", err, tc.want)
			}
		})
	}
}

// hostileRotator skips every check of its own, so that a test shows the
// checks of the registry alone.
type hostileRotator struct {
	rotate func(ctx context.Context, r provider.RotateRequest) (provider.Rotation, error)
	retire func(ctx context.Context, r provider.RetireRequest) error
	name   string
	calls  atomic.Int32
}

func (h *hostileRotator) Adapter() string          { return h.name }
func (*hostileRotator) Spec() provider.RotatorSpec { return rotatorSpec() }
func (*hostileRotator) Check(provider.Value) error { return nil }

func (h *hostileRotator) Rotate(ctx context.Context, r provider.RotateRequest) (provider.Rotation, error) {
	h.calls.Add(1)

	return h.rotate(ctx, r)
}

func (h *hostileRotator) Retire(ctx context.Context, r provider.RetireRequest) error {
	h.calls.Add(1)

	return h.retire(ctx, r)
}

func newHostile(
	rotate func(ctx context.Context, r provider.RotateRequest) (provider.Rotation, error),
	retire func(ctx context.Context, r provider.RetireRequest) error,
) *hostileRotator {
	if rotate == nil {
		rotate = func(context.Context, provider.RotateRequest) (provider.Rotation, error) {
			return validRotation(), nil
		}
	}

	if retire == nil {
		retire = func(context.Context, provider.RetireRequest) error { return nil }
	}

	return &hostileRotator{rotate: rotate, retire: retire, name: "hostile", calls: atomic.Int32{}}
}

func rotatorRegistry(t *testing.T, rs ...provider.Rotator) *provider.Registry {
	t.Helper()

	r, err := provider.NewRegistry(clock, provider.Adapters{Providers: nil, Rotators: rs})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	return r
}

func TestNewRegistryRotators(t *testing.T) {
	t.Parallel()

	withSpec := func(mod func(s *provider.RotatorSpec)) provider.Rotator {
		return &specRotator{hostileRotator: newHostile(nil, nil), mod: mod}
	}

	for _, tc := range []struct {
		a    provider.Adapters
		want error
		name string
	}{
		{provider.Adapters{Providers: nil, Rotators: []provider.Rotator{newHostile(nil, nil)}}, nil, "one rotator"},
		{
			provider.Adapters{Providers: nil, Rotators: []provider.Rotator{newHostile(nil, nil), newHostile(nil, nil)}},
			profile.ErrConflict, "two rotators with one name",
		},
		{
			provider.Adapters{
				Providers: []provider.Provider{named("hostile", provider.KindSecrets)},
				Rotators:  []provider.Rotator{newHostile(nil, nil)},
			},
			nil, "a provider and a rotator with one name",
		},
		{provider.Adapters{Providers: nil, Rotators: []provider.Rotator{nil}}, profile.ErrInvalid, "nil rotator"},
		{
			provider.Adapters{Providers: nil, Rotators: []provider.Rotator{&specRotator{
				hostileRotator: badName(), mod: func(*provider.RotatorSpec) {},
			}}},
			profile.ErrInvalid, "bad name",
		},
		{
			provider.Adapters{Providers: nil, Rotators: []provider.Rotator{withSpec(func(s *provider.RotatorSpec) {
				s.Slots = 1
			})}},
			profile.ErrInvalid, "bad spec",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := provider.NewRegistry(clock, tc.a)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Errorf("NewRegistry = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestRegistryRotatorSpec(t *testing.T) {
	t.Parallel()

	{
		r := rotatorRegistry(t, newHostile(nil, nil))

		spec, err := r.RotatorSpec("hostile")
		if err != nil {
			t.Fatalf("RotatorSpec: %v", err)
		}

		spec.Outputs[1].Secret = false
		spec.ServerMade[0] = "user"

		again, err := r.RotatorSpec("hostile")
		if err != nil || !again.Outputs[1].Secret || again.ServerMade[0] != "password" {
			t.Error("a change of the returned spec reached the registry")
		}

		if got := r.Rotators(); len(got) != 1 || got[0] != "hostile" {
			t.Errorf("Rotators = %v", got)
		}

		for _, name := range []string{"other", "a/b", ""} {
			if _, err := r.RotatorSpec(name); !errors.Is(err, provider.ErrUnknownProvider) ||
				!errors.Is(err, profile.ErrInvalid) {
				t.Errorf("RotatorSpec(%q) = %v, want ErrUnknownProvider", name, err)
			}
		}
	}
}

// specRotator changes the spec of a hostile rotator.
type specRotator struct {
	*hostileRotator

	mod func(s *provider.RotatorSpec)
}

func badName() *hostileRotator {
	h := newHostile(nil, nil)
	h.name = "a/b"

	return h
}

func (s *specRotator) Spec() provider.RotatorSpec {
	spec := rotatorSpec()
	s.mod(&spec)

	return spec
}

func TestRegistryRotateRefusesBeforeTheCall(t *testing.T) {
	t.Parallel()

	for name, mod := range hostileRequests() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rot := newHostile(nil, nil)
			req := rotateRequest()
			mod(&req)

			got, err := rotatorRegistry(t, rot).Rotate(t.Context(), "hostile", req)
			if !errors.Is(err, profile.ErrInvalid) || rot.calls.Load() != 0 {
				t.Fatalf("Rotate = %v with %d calls, want ErrInvalid and no call", err, rot.calls.Load())
			}

			if strings.Contains(err.Error(), rotatorSecret) || got.Credential != nil || got.State != nil {
				t.Error("Rotate echoed the request or returned a partial rotation")
			}
		})
	}
}

func TestRegistryRefusesAnUnknownRotator(t *testing.T) {
	t.Parallel()

	t.Run("unknown rotator", func(t *testing.T) {
		t.Parallel()

		_, err := rotatorRegistry(t).Rotate(t.Context(), "hostile", rotateRequest())
		if !errors.Is(err, provider.ErrUnknownProvider) {
			t.Errorf("Rotate = %v, want ErrUnknownProvider", err)
		}
	})

	t.Run("retire", func(t *testing.T) {
		t.Parallel()

		rot := newHostile(nil, nil)
		req := retireRequest()
		req.Credential = nil

		err := rotatorRegistry(t, rot).Retire(t.Context(), "hostile", req)
		if !errors.Is(err, profile.ErrInvalid) || rot.calls.Load() != 0 {
			t.Errorf("Retire = %v with %d calls, want ErrInvalid and no call", err, rot.calls.Load())
		}

		if err := rotatorRegistry(t).Retire(t.Context(), "hostile", retireRequest()); !errors.Is(
			err, provider.ErrUnknownProvider,
		) {
			t.Errorf("Retire = %v, want ErrUnknownProvider", err)
		}
	})
}

func TestRegistryRotateChecksTheRotator(t *testing.T) {
	t.Parallel()

	leak := fmt.Errorf("%w: the remote said %s and %s-new\r\nX", errRemoteText, rotatorSecret, rotatorSecret)

	for _, tc := range []struct {
		rotate func(ctx context.Context, r provider.RotateRequest) (provider.Rotation, error)
		want   error
		name   string
	}{
		{nil, nil, "valid"},
		{func(context.Context, provider.RotateRequest) (provider.Rotation, error) {
			rot := validRotation()
			rot.Credential["password"] = provider.Leaf{Value: "another", Secret: true}

			return rot, nil
		}, provider.ErrAdapter, "a credential that the server did not make"},
		{func(context.Context, provider.RotateRequest) (provider.Rotation, error) {
			rot := validRotation()
			rot.Credential["password"] = provider.Leaf{Value: rotatorSecret + "-new", Secret: false}

			return rot, nil
		}, provider.ErrAdapter, "a credential with no secret mark"},
		{func(context.Context, provider.RotateRequest) (provider.Rotation, error) {
			return provider.Rotation{}, errors.Join(provider.ErrRemoteDenied, leak)
		}, provider.ErrRemoteDenied, "a message with secrets"},
		{func(context.Context, provider.RotateRequest) (provider.Rotation, error) {
			return provider.Rotation{}, leak
		}, provider.ErrAdapter, "an error of no class"},
		{func(context.Context, provider.RotateRequest) (provider.Rotation, error) {
			panic(rotatorSecret)
		}, provider.ErrAdapter, "a panic"},
		{func(_ context.Context, r provider.RotateRequest) (provider.Rotation, error) {
			r.Inputs["user"] = provider.Leaf{Value: "changed", Secret: false}
			r.Credential["password"] = provider.Leaf{Value: "changed", Secret: true}

			return provider.Rotation{}, provider.ErrUnavailable
		}, provider.ErrUnavailable, "a change of the request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := rotateRequest()

			got, err := rotatorRegistry(t, newHostile(tc.rotate, nil)).Rotate(t.Context(), "hostile", req)
			checkRotateFailure(t, got, err, tc.want)

			if req.Inputs["user"].Value != "app" || req.Credential["password"].Value != rotatorSecret+"-new" {
				t.Error("the rotator changed the request of the caller")
			}
		})
	}
}

func TestRegistryRotateDeadline(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		block := func(ctx context.Context) { <-ctx.Done(); <-release }
		rot := newHostile(
			func(ctx context.Context, _ provider.RotateRequest) (provider.Rotation, error) {
				block(ctx)
				return validRotation(), nil
			},
			func(ctx context.Context, _ provider.RetireRequest) error { block(ctx); return nil },
		)
		r := rotatorRegistry(t, rot)
		start := time.Now()

		// A rotator that ignores its deadline cannot hold the caller past
		// MaxTimeout.
		if _, err := r.Rotate(t.Context(), "hostile", rotateRequest()); !errors.Is(err, provider.ErrUnavailable) {
			t.Errorf("Rotate = %v, want ErrUnavailable", err)
		}

		if err := r.Retire(t.Context(), "hostile", retireRequest()); !errors.Is(err, provider.ErrUnavailable) {
			t.Errorf("Retire = %v, want ErrUnavailable", err)
		}

		if since := time.Since(start); since > 2*provider.MaxTimeout {
			t.Errorf("the calls took %v", since)
		}

		// Let the goroutines of the rotator end inside the bubble.
		close(release)
		synctest.Wait()
	})
}

// checkRotateFailure fails t when err is not of the class want, or when a
// failure returned a partial rotation or a message with a secret.
func checkRotateFailure(t *testing.T, got provider.Rotation, err, want error) {
	t.Helper()

	if !errors.Is(err, want) || (want == nil) != (err == nil) {
		t.Fatalf("Rotate = %v, want %v", err, want)
	}

	if err == nil {
		return
	}

	if got.Credential != nil || got.State != nil || got.Identity != "" {
		t.Error("Rotate returned a partial rotation on failure")
	}

	if strings.Contains(err.Error(), rotatorSecret) || strings.ContainsAny(err.Error(), "\r\n") {
		t.Error("the error message holds a secret or a control character")
	}
}
