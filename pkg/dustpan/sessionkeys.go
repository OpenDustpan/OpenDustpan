package dustpan

import (
	"context"
	"fmt"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// sessionRingLoadTimeout bounds the first load of the session key ring at the
// start.
const sessionRingLoadTimeout = 30 * time.Second

// newSessionRing loads the session key ring of the store, or makes its first
// version. It returns nil for a store that keeps no session keys. A stored
// version that does not unwrap with the key-encryption key stops the start.
func newSessionRing(cfg *settings) (*session.Ring, error) {
	keys, ok := cfg.namespaceStore.(session.KeyStore)
	if !ok {
		return nil, nil //nolint:nilnil // A store with no session keys mounts no ring.
	}

	// NewServer takes no context, so the load has its own bound, as the open
	// of the built-in stores has.
	ctx, cancel := context.WithTimeout(context.Background(), sessionRingLoadTimeout)
	defer cancel()

	ring, err := session.NewRing(ctx, session.RingConfig{
		Store: keys, Wrapper: cfg.secretWrapper, Clock: cfg.now,
		Setting: keyRotationOf(newSettingService(cfg, nil)), Logger: cfg.logger, SealCountLimit: 0,
	})
	if err != nil {
		return nil, fmt.Errorf("load the session key ring: %w", err)
	}

	return ring, nil
}

// keyRotationOf returns the reader of the setting session.keyRotationDays
// from the settings service: the effective value and its layer. With no
// settings service the default applies.
func keyRotationOf(svc *setting.Service) func(context.Context) (session.RotationSetting, error) {
	return func(ctx context.Context) (session.RotationSetting, error) {
		if svc == nil {
			return session.RotationSetting{
				Layer: string(setting.SourceDefault), Days: session.DefaultKeyRotationDays,
			}, nil
		}

		item, err := svc.Effective(ctx, setting.InstallationScope(), session.SettingKeyRotationDays)
		if err != nil {
			return session.RotationSetting{}, fmt.Errorf("read the setting %s: %w", session.SettingKeyRotationDays, err)
		}

		days, err := session.ParseKeyRotationDays(item.Value)
		if err != nil {
			return session.RotationSetting{}, err
		}

		return session.RotationSetting{Layer: string(item.Source), Days: days}, nil
	}
}

// newSessionKeysAndSignIn builds the session key ring and then the console
// sign-in, so that the sign-in can seal with the ring.
func newSessionKeysAndSignIn(
	cfg *settings, svc services, early earlyParts,
) (*session.Ring, *session.Policies, *serverapi.SignIn, error) {
	ring, err := newSessionRing(cfg)
	if err != nil {
		return nil, nil, nil, err
	}

	policies, signIn, err := newConsoleSignIn(cfg, svc.tokens, early.gates)
	if err != nil {
		return nil, nil, nil, err
	}

	return ring, policies, signIn, nil
}
