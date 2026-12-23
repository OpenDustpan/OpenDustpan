package gate_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	principalpkg "opendustpan.org/opendustpan/pkg/principal"
)

// TestLimitsOnTheWorkOfTheServer proves which limits hold for the work that the
// server starts by itself: a limit reaches the housekeeping only when it names
// the credential "server", and each limit reaches an automatic start and a
// caller with a token.
func TestLimitsOnTheWorkOfTheServer(t *testing.T) {
	t.Parallel()

	const (
		all      = `forbid (principal, action, resource);`
		services = `forbid (principal, action, resource) when { context.principal.kind == "service" };`
		noPerson = `forbid (principal, action, resource) unless { context.principal.credential == "session" };`
		server   = `forbid (principal, action, resource) when { context.principal.credential == "server" };`
		others   = `forbid (principal, action, resource) when { context.principal.credential != "server" };`
	)

	for name, tc := range map[string]struct {
		policy  string
		refused map[string]bool
	}{
		"everything":         {all, map[string]bool{"housekeeping": false, "autostart": true, "ci": true}},
		"every service":      {services, map[string]bool{"housekeeping": false, "autostart": true, "ci": true}},
		"only a session":     {noPerson, map[string]bool{"housekeeping": false, "autostart": true, "ci": true}},
		"the server":         {server, map[string]bool{"housekeeping": true, "autostart": true, "ci": false}},
		"all but the server": {others, map[string]bool{"housekeeping": false, "autostart": false, "ci": true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
			e.putScopeLimit(t, gate.NamespaceScope("acme"), tc.policy)

			for subject, refused := range tc.refused {
				err := e.svc.CheckAccess(t.Context(), gate.AccessCall{
					Principal: principal(subject, false), Action: identity.ActionNamespaceRead,
					Object: identity.NamespaceObject("acme"),
				})
				if refused != errors.Is(err, gate.ErrLimited) || !refused && err != nil {
					t.Errorf("%s: CheckAccess() = %v, want a refusal: %v", subject, err, refused)
				}
			}
		})
	}
}

// TestUnreadableLimitHoldsForTheHousekeeping proves that a stored limit that the
// engine cannot read or refuses is not skipped: the call of the housekeeping
// fails closed, as the call of each other caller does.
func TestUnreadableLimitHoldsForTheHousekeeping(t *testing.T) {
	t.Parallel()

	for name, policy := range map[string]string{
		"does not parse":  `forbid (principal, action`,
		"no policy":       ``,
		"a permit":        `permit (principal, action, resource);`,
		"two policies":    `forbid (principal, action, resource); forbid (principal, action, resource);`,
		"an unknown fact": `forbid (principal, action, resource) when { context.principal.nothing == "x" };`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
			e.putScopeLimit(t, gate.NamespaceScope("acme"), policy)

			for _, subject := range []string{"housekeeping", "ci"} {
				err := e.svc.CheckAccess(t.Context(), gate.AccessCall{
					Principal: principal(subject, false), Action: identity.ActionNamespaceRead,
					Object: identity.NamespaceObject("acme"),
				})
				if err == nil {
					t.Errorf("%s: CheckAccess() = nil, want a refusal", subject)
				}
			}
		})
	}
}

// TestLimitThatNamesHousekeepingNamesTheServer proves for each housekeeping
// principal that a limit that names it by ID needs the credential "server".
func TestLimitThatNamesHousekeepingNamesTheServer(t *testing.T) {
	t.Parallel()

	for _, purpose := range principalpkg.HousekeepingPurposes() {
		t.Run(purpose.Name(), func(t *testing.T) {
			t.Parallel()

			policy := `forbid (principal == OpenDustpan::Principal::"` + purpose.ID() + `", action, resource)`

			checkLockoutSave(t, gate.InstallationScope(), policy+`;`, gate.ErrInvalid)
			checkLockoutSave(t, gate.InstallationScope(),
				policy+` when { context.principal.credential == "server" };`, nil)
		})
	}
}
