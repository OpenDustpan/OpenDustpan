package providertest_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/profileproviders/oidc"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/provider"
	"opendustpan.org/opendustpan/pkg/profile/provider/providertest"
)

const (
	audience = "deployment"
	marker   = "private-test-marker"
)

func clock() time.Time { return time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC) }

var errRead = errors.New(marker)

type source struct {
	token profile.Token
	err   error
	slow  bool
}

func (s *source) Token(ctx context.Context, _ string, _ time.Duration) (profile.Token, error) {
	if s.slow {
		<-ctx.Done()

		return profile.Token{}, fmt.Errorf("%s: %w", marker, ctx.Err())
	}

	return s.token, s.err
}

func noOrigin() provider.Origin {
	var o provider.Origin

	return o
}

func environment(s *source) providertest.Env {
	return providertest.Env{
		Inputs: provider.Value{oidc.InputAudience: {Value: audience, Secret: false}},
		Tokens: s, Origin: noOrigin(), Secrets: []string{marker},
	}
}

func TestRunProviderConformance(t *testing.T) {
	t.Parallel()

	var token, empty profile.Token
	token.Value = marker
	token.Subject = "operator"
	token.Audience = audience
	token.ExpiresAt = clock().Add(oidc.DefaultLifetime)

	providertest.RunProvider(t, &providertest.Harness{
		New: func(*testing.T) provider.Provider { return oidc.New(clock) },
		Now: clock, Audience: audience, NeedsOrigin: false,
		Valid: func(*testing.T) providertest.Env {
			return environment(&source{token: token, err: nil, slow: false})
		},
		Slow: func(*testing.T) providertest.Env {
			return environment(&source{token: empty, err: nil, slow: true})
		},
		CheckResult: func(t *testing.T, _ providertest.Env, res provider.Result) {
			t.Helper()

			if res.Value[oidc.OutputToken] != (provider.Leaf{Value: marker, Secret: true}) ||
				res.Value[oidc.OutputAudience].Value != audience || res.Identity != token.Subject ||
				!res.Expires.Equal(token.ExpiresAt) {
				t.Error("the login result does not match the issued token")
			}
		},
		Refused: []provider.Value{
			{oidc.InputAudience: {Value: "invalid\x00audience", Secret: false}},
			{
				oidc.InputAudience:      {Value: audience, Secret: false},
				oidc.InputTokenLifetime: {Value: "2h", Secret: false},
			},
		},
		Errors: []providertest.ErrorCase{
			{Name: "wrong audience", Want: provider.ErrUnavailable, Env: func(*testing.T) providertest.Env {
				bad := token
				bad.Audience = "another"
				return environment(&source{token: bad, err: nil, slow: false})
			}},
			{Name: "expired at issue", Want: provider.ErrUnavailable, Env: func(*testing.T) providertest.Env {
				bad := token
				bad.ExpiresAt = clock()
				return environment(&source{token: bad, err: nil, slow: false})
			}},
			{Name: "expiry past lifetime", Want: provider.ErrUnavailable, Env: func(*testing.T) providertest.Env {
				bad := token
				bad.ExpiresAt = clock().Add(oidc.DefaultLifetime + 2*time.Minute)
				return environment(&source{token: bad, err: nil, slow: false})
			}},
			{Name: "issuer read failed", Want: provider.ErrUnavailable, Env: func(*testing.T) providertest.Env {
				return environment(&source{token: empty, err: errRead, slow: false})
			}},
		},
	})

	t.Run("secret input", testSecretInput)
}

// The OIDC adapter has no secret input. This adapter lets every input pass
// Check and echoes the input on failure to exercise the registry alone.
type echoProvider struct {
	calls atomic.Int32
}

func (*echoProvider) Kind() provider.Kind        { return provider.KindSecrets }
func (*echoProvider) Adapter() string            { return "echo" }
func (*echoProvider) Check(provider.Value) error { return nil }

func (*echoProvider) Spec() provider.Spec {
	return provider.Spec{
		Inputs: []provider.Field{{
			Name: "key", Type: provider.TypeString, Required: true, Secret: true, Description: "The lookup key.",
		}},
		Outputs: nil, MintsTokens: false,
	}
}

func (p *echoProvider) Open(_ context.Context, r provider.Request) (provider.Result, error) {
	p.calls.Add(1)

	key := r.Inputs["key"].Value

	return provider.Result{}, fmt.Errorf("%w: %v\r\n\x00\x1b\u2028%v", provider.ErrRemoteDenied, key, key)
}

func testSecretInput(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		secret  bool
		want    error
		calls   int32
		message string
	}{
		{"literal", false, profile.ErrInvalid, 0, profile.ErrInvalid.Error() + ": the input key must come from a secret"},
		{"masked", true, provider.ErrRemoteDenied, 1, provider.ErrRemoteDenied.Error() + ": [secret]     [secret]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			adapter := &echoProvider{calls: atomic.Int32{}}
			registry, err := provider.NewRegistry(
				clock,
				provider.Adapters{Providers: []provider.Provider{adapter}, Rotators: nil},
			)
			if err != nil {
				t.Fatal("cannot register the test adapter")
			}

			block := provider.Block{
				Name: "lookup", Use: "secrets/echo", Login: "", Timeout: 0, Origin: noOrigin(),
				Inputs: provider.Value{"key": {Value: marker, Secret: tc.secret}},
			}
			out, err := registry.Run(
				t.Context(),
				[]provider.Block{block},
				provider.Call{Claims: nil, Tokens: nil, Late: nil, Limit: 0},
			)

			var failure *provider.BlockError
			if !errors.As(err, &failure) || !errors.Is(failure.Err, tc.want) || failure.Block != block.Name ||
				failure.Use != block.Use || failure.Message != tc.message || strings.Contains(err.Error(), marker) {
				t.Error("Run returned the wrong block error or exposed the input")
			}

			if adapter.calls.Load() != tc.calls || out.Results != nil || len(out.Tokens) != 0 {
				t.Error("Run made an unexpected call or returned partial results")
			}
		})
	}
}
