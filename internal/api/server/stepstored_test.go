package server_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// stepConfigs is a store of sign-in providers that answers only Get and List.
// Get returns the provider of byID, ErrProviderNotFound for another ID, or
// getErr. List returns list or listErr. Each other method panics, so a step
// check that calls one fails the test.
type stepConfigs struct {
	session.ProviderConfigStore

	byID    map[string]session.ProviderConfig
	list    []session.ProviderConfig
	getErr  error
	listErr error
}

// GetProviderConfig returns the provider id of byID.
func (s stepConfigs) GetProviderConfig(_ context.Context, id string) (session.ProviderConfig, error) {
	if s.getErr != nil {
		return session.ProviderConfig{}, s.getErr
	}

	if p, ok := s.byID[id]; ok {
		return p, nil
	}

	return session.ProviderConfig{}, session.ErrProviderNotFound
}

// ListProviderConfigs returns list.
func (s stepConfigs) ListProviderConfigs(context.Context) ([]session.ProviderConfig, error) {
	return s.list, s.listErr
}

// stepSecrets is a secret sealer that the step check never calls.
type stepSecrets struct{ session.SecretSealer }

// errStepProvidersDown is the error of a provider store that cannot answer.
var errStepProvidersDown = errors.New("provider store is down")

// storedProvider returns a stored provider id in mode. It is sound in the mode
// ModeOIDC. The other modes are for a read by ID, which looks at the mode only.
func storedProvider(id string, mode session.ProviderMode, enabled bool) session.ProviderConfig {
	return session.ProviderConfig{
		CreatedAt: time.Unix(1, 0), UpdatedAt: time.Unix(1, 0), ID: id, Mode: mode,
		Issuer: "https://" + id + ".idp.example", DisplayName: id,
		ClientID: "dustpan", SealedSecret: []byte("sealed"), Scopes: nil, Directory: nil, OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
			EmailClaim: "",
		}, CASServerURL: "", CASSubjectAttribute: "",
		HeaderPreset: "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "",
		HeaderKeyURL: "", HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil, Unreadable: nil,
		Version:    1,
		AutoCreate: false, Enabled: enabled,
	}
}

// stepCheckStored runs the fresh step check of a handler with no provider of
// the configuration and the stored providers of configs, for a person who
// signed in with provider and has the fresh fact of kind, now. The person
// has no factor.
func stepCheckStored(t *testing.T, configs stepConfigs, provider string, kind session.FreshKind) error {
	t.Helper()

	f := stepNoSSOFixture(t, stepPasskeys{PasskeyService: nil, held: nil, err: nil})

	admin, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Store: configs, Secrets: stepSecrets{SecretSealer: nil},
		Now: f.sessions.Now, Static: nil, Guard: nil, Logger: slog.New(slog.DiscardHandler),
		Egress:    egress.Rules{Allow: nil, LoopbackForTests: false},
		PublicURL: "https://dustpan.example", CASAllowed: nil, HeaderAllowed: nil, Directory: nil,
	})
	if err != nil {
		t.Fatalf("provider admin: %v", err)
	}

	apiserver.SetProviderAdminForTest(f.handler.Handler, admin)

	var caller sessionauth.Caller

	caller.Match.Session.Provider = provider
	caller.Match.Owner.Kind = principal.KindPerson
	caller.Match.Owner.ID = "prn-alice"
	caller.Fresh = sessionauth.FreshFact{MFAAt: time.Time{}, At: f.sessions.Now(), Kind: kind}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)

	return apiserver.CheckSignInFreshnessForTest(f.handler.Handler, req, &caller)
}

// TestFreshStepStoredProviders proves the rule of a stored sign-in provider:
// an OIDC or a CAS provider gives the SSO step, and a password counts while no
// stored provider is enabled.
func TestFreshStepStoredProviders(t *testing.T) {
	t.Parallel()

	for _, mode := range []session.ProviderMode{session.ModeOIDC, session.ModeCAS} {
		t.Run("an SSO fact of a stored provider in the mode "+string(mode), func(t *testing.T) {
			t.Parallel()

			configs := stepConfigs{
				ProviderConfigStore: nil,
				byID:                map[string]session.ProviderConfig{"beta": storedProvider("beta", mode, true)},
				list:                nil, getErr: nil, listErr: nil,
			}
			if err := stepCheckStored(t, configs, "beta", session.FreshSSO); err != nil {
				t.Fatalf("check = %v, want nil", err)
			}
		})
	}

	t.Run("only a stored LDAP provider", func(t *testing.T) {
		t.Parallel()

		dir := sessiontest.NewDirectoryConfig("dir", "ldaps://dir.example.org")
		configs := stepConfigs{
			ProviderConfigStore: nil, byID: map[string]session.ProviderConfig{"dir": dir},
			list: []session.ProviderConfig{dir}, getErr: nil, listErr: nil,
		}
		for _, id := range []string{"dir", localuser.ProviderID} {
			if err := stepCheckStored(t, configs, id, session.FreshPassword); err != nil {
				t.Errorf("password of %s: check = %v, want nil", id, err)
			}
		}
	})

	t.Run("a password while the stored providers are all disabled", func(t *testing.T) {
		t.Parallel()

		configs := stepConfigs{
			ProviderConfigStore: nil, byID: nil,
			list:   []session.ProviderConfig{storedProvider("beta", session.ModeOIDC, false)},
			getErr: nil, listErr: nil,
		}
		if err := stepCheckStored(t, configs, localuser.ProviderID, session.FreshPassword); err != nil {
			t.Fatalf("check = %v, want nil", err)
		}
	})
}

// TestFreshStepStoredProvidersHostile proves that each guard of the stored
// providers gives no step on its own: each case passes if its guard is
// removed.
func TestFreshStepStoredProvidersHostile(t *testing.T) {
	t.Parallel()

	dir := sessiontest.NewDirectoryConfig("dir", "ldaps://dir.example.org")
	damagedDir := dir
	damagedDir.Directory = nil
	oidc := storedProvider("beta", session.ModeOIDC, true)
	damaged := storedProvider("beta", session.ModeOIDC, true)
	damaged.Unreadable = []string{session.SettingScopes}
	none := stepConfigs{ProviderConfigStore: nil, byID: nil, list: nil, getErr: nil, listErr: nil}

	cases := []struct {
		name     string
		configs  stepConfigs
		provider string
		kind     session.FreshKind
		text     string
	}{
		{
			"a directory password while a stored SSO provider is enabled",
			stepConfigs{
				ProviderConfigStore: nil, byID: map[string]session.ProviderConfig{"dir": dir, "beta": oidc},
				list: []session.ProviderConfig{dir, oidc}, getErr: nil, listErr: nil,
			},
			"dir", session.FreshPassword, noFactorText,
		},
		{
			"a password with a damaged LDAP provider",
			stepConfigs{
				ProviderConfigStore: nil, byID: map[string]session.ProviderConfig{"dir": damagedDir},
				list: []session.ProviderConfig{damagedDir}, getErr: nil, listErr: nil,
			},
			localuser.ProviderID, session.FreshPassword, noFactorText,
		},
		{
			"a password while a stored SSO provider is enabled",
			stepConfigs{
				ProviderConfigStore: nil,
				byID:                nil,
				list:                []session.ProviderConfig{oidc},
				getErr:              nil,
				listErr:             nil,
			},
			localuser.ProviderID,
			session.FreshPassword,
			noFactorText,
		},
		{
			"a password while the only stored provider is damaged",
			stepConfigs{
				ProviderConfigStore: nil, byID: nil, list: []session.ProviderConfig{damaged}, getErr: nil, listErr: nil,
			},
			localuser.ProviderID, session.FreshPassword, noFactorText,
		},
		{
			"a password when the stored providers cannot be read",
			stepConfigs{ProviderConfigStore: nil, byID: nil, list: nil, getErr: nil, listErr: errStepProvidersDown},
			localuser.ProviderID, session.FreshPassword, errStepProvidersDown.Error(),
		},
		{
			"a passkey when the stored provider of the session cannot be read",
			stepConfigs{ProviderConfigStore: nil, byID: nil, list: nil, getErr: errStepProvidersDown, listErr: nil},
			"beta", session.FreshPasskey, errStepProvidersDown.Error(),
		},
		{
			"an SSO fact of a stored plain OAuth 2.0 provider",
			stepConfigs{
				ProviderConfigStore: nil,
				byID: map[string]session.ProviderConfig{
					"hub": storedProvider("hub", session.ModeOAuth, true),
				},
				list:    nil,
				getErr:  nil,
				listErr: nil,
			},
			"hub",
			session.FreshSSO,
			noFactorText,
		},
		{
			"an SSO fact of a stored provider of a trusted header",
			stepConfigs{
				ProviderConfigStore: nil,
				byID: map[string]session.ProviderConfig{
					"iap": storedProvider("iap", session.ModeHeader, true),
				},
				list:    nil,
				getErr:  nil,
				listErr: nil,
			},
			"iap",
			session.FreshSSO,
			noFactorText,
		},
		{
			"an SSO fact of a stored LDAP provider",
			stepConfigs{
				ProviderConfigStore: nil,
				byID: map[string]session.ProviderConfig{
					"dir": storedProvider("dir", session.ModeLDAP, true),
				},
				list: nil, getErr: nil, listErr: nil,
			},
			"dir", session.FreshSSO, "sign in again",
		},
		{
			"an SSO fact of a stored provider with the ID of the dev sign-in",
			stepConfigs{
				ProviderConfigStore: nil,
				byID: map[string]session.ProviderConfig{
					session.DevProviderID: storedProvider(session.DevProviderID, session.ModeOIDC, true),
				},
				list: nil, getErr: nil, listErr: nil,
			},
			session.DevProviderID, session.FreshSSO, "a change needs a console session",
		},
		{
			"a passkey of a provider that is not stored", none, "gone", session.FreshPasskey,
			"a change needs a console session",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := stepCheckStored(t, tc.configs, tc.provider, tc.kind)
			if err == nil || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("check = %v, want a refusal with %q", err, tc.text)
			}
		})
	}
}
