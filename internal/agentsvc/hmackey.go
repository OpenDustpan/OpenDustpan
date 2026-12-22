package agentsvc

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/secret"
)

const keySize = 32

// EnsureHMACKey checks the stored winner even when another instance
// created it. The startup path retains no plaintext or dependency errors.
// In confirmed maintenance mode a missing or unusable key returns
// agent.ErrHMACKeyDeferred, so that the recovery routes stay available.
func EnsureHMACKey(
	ctx context.Context,
	st agent.HMACKeyStore,
	secrets *secret.InstallationSecrets,
	at time.Time,
) error {
	if err := CheckHMACKey(ctx, st, secrets); !errors.Is(err, agent.ErrHMACKeyMissing) {
		return err
	}
	if err := createHMACKey(ctx, st, secrets, at); err != nil {
		return err
	}
	err := CheckHMACKey(ctx, st, secrets)
	if errors.Is(err, agent.ErrHMACKeyMissing) {
		return agent.ErrHMACKeyCreate
	}
	return err
}

// CheckHMACKey validates an existing key without creating a key or a wrapper.
// In confirmed maintenance mode an unusable key returns an error that matches
// both agent.ErrHMACKeyDeferred and its cause.
func CheckHMACKey(ctx context.Context, st agent.HMACKeyStore, secrets *secret.InstallationSecrets) error {
	err := openHMACKey(ctx, st, secrets)
	if err == nil || errors.Is(err, agent.ErrHMACKeyMissing) {
		return err
	}
	return deferInMaintenance(ctx, st, err)
}

func openHMACKey(ctx context.Context, st agent.HMACKeyStore, secrets *secret.InstallationSecrets) error {
	sealed, err := st.ReadAgentHMACKey(ctx)
	switch {
	case errors.Is(err, agent.ErrHMACKeyMissing):
		return agent.ErrHMACKeyMissing
	case errors.Is(err, agent.ErrHMACKeyInvalid):
		return agent.ErrHMACKeyInvalid
	case err != nil:
		return agent.ErrHMACKeyRead
	case len(sealed) != agent.SealedHMACKeySize:
		return agent.ErrHMACKeyInvalid
	}
	plain, err := secrets.Open(ctx, agent.HMACKeyID, sealed)
	defer clear(plain)
	switch {
	case errors.Is(err, secret.ErrDecrypt):
		return agent.ErrHMACKeyOpen
	case err != nil:
		// The read of the installation key failed. The two keys can match.
		return agent.ErrHMACKeyRead
	}
	if len(plain) != keySize {
		return agent.ErrHMACKeyInvalid
	}
	return nil
}

// deferInMaintenance adds agent.ErrHMACKeyDeferred to cause only when the
// store confirms maintenance mode. The cause is one of the fixed errors of the
// agent package.
func deferInMaintenance(ctx context.Context, st agent.HMACKeyStore, cause error) error {
	state, err := st.GetState(ctx)
	if err != nil || state != maintenance.StateMaintenance {
		return cause
	}
	return fmt.Errorf("%w: %w", agent.ErrHMACKeyDeferred, cause)
}

func createHMACKey(
	ctx context.Context,
	st agent.HMACKeyStore,
	secrets *secret.InstallationSecrets,
	at time.Time,
) error {
	// Check before sealing, which can create a wrapping key. Both stores
	// also check writability in the transaction in case maintenance starts.
	state, err := st.GetState(ctx)
	if err != nil {
		return agent.ErrHMACKeyState
	}
	switch state {
	case maintenance.StateMaintenance:
		return agent.ErrHMACKeyDeferred
	case maintenance.StateNormal:
	default:
		return agent.ErrHMACKeyState
	}
	key := make([]byte, keySize)
	defer clear(key)
	if _, err = rand.Read(key); err != nil {
		return agent.ErrHMACKeyCreate
	}
	sealed, err := secrets.Seal(ctx, agent.HMACKeyID, key)
	if err == nil {
		err = st.CreateAgentHMACKey(ctx, sealed, at)
	}
	if err != nil {
		// Maintenance mode can start after the first read of the state.
		return deferInMaintenance(ctx, st, agent.ErrHMACKeyCreate)
	}
	return nil
}
