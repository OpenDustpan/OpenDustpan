package dustpan

import (
	"context"
	"fmt"
	"log/slog"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/totp"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// secondFactorWiring holds the gate between a password and a session, and the
// policy that it reads. Both are nil when the server keeps no settings: built-in
// MFA is then off. With settings and a store that keeps no factors, only gate is
// nil, and password is a gate that refuses each password while built-in MFA is
// on.
type secondFactorWiring struct {
	gate     *mfasvc.Gate
	policy   mfa.PolicySource
	password signinsvc.SecondFactor
	// codes seals and checks the TOTP secrets. It is nil when gate is nil.
	codes *totp.Codes
}

// secondFactorStore is a store that keeps the factors and the count of the
// wrong ones. Both SQL adapters are one.
type secondFactorStore interface {
	mfasvc.GateStore
	mfasvc.FactorLocks
	stepup.TOTPStore
	session.PrincipalStateStore
	secret.InstallationKeyStore
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
}

// newSecondFactorGate builds the gate between a password and a session.
func newSecondFactorGate(
	cfg *settings, deps installationDeps, policy mfa.PolicySource, entries audit.ServerStore, passkeys *mfasvc.Service,
) (secondFactorWiring, error) {
	none := secondFactorWiring{gate: nil, policy: nil, password: nil, codes: nil}

	if policy == nil {
		cfg.logger.Info("built-in MFA is off: the server keeps no settings")

		return none, nil
	}

	store, ok := cfg.namespaceStore.(secondFactorStore)
	if !ok || deps.sessionKeys == nil {
		cfg.logger.Warn("the server cannot keep a second factor: it refuses each password while mfa.enabled is true",
			slog.Bool("factors", ok), slog.Bool("session_keys", deps.sessionKeys != nil))

		closed, err := mfasvc.NewClosedGate(policy, entries, cfg.now, cfg.logger)
		if err != nil {
			return none, fmt.Errorf("closed second factor gate: %w", err)
		}

		return secondFactorWiring{gate: nil, policy: policy, password: closed, codes: nil}, nil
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

	gate, err := mfasvc.NewGate(mfasvc.GateConfig{
		Policy: policy, Store: store, TOTP: store, Codes: codes, Assertions: assertions, States: store,
		Sessions: deps.signIn.Sessions, Sealer: deps.sessionKeys.StateSealer(), Audit: entries, Locks: store,
		Log: cfg.logger,
	})
	if err != nil {
		return none, fmt.Errorf("second factor gate: %w", err)
	}

	return secondFactorWiring{gate: gate, policy: policy, password: gate, codes: codes}, nil
}

// wireTOTPEnrollment gives the console sign-in the service that adds a TOTP
// factor. A server that keeps no factor or no enrollment code gets no service,
// and the handler then mounts no route of the factor.
//
// It also lets the first passkey of a person take an enrollment code.
func wireTOTPEnrollment(
	cfg *settings, signIn *serverapi.SignIn, gate secondFactorWiring, entries audit.ServerStore,
	passkeys *mfasvc.Service,
) error {
	store, ok := cfg.namespaceStore.(secondFactorStore)
	codes, issues := signIn.EnrollmentCodes.(*mfasvc.EnrollmentCodes)

	if !ok || !issues || gate.codes == nil {
		return nil
	}

	svc, err := mfasvc.NewTOTPEnrollment(mfasvc.TOTPEnrollmentConfig{
		TOTP: store, Passkeys: store, Persons: store, Codes: gate.codes, Policy: gate.policy, Enrollment: codes,
		Audit: entries, Locks: store, Now: cfg.now, Log: cfg.logger,
	})
	if err != nil {
		return fmt.Errorf("TOTP enrollment: %w", err)
	}

	signIn.TOTPEnrollment = svc

	if passkeys == nil {
		return nil
	}

	first, err := mfasvc.NewFirstEnrollment(store, store, store, codes)
	if err != nil {
		return fmt.Errorf("first factor: %w", err)
	}

	passkeys.AllowFirstEnrollment(first)

	return nil
}
