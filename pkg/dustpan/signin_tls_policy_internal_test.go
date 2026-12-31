package dustpan

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/oauth"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// TestSignInProvidersUseTheServerPolicy proves that the server gives its TLS
// version policy to the configured OpenID Connect provider and to both
// kinds of stored provider. The provider speaks only TLS 1.2. Remove the
// policy from one of the three and its key case fails.
func TestSignInProvidersUseTheServerPolicy(t *testing.T) {
	t.Parallel()

	// The provider speaks only TLS 1.2: the same version as the minimum.
	version := uint16(tls.VersionTLS12)
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{MinVersion: version, MaxVersion: version}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	dest := srv.Listener.Addr().String()

	for _, tc := range []struct {
		name string
		keys []string
		want signInOutcome
	}{
		{"no key", nil, signInRefused},
		{"key of the provider", []string{dest}, signInVersionPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			policy, err := tlspolicy.New(false, tc.keys)
			if err != nil {
				t.Fatal(err)
			}

			checkConfiguredProvider(t, srv.URL, policy, tc.want)
			checkStoredProviders(t, srv.URL, policy, tc.want)
		})
	}
}

// signInOutcome is the result that a test case expects from a sign-in.
type signInOutcome string

const (
	// signInRefused is a refusal on the TLS version.
	signInRefused signInOutcome = "refused"
	// signInVersionPassed is a handshake that passes the version check and
	// fails on the certificate after it.
	signInVersionPassed signInOutcome = "passed"
)

func checkConfiguredProvider(t *testing.T, issuer string, policy tlspolicy.Policy, want signInOutcome) {
	t.Helper()

	provider, err := signInProvider(OIDCProvider{
		HTTPClient: nil, ID: "corp", DisplayName: "Corp", Issuer: issuer, ClientID: "dustpan",
		ClientSecret: "not-a-secret", Scopes: nil, AutoCreate: false,
	}, "https://dustpan.example", providerDeps{
		now: time.Now, tls: policy, enabled: func(context.Context) (bool, error) { return true, nil },
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, err = provider.Method.Begin(t.Context(), session.BeginInput{ProviderID: "corp", State: "state", Fresh: false})
	checkSignInRefusal(t, "configured provider", err, want)
}

func checkStoredProviders(t *testing.T, issuer string, policy tlspolicy.Policy, want signInOutcome) {
	t.Helper()

	stored := newStoredProviders(&storedProvidersConfig{
		CASAllowed: nil, HeaderAllowed: nil,
		Admin: nil, HTTPClient: nil, TLS: policy, Now: time.Now, Tickets: nil, RootCAs: nil,
		Base: "https://dustpan.example", Loopback: false,
	})

	openID, err := stored.openIDClient(storedRecord("stored", session.ModeOIDC, issuer, session.OAuthSettings{
		AuthorizationURL: "", TokenURL: "", UserinfoURL: "",
		NameClaim: "", UsernameClaim: "", EmailClaim: "",
	}), "not-a-secret")
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = openID.Begin(t.Context(), oauth.Options{State: "state", MaxAge: 0, HasMaxAge: false})
	checkSignInRefusal(t, "stored OpenID Connect provider", err, want)

	plain, err := stored.plainClient(storedRecord("plain", session.ModeOAuth, "", session.OAuthSettings{
		AuthorizationURL: issuer + "/authorize", TokenURL: issuer + "/token", UserinfoURL: issuer + "/userinfo",
		NameClaim: "", UsernameClaim: "", EmailClaim: "",
	}), "not-a-secret")
	if err != nil {
		t.Fatal(err)
	}

	_, pending, err := plain.Begin(t.Context(), oauth.Options{State: "state", MaxAge: 0, HasMaxAge: false})
	if err != nil {
		t.Fatal(err)
	}

	_, err = plain.Finish(t.Context(), "code", pending)
	checkSignInRefusal(t, "stored OAuth provider", err, want)
}

// storedRecord returns the record of a stored provider with id, mode, issuer
// and the endpoints of settings.
func storedRecord(
	id string, mode session.ProviderMode, issuer string, settings session.OAuthSettings,
) *session.ProviderConfig {
	return &session.ProviderConfig{
		CreatedAt:           time.Time{},
		UpdatedAt:           time.Time{},
		ID:                  id,
		Mode:                mode,
		Issuer:              issuer,
		DisplayName:         id,
		ClientID:            "dustpan",
		SealedSecret:        nil,
		Scopes:              nil,
		OAuth:               settings,
		CASServerURL:        "",
		CASSubjectAttribute: "",
		HeaderPreset:        "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "",
		HeaderKeyURL: "", HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil, Unreadable: nil,
		Version:    1,
		AutoCreate: false,
		Enabled:    true,
	}
}

func checkSignInRefusal(t *testing.T, name string, err error, want signInOutcome) {
	t.Helper()

	refused := want == signInRefused

	if err == nil {
		t.Fatalf("%s: a provider with an unknown certificate passed", name)
	}

	if errors.Is(err, tlspolicy.ErrVersionRefused) != refused {
		t.Fatalf("%s: version refusal = %v, want %v", name, err, refused)
	}

	if !refused && !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("%s: want the certificate check after TLS 1.2, got %v", name, err)
	}
}
