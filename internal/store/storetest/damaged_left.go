package storetest

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/session"
)

// corp is the ID of the provider that a write of a case takes.
const corp = "corp"

// damagedID is the ID of the damaged provider of the cases. The sound one is
// corp.
const damagedID = "old"

// providerKinds returns each kind of a stored provider.
func providerKinds() []session.ProviderMode {
	return []session.ProviderMode{
		session.ModeOIDC,
		session.ModeOAuth,
		session.ModeCAS,
		session.ModeHeader,
		session.ModeLDAP,
	}
}

// seedProviderAs stores a provider of the kind mode with the ID id.
func seedProviderAs(
	id string, mode session.ProviderMode, enabled bool,
) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()

		p := providerOfKind(t, id, mode, enabled)

		err := h.Providers.CreateProviderConfig(
			t.Context(), p, operator().change(session.ProviderRef(id)), allowReach,
		)
		if err != nil {
			t.Fatalf("create the provider %s: %v", id, err)
		}
	}
}

// seedProviderOf stores the sound provider corp in the kind mode.
func seedProviderOf(
	mode session.ProviderMode, enabled bool,
) func(*testing.T, LastingAdministratorHarness) {
	return seedProviderAs(corp, mode, enabled)
}

// seedDamage gives the provider id a list of scopes that no store can decode,
// behind the port, as a change of the database outside the API does.
func seedDamage(id string) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()
		h.ExecForTest(t, `UPDATE sign_in_providers SET scopes = '{' WHERE provider_id = '`+id+`'`)

		p, err := h.Providers.GetProviderConfig(t.Context(), id)
		if err != nil || p.Validate() == nil {
			t.Fatalf("provider %s = %+v, %v, want a damaged one", id, p, err)
		}
	}
}

// seedDamaged stores the damaged provider damagedID.
func seedDamaged(mode session.ProviderMode, enabled bool) func(*testing.T, LastingAdministratorHarness) {
	return seeds(seedProviderAs(damagedID, mode, enabled), seedDamage(damagedID))
}

// removal is one write that takes a stored provider as a way to sign in.
type removal struct {
	run  func(t *testing.T, h LastingAdministratorHarness, id string, by writer) error
	name string
}

// The names of the removals that some cases need.
const (
	narrowDisable = "disable"
	changeDisable = "change that disables"
)

// removals returns each such write.
func removals() []removal {
	return []removal{
		{name: narrowDisable, run: func(t *testing.T, h LastingAdministratorHarness, id string, by writer) error {
			t.Helper()

			_, err := h.Providers.DisableProviderConfig(
				t.Context(), disabledProvider(t, h, id), by.change(session.ProviderRef(id)), nil,
			)

			return err
		}},
		{name: changeDisable, run: func(t *testing.T, h LastingAdministratorHarness, id string, by writer) error {
			t.Helper()

			return h.Providers.UpdateProviderConfig(
				t.Context(), disabledProvider(t, h, id), by.change(session.ProviderRef(id)), nil, allowReach,
			)
		}},
		{name: "delete", run: func(t *testing.T, h LastingAdministratorHarness, id string, by writer) error {
			t.Helper()

			return h.Providers.DeleteProviderConfig(t.Context(), id, by.change(session.ProviderRef(id)), nil)
		}},
	}
}

// disabledProvider returns the next version of the stored provider id, which
// disables it.
func disabledProvider(t *testing.T, h LastingAdministratorHarness, id string) session.ProviderConfig {
	t.Helper()

	p, err := h.Providers.GetProviderConfig(t.Context(), id)
	if err != nil {
		t.Fatalf("read the provider %s: %v", id, err)
	}

	p.Version++
	p.Enabled = false

	return p
}

// RunDamagedProviderLeft proves that no disable, change or delete takes the last
// provider that can sign a person in while an enabled provider with damage
// stays, and that each other write passes. An administrator with a passkey can
// sign in each time, so the rule of the last site administrator never
// decides.
func RunDamagedProviderLeft(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	runDamagedLeftRefused(t, newHarness)
	runDamagedLeftPasses(t, newHarness)
	runDamagedLeftRecovery(t, newHarness)

	t.Run("damaged provider left: two disables at the same time", func(t *testing.T) {
		t.Parallel()
		runDamagedLeftRace(t, newHarness(t))
	})
}

// runDamagedLeftRefused runs each refused write, for each kind of a provider and
// for each value of the setting of the password sign-in.
func runDamagedLeftRefused(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	for _, w := range removals() {
		for _, mode := range providerKinds() {
			name := "damaged provider left: " + w.name + " of the last sound one of the kind " + string(mode)

			t.Run(name, func(t *testing.T) {
				t.Parallel()

				h := newHarness(t)
				seeds(seedKeeper, seedProviderOf(mode, true), seedDamaged(mode, true))(t, h)
				wantDamagedLeft(t, h, w)
			})
		}

		for _, value := range []string{"true", "false"} {
			t.Run("damaged provider left: "+w.name+" with the password sign-in at "+value, func(t *testing.T) {
				t.Parallel()

				h := newHarness(t)
				seeds(
					seedKeeper, seedProvider(true), seedDamaged(session.ModeOIDC, true), seedPasswordSignIn(value),
				)(t, h)
				wantDamagedLeft(t, h, w)
			})
		}
	}
}

// wantDamagedLeft fails unless the store refuses w for the provider corp and
// changes nothing.
func wantDamagedLeft(t *testing.T, h LastingAdministratorHarness, w removal) {
	t.Helper()

	entries := countEntries(t, h)

	if err := w.run(t, h, corp, operator()); !errors.Is(err, signinpath.ErrOnlyDamagedLeft) {
		t.Fatalf("%s = %v, want the refusal that names the damaged provider", w.name, err)
	}

	p, err := h.Providers.GetProviderConfig(t.Context(), corp)
	if err != nil || !p.CanSignIn() || p.Version != firstVersion {
		t.Fatalf("provider after the refusal = %+v, %v, want the first version", p, err)
	}

	if got := countEntries(t, h); got != entries {
		t.Fatalf("%d audit entries after the refusal, want %d", got, entries)
	}
}

// countEntries returns the number of the audit entries of the installation.
func countEntries(t *testing.T, h LastingAdministratorHarness) int {
	t.Helper()

	listing, err := h.Store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	return len(listing.Entries)
}

// damagedLeftCase is one state in which the removal of the provider id passes.
type damagedLeftCase struct {
	seed func(t *testing.T, h LastingAdministratorHarness)
	name string
	id   string
}

// damagedLeftCases returns the states in which each removal passes.
func damagedLeftCases() []damagedLeftCase {
	const oidc = session.ModeOIDC

	second := seeds(seedProviderAs("older", session.ModeCAS, true), seedDamage("older"))

	return []damagedLeftCase{
		{name: "no damaged provider", id: corp, seed: seedProvider(true)},
		{
			name: "a disabled damaged provider", id: corp,
			seed: seeds(seedProvider(true), seedDamaged(oidc, false)),
		},
		{
			name: "another sound provider", id: corp,
			seed: seeds(seedProvider(true), seedProviderAs("spare", oidc, true), seedDamaged(oidc, true)),
		},
		{
			name: "a provider of the configuration", id: corp,
			seed: seeds(seedFacts("", "okta"), seedProvider(true), seedDamaged(oidc, true)),
		},
		{
			name: "a sound provider that is off", id: corp,
			seed: seeds(seedProvider(false), seedDamaged(oidc, true)),
		},
		{name: "the only provider is the damaged one", id: damagedID, seed: seedDamaged(oidc, true)},
		{
			name: "the damaged one beside a sound one", id: damagedID,
			seed: seeds(seedProvider(true), seedDamaged(oidc, true)),
		},
		{
			name: "one of two damaged ones", id: damagedID,
			seed: seeds(seedDamaged(oidc, true), second),
		},
	}
}

// runDamagedLeftPasses runs each write that the rule must not stop.
func runDamagedLeftPasses(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	for _, tc := range damagedLeftCases() {
		for _, w := range removals() {
			// The general write validates the settings, so it never disables a
			// damaged provider.
			if w.name == changeDisable && tc.id == damagedID {
				continue
			}

			t.Run("damaged provider left: "+w.name+" passes: "+tc.name, func(t *testing.T) {
				t.Parallel()

				h := newHarness(t)
				seeds(seedKeeper, tc.seed)(t, h)

				if err := w.run(t, h, tc.id, operator()); err != nil {
					t.Fatalf("%s of %s = %v, want nil", w.name, tc.id, err)
				}
			})
		}
	}

	t.Run("damaged provider left: a change of another setting passes", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		seeds(seedKeeper, seedProvider(true), seedDamaged(session.ModeOIDC, true))(t, h)

		next := nextCorp(true)
		next.DisplayName = "Corp SSO"

		err := h.Providers.UpdateProviderConfig(
			t.Context(), next, operator().change("sign-in-provider:corp"), nil, allowReach,
		)
		if err != nil {
			t.Fatalf("change of the name = %v, want nil", err)
		}
	})
}

// runDamagedLeftRecovery proves that a temporary administrator can disable the
// last sound provider, and make no other of these writes. The store reports that
// no administrator is left only when no administrator is left.
func runDamagedLeftRecovery(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	temp := writer{subject: tempSubject, token: tempToken}
	state := seeds(seedProvider(true), seedDamaged(session.ModeOIDC, true), seedTempAdmin)

	for _, w := range removals() {
		if w.name == narrowDisable {
			continue
		}

		t.Run("damaged provider left: refused for a temporary administrator: "+w.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			seeds(seedKeeper, state)(t, h)

			if err := w.run(t, h, corp, temp); !errors.Is(err, localuser.ErrNoSignInPath) {
				t.Fatalf("%s = %v, want localuser.ErrNoSignInPath", w.name, err)
			}
		})
	}

	for _, tc := range []struct {
		seed     func(t *testing.T, h LastingAdministratorHarness)
		name     string
		by       writer
		want     error
		noneLeft bool
	}{
		{name: "an administrator stays", seed: seedKeeper, by: temp, want: nil, noneLeft: false},
		{name: "no administrator stays", seed: seedPerson("corp:keeper"), by: temp, want: nil, noneLeft: true},
		{
			name: "the token of another person", seed: seedKeeper, noneLeft: false,
			by: writer{subject: tempSubject, token: "tok-other"}, want: localuser.ErrNoSignInPath,
		},
	} {
		t.Run("damaged provider left: disable by a temporary administrator: "+tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			seeds(tc.seed, state)(t, h)

			noneLeft, err := h.Providers.DisableProviderConfig(
				t.Context(), nextCorp(false), tc.by.change("sign-in-provider:corp"), nil,
			)
			if !errors.Is(err, tc.want) || noneLeft != tc.noneLeft {
				t.Fatalf("disable = %v, %v, want %v, %v", noneLeft, err, tc.noneLeft, tc.want)
			}
		})
	}
}

// runDamagedLeftRace disables the two sound providers at the same time, beside a
// damaged one. Each write alone leaves the other sound provider, so exactly one
// passes.
func runDamagedLeftRace(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	const rounds = 5

	ids := []string{corp, "spare"}

	seeds(seedKeeper, seedProvider(true), seedProviderAs("spare", session.ModeCAS, true),
		seedDamaged(session.ModeOIDC, true))(t, h)

	for round := range rounds {
		h.ExecForTest(t, `UPDATE sign_in_providers SET enabled = (1 = 1)`)

		var (
			wg   sync.WaitGroup
			errs [2]error
		)

		for i, id := range ids {
			next := disabledProvider(t, h, id)
			next.UpdatedAt = caseTime().Add(time.Duration(round) * time.Second)

			wg.Go(func() {
				_, errs[i] = h.Providers.DisableProviderConfig(
					t.Context(), next, operator().change(session.ProviderRef(id)), nil,
				)
			})
		}

		wg.Wait()

		if err := oneRefusal(errs); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
	}
}

// errRace reports a race with a wrong number of refusals.
var errRace = errors.New("want one disable that passes and one localuser.ErrNoSignInPath")

// oneRefusal returns nil when one of errs is nil and the other one is the
// refusal of the rule.
func oneRefusal(errs [2]error) error {
	first, second := errs[0], errs[1]
	if first != nil {
		first, second = second, first
	}

	if first != nil || !errors.Is(second, localuser.ErrNoSignInPath) ||
		errors.Is(second, access.ErrLastSiteAdministrator) {
		return fmt.Errorf("%w: %w", errRace, errors.Join(errs[:]...))
	}

	return nil
}
