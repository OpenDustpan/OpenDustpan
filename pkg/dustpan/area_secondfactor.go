package dustpan

import (
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/totp"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// secondFactorWiring holds the gate between a password and a session, and the
// policy that it reads. The gate is nil when the server keeps no settings or
// when the store keeps no factors: built-in MFA is then off.
type secondFactorWiring struct {
	gate   *mfasvc.Gate
	policy mfa.PolicySource
}

// secondFactorStore is a store that keeps the pending sign-ins and the
// factors. Both SQL adapters are one.
type secondFactorStore interface {
	mfasvc.GateStore
	stepup.TOTPStore
	session.PrincipalStateStore
	secret.InstallationKeyStore
}

// mfaPolicyOf returns the policy of built-in MFA over the settings, or nil when
// the server keeps no settings: nobody can turn built-in MFA on then.
//
//nolint:ireturn // The services take the port.
func mfaPolicyOf(settingsSvc *setting.Service) mfa.PolicySource {
	if settingsSvc == nil {
		return nil
	}

	return mfasvc.NewSettingsPolicy(settingsSvc)
}

// pendingSignInsOf returns the pending sign-ins of store, or nil when it keeps
// none.
//
//nolint:ireturn // The schedule takes the port.
func pendingSignInsOf(store namespace.Store) mfa.PendingStore {
	pending, ok := store.(mfa.PendingStore)
	if !ok {
		return nil
	}

	return pending
}

// newSecondFactorGate builds the gate between a password and a session.
func newSecondFactorGate(
	cfg *settings, deps installationDeps, policy mfa.PolicySource, entries audit.ServerStore, passkeys *mfasvc.Service,
) (secondFactorWiring, error) {
	none := secondFactorWiring{gate: nil, policy: nil}

	store, ok := cfg.namespaceStore.(secondFactorStore)
	if !ok || policy == nil || deps.sessionKeys == nil {
		cfg.logger.Info("built-in MFA is off: the server cannot keep a second factor",
			slog.Bool("factors", ok), slog.Bool("settings", policy != nil),
			slog.Bool("session_keys", deps.sessionKeys != nil))

		return none, nil
	}

	secrets, err := secret.NewInstallationSecrets(secret.InstallationConfig{
		Keys: store, Wrapper: cfg.secretWrapper, Now: cfg.now,
	})
	if err != nil {
		return none, fmt.Errorf("secrets of the second factors: %w", err)
	}

	codes, err := totp.New(secrets)
	if err != nil {
		return none, fmt.Errorf("TOTP codes: %w", err)
	}

	// A nil service never goes into the interface: the gate then refuses a
	// passkey.
	var assertions mfasvc.Assertions
	if passkeys != nil {
		assertions = passkeys
	}

	// A store without the counts leaves them: the lock then ends by its time.
	var locks mfasvc.CountClearer
	if counter, hasCounter := cfg.namespaceStore.(authgate.NameLockCounter); hasCounter {
		locks = counter
	}

	gate, err := mfasvc.NewGate(mfasvc.GateConfig{
		Policy: policy, Store: store, TOTP: store, Codes: codes, Assertions: assertions, States: store,
		Sessions: deps.signIn.Sessions, Sealer: deps.sessionKeys.StateSealer(), Audit: entries, Locks: locks,
		Log: cfg.logger,
	})
	if err != nil {
		return none, fmt.Errorf("second factor gate: %w", err)
	}

	return secondFactorWiring{gate: gate, policy: policy}, nil
}
