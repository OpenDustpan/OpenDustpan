package dustpan

import (
	"context"
	"testing"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/pkg/session"
)

// damagedList is a store whose list shows the provider beta with scopes that it
// cannot decode.
type damagedList struct{ providerStores }

func (s damagedList) ListProviderConfigs(ctx context.Context) ([]session.ProviderConfig, error) {
	list, err := s.providerStores.ListProviderConfigs(ctx)
	for i := range list {
		if list[i].ID != "beta" {
			continue
		}

		list[i].Scopes, list[i].Unreadable = []string{}, []string{session.SettingScopes}
	}

	return list, err
}

// TestADamagedProviderKeepsThePasswordSignInOff proves that a damaged provider is
// still an identity provider for the password rule. Else damage alone, with no act
// of an administrator, would turn the password sign-in on with no second factor,
// also for a person whom the provider no longer signs in.
func TestADamagedProviderKeepsThePasswordSignInOff(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		wrap    func(providerStores) providerStores
		name    string
		ids     []string
		enabled bool
		want    bool
	}{
		{func(st providerStores) providerStores { return st }, "sound", []string{"beta"}, true, true},
		{func(st providerStores) providerStores { return st }, "disabled", []string{"beta"}, false, false},
		{func(st providerStores) providerStores { return damagedList{st} }, "damaged", []string{"beta"}, true, true},
		{
			func(st providerStores) providerStores { return damagedList{st} }, "damaged next to a sound one",
			[]string{"beta", "gamma"},
			true, true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newStoredFixtureWith(t, tc.wrap)

			for _, id := range tc.ids {
				var in session.ProviderInput

				in.ID, in.Mode, in.Issuer, in.DisplayName = id, session.ModeOIDC, "https://"+id+".example", id
				in.ClientID, in.ClientSecret, in.Enabled = "dustpan", "secret", tc.enabled

				if _, err := f.admin.Create(t.Context(), adminEntry(), in, allowReach); err != nil {
					t.Fatalf("create %s: %v", id, err)
				}
			}

			var signIn serverapi.SignIn

			signIn.Admin = f.admin
			cfg := defaultSettings()

			got, err := identityProviders(cfg, &signIn)(t.Context())
			if err != nil || got != tc.want {
				t.Fatalf("identity provider = %t, %v; want %t", got, err, tc.want)
			}
		})
	}
}
