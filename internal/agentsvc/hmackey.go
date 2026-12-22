package agentsvc

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/secret"
)

const keySize = 32

// EnsureHMACKey checks the stored winner even when another instance
// created it. The startup path retains no plaintext or dependency errors.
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
	if err := CheckHMACKey(ctx, st, secrets); err != nil {
		return agent.ErrHMACKey
	}
	return nil
}

// CheckHMACKey validates an existing key without creating a key or a wrapper.
func CheckHMACKey(ctx context.Context, st agent.HMACKeyStore, secrets *secret.InstallationSecrets) error {
	sealed, err := st.ReadAgentHMACKey(ctx)
	if errors.Is(err, agent.ErrHMACKeyMissing) {
		return agent.ErrHMACKeyMissing
	}
	if err != nil {
		return agent.ErrHMACKey
	}
	plain, err := secrets.Open(ctx, agent.HMACKeyID, sealed)
	defer clear(plain)
	if err != nil || len(plain) != keySize {
		return agent.ErrHMACKey
	}
	return nil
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
		return agent.ErrHMACKey
	}
	switch state {
	case maintenance.StateMaintenance:
		return agent.ErrHMACKeyDeferred
	case maintenance.StateNormal:
	default:
		return agent.ErrHMACKey
	}
	key := make([]byte, keySize)
	defer clear(key)
	if _, err = rand.Read(key); err != nil {
		return agent.ErrHMACKey
	}
	sealed, err := secrets.Seal(ctx, agent.HMACKeyID, key)
	if err != nil {
		return agent.ErrHMACKey
	}
	if err = st.CreateAgentHMACKey(ctx, sealed, at); err != nil {
		return agent.ErrHMACKey
	}
	return nil
}
