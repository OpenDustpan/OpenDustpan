package dustpan

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/ldapauth"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// TryWaitingBinds runs one try of the loop that binds the providers
// after maintenance mode.
func (s *Server) TryWaitingBinds(ctx context.Context) { s.bindWaitingProvidersOnce(ctx) }

// modeBindings refuses each bind before the time until, as maintenance mode
// does, and then records the issuer.
type modeBindings struct {
	now   func() time.Time
	until time.Time
	calls *int
}

func (m modeBindings) BindProvider(_ context.Context, _, issuer string, _ time.Time) (string, error) {
	*m.calls++

	if m.now().Before(m.until) {
		return "", fmt.Errorf("insert sign-in provider: %w", maintenance.ErrInMaintenance)
	}

	return issuer, nil
}

// waitingServer returns a server with the provider corp over bindings that
// refuse for the time mode. Its clock is the virtual clock of the test.
func waitingServer(mode time.Duration) (*Server, *int) {
	calls := new(int)
	srv := testServer(nil, "a")
	srv.components, srv.now = apiOnly(), time.Now
	srv.signInProviders = providerBinding{
		store: modeBindings{now: srv.now, until: srv.now().Add(mode), calls: calls}, binds: newProviderBinds(),
		providers: []session.Provider{
			{
				ID:                  "corp",
				Issuer:              "https://idp.example",
				UserinfoURL:         "",
				DirectoryURL:        "",
				CASServerURL:        "",
				CASSubjectAttribute: "",
				HeaderIssuer:        "",
				HeaderKeySource:     "",
			},
		},
	}

	return srv, calls
}

// TestTheBindLoopEndsAfterTheMode proves that the loop tries each
// providerBindEvery, turns the provider on after the mode, and ends then.
func TestTheBindLoopEndsAfterTheMode(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		srv, calls := waitingServer(25 * time.Second)

		if err := srv.bindSignInProviders(t.Context()); err != nil {
			t.Fatalf("bind in maintenance mode = %v, want nil", err)
		}

		if on, err := srv.signInProviders.binds.enabled("corp")(t.Context()); on || err == nil {
			t.Fatalf("switch in the mode = %v, %v, want off with an error", on, err)
		}

		start := srv.now()
		srv.bindWaitingProviders(t.Context())

		if took := srv.now().Sub(start); took != 3*providerBindEvery || *calls != 4 {
			t.Fatalf("the loop took %s and the store had %d calls, want %s and 4", took, *calls, 3*providerBindEvery)
		}

		if on, err := srv.signInProviders.binds.enabled("corp")(t.Context()); !on || err != nil {
			t.Fatalf("switch after the mode = %v, %v, want on", on, err)
		}
	})
}

// TestTheBindLoopEndsWithItsContext proves that the loop stops with the
// server while the mode is on.
func TestTheBindLoopEndsWithItsContext(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		srv, _ := waitingServer(time.Hour)

		if err := srv.bindSignInProviders(t.Context()); err != nil {
			t.Fatalf("bind in maintenance mode = %v, want nil", err)
		}

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		srv.bindWaitingProviders(ctx)
	})
}

// TestAProviderThatNothingBoundIsOff proves that the switch fails closed.
func TestAProviderThatNothingBoundIsOff(t *testing.T) {
	t.Parallel()

	b := newProviderBinds()
	if got := b.OffReason("corp"); got != serverapi.ProviderOffNotRecorded {
		t.Fatalf("OffReason = %q, want %q", got, serverapi.ProviderOffNotRecorded)
	}

	if on, err := b.enabled("corp")(t.Context()); on || err == nil {
		t.Fatalf("switch = %v, %v, want off with an error", on, err)
	}
}

// TestTheMethodsReadTheSwitch proves that the sign-in method of each kind of
// provider refuses while the provider is off, with no help from the route.
func TestTheMethodsReadTheSwitch(t *testing.T) {
	t.Parallel()

	b := newProviderBinds()

	corp, err := signInProvider(OIDCProvider{
		HTTPClient: nil, ID: "corp", DisplayName: "Corp", Issuer: "https://idp.example", ClientID: "dustpan",
		ClientSecret: "not-a-secret", Scopes: nil, AutoCreate: false,
	}, "https://dustpan.example", providerDeps{now: time.Now, tls: tlspolicy.Policy{}, enabled: b.enabled("corp")}, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, err = corp.Method.Begin(t.Context(), session.BeginInput{ProviderID: "corp", State: "state", Fresh: false})
	if !errors.Is(err, errProviderOff) {
		t.Fatalf("Begin = %v, want %v", err, errProviderOff)
	}

	var (
		cfg settings
		p   LDAPProvider
	)

	cfg.providerBinds, p.ID = b, "corp-ldap"

	if on, err := ldapConfig(&cfg, &p, ldapauth.SubjectEntryUUID, nil).Enabled(t.Context()); on ||
		!errors.Is(err, errProviderOff) {
		t.Fatalf("switch of the LDAP method = %v, %v, want off and %v", on, err, errProviderOff)
	}
}
