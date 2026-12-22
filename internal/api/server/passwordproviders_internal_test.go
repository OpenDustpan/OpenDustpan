package server

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/session"
)

// ldapKindMethod is a password method that has only its kind.
type ldapKindMethod struct{ session.PasswordMethod }

// Kind returns the kind of a directory.
func (ldapKindMethod) Kind() session.MethodKind { return session.MethodLDAP }

// TestPasswordProvidersRefuseReservedIDs gives the handler a password provider
// with a reserved ID, as if the configuration had let it through.
func TestPasswordProvidersRefuseReservedIDs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		id string
		ok bool
	}{
		{id: "corp", ok: true},
		{id: session.DevProviderID, ok: false},
		{id: session.LocalProviderID, ok: false},
		{id: "housekeeping", ok: false},
		{id: "identity-provider", ok: false},
		{id: "namespace-principal", ok: false},
		{id: "scim-token", ok: false},
		{id: "sign-in", ok: false},
		{id: "system", ok: false},
		{id: "token", ok: false},
	} {
		var (
			cfg SignIn
			p   PasswordProvider
		)

		p.ID, p.Method = tc.id, ldapKindMethod{PasswordMethod: nil}
		cfg.PasswordProviders = []PasswordProvider{p}

		got, err := passwordProvidersOf(&cfg)
		if tc.ok {
			if err != nil || len(got) != 1 {
				t.Errorf("provider %q = %d providers, %v; want one", tc.id, len(got), err)
			}

			continue
		}

		if !errors.Is(err, errPasswordProvider) || !strings.Contains(err.Error(), "is not valid") {
			t.Errorf("provider %q = %v, want the refusal of its ID", tc.id, err)
		}
	}
}
