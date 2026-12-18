package dustpan

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// newSessionRing loads the session key ring of the store, or makes its first
// version. It returns nil for a store that keeps no session keys. A stored
// version that does not unwrap with the key-encryption key stops the start.
func newSessionRing(cfg *settings) (*session.Ring, error) {
	keys, ok := cfg.namespaceStore.(session.KeyStore)
	if !ok {
		return nil, nil //nolint:nilnil // A store with no session keys mounts no ring.
	}

	ring, err := session.NewRing(context.Background(), session.RingConfig{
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
