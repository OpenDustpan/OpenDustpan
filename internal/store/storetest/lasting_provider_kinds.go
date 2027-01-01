package storetest

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// corpOf returns the provider corp of the kind mode.
func corpOf(t *testing.T, mode session.ProviderMode, enabled bool) session.ProviderConfig {
	t.Helper()

	return providerOfKind(t, corp, mode, enabled)
}

// providerOfKind gives each LDAP provider its own directory URL.
func providerOfKind(t *testing.T, id string, mode session.ProviderMode, enabled bool) session.ProviderConfig {
	t.Helper()

	p := corpProvider(enabled)
	p.ID = id
	switch mode {
	case session.ModeOIDC:
		return p
	case session.ModeCAS:
		setCASProvider(&p)
	case session.ModeHeader:
		setHeaderProvider(&p)
	case session.ModeOAuth:
		p.Mode, p.Issuer = mode, ""
		p.OAuth.AuthorizationURL = "https://corp.idp.example/authorize"
		p.OAuth.TokenURL = "https://corp.idp.example/token"
		p.OAuth.UserinfoURL = "https://corp.idp.example/user"
		p.OAuth.NameClaim, p.OAuth.UsernameClaim, p.OAuth.EmailClaim = "name", "login", "email"
	case session.ModeLDAP:
		p = sessiontest.NewDirectoryConfig(id, "ldaps://"+id+".example.org")
		p.Enabled = enabled
	case session.ModeSAML:
		t.Fatalf("mode %q has no stored provider", mode)
	default:
		t.Fatalf("unknown provider mode %q", mode)
	}

	return p
}

// RunLastingAdministratorProviderKinds proves for each kind of a stored provider
// that no change of it takes the way to sign in of the last site administrator
// that can sign in. A delete has its own refusal: a provider keeps its record
// while a principal has a subject of it, also when the provider is disabled.
func RunLastingAdministratorProviderKinds(
	t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness,
) {
	t.Helper()

	for _, mode := range providerKinds() {
		next := corpOf(t, mode, false)
		next.Version++

		for name, tc := range map[string]struct {
			run  func(t *testing.T, h LastingAdministratorHarness) error
			want error
		}{
			"disable": {want: access.ErrLastSiteAdministrator, run: func(t *testing.T, h LastingAdministratorHarness) error {
				t.Helper()

				_, err := h.Providers.DisableProviderConfig(
					t.Context(), next, operator().change("sign-in-provider:corp"), nil,
				)

				return err
			}},
			"change": {want: access.ErrLastSiteAdministrator, run: func(t *testing.T, h LastingAdministratorHarness) error {
				t.Helper()

				return h.Providers.UpdateProviderConfig(
					t.Context(), next, operator().change("sign-in-provider:corp"), nil, allowReach,
				)
			}},
			"delete": {want: session.ErrProviderInUse, run: func(t *testing.T, h LastingAdministratorHarness) error {
				t.Helper()

				return h.Providers.DeleteProviderConfig(
					t.Context(), corp, operator().change("sign-in-provider:corp"), nil,
				)
			}},
		} {
			t.Run(name+" of a provider of the kind "+string(mode), func(t *testing.T) {
				t.Parallel()

				h := newHarness(t)
				seedPerson("corp:keeper")(t, h)

				err := h.Providers.CreateProviderConfig(
					t.Context(), corpOf(t, mode, true), operator().change("sign-in-provider:corp"), allowReach,
				)
				if err != nil {
					t.Fatalf("create the provider: %v", err)
				}

				if err := tc.run(t, h); !errors.Is(err, tc.want) {
					t.Fatalf("err = %v, want %v", err, tc.want)
				}

				wantCorp(corpOf(t, mode, true))(t, h)
			})
		}
	}
}

// RunLastingAdministratorAfterReach proves for each kind of a stored provider
// the order of the two rules of a create: the check of the caller refuses first,
// and the rule of the last site administrator refuses a caller that passes it.
// Each refusal stores nothing.
func RunLastingAdministratorAfterReach(
	t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness,
) {
	t.Helper()

	refuse := func(context.Context, principal.GroupReads, []string, []string) error { return errRefused }

	for _, mode := range providerKinds() {
		t.Run("create of an enabled provider of the kind "+string(mode), func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			seedPasswordKeeper(t, h)

			for _, tc := range []struct {
				reach reachCheck
				want  error
				not   error
			}{
				{reach: refuse, want: errRefused, not: access.ErrLastSiteAdministrator},
				{reach: nil, want: identity.ErrDenied, not: access.ErrLastSiteAdministrator},
				{reach: allowReach, want: access.ErrLastSiteAdministrator, not: errRefused},
			} {
				err := h.Providers.CreateProviderConfig(
					t.Context(), corpOf(t, mode, true), operator().change("sign-in-provider:corp"), tc.reach,
				)
				if !errors.Is(err, tc.want) || errors.Is(err, tc.not) {
					t.Fatalf("create = %v, want %v and not %v", err, tc.want, tc.not)
				}

				wantNoCorp(t, h)
			}
		})
	}
}
