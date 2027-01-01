package dustpan

import (
	"context"
	"log/slog"
	"testing"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/session"
)

// damagedStore keeps one enabled LDAP provider whose settings no version can read.
type damagedStore struct{ session.ProviderConfigStore }

func (damagedStore) ListProviderConfigs(context.Context) ([]session.ProviderConfig, error) {
	var p session.ProviderConfig

	p.ID, p.Mode, p.Enabled = "damaged", session.ModeLDAP, true

	return []session.ProviderConfig{p}, nil
}

// noSecrets is a sealer that no test calls.
type noSecrets struct{ session.SecretSealer }

// TestDamagedProviderCounts proves both directions of the count of a provider that
// signs nobody in: it is no sign-in path at the start, and it does not turn on the
// password sign-in, whose default is off while an identity provider exists.
func TestDamagedProviderCounts(t *testing.T) {
	t.Parallel()

	store := damagedStore{ProviderConfigStore: nil}

	n, err := startSignInReader{providers: store, settings: nil}.CountEnabledSignInProviders(t.Context())
	if err != nil || n != 0 {
		t.Errorf("sign-in paths = %d, %v; want 0", n, err)
	}

	admin, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Directory: nil,
		Store:     store,
		Secrets:   noSecrets{SecretSealer: nil},
		Now:       time.Now,
		Guard:     nil,
		Static:    nil,
		Logger: slog.New(
			slog.DiscardHandler,
		),
		PublicURL:     "",
		CASAllowed:    nil,
		HeaderAllowed: nil,
		Egress:        egress.Rules{Allow: nil, LoopbackForTests: false},
	})
	if err != nil {
		t.Fatalf("provider admin: %v", err)
	}

	signIn := new(serverapi.SignIn)
	signIn.Admin = admin

	has, err := identityProviders(new(settings), signIn)(t.Context())
	if err != nil || !has {
		t.Errorf("the installation has an identity provider = %t, %v; want true", has, err)
	}
}
