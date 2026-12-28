package dustpan

import (
	"context"
	"errors"
	"fmt"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// errNoSessionKeys reports a store that keeps no session keys: the server
// mounts no ring and no console sign-in.
var errNoSessionKeys = errors.New("the store keeps no session keys")

// errPartialKeyStore reports a store with some of the methods of
// session.KeyStore. It stops the start.
var errPartialKeyStore = errors.New(
	"the store has ListKeys and does not implement session.KeyStore: add each method of that port, also AddFirstKey",
)

// keyLister is the method that marks a store that keeps session keys.
type keyLister interface {
	ListKeys(ctx context.Context) ([]session.WrappedKey, error)
}

// newSessionRing builds the session key ring of the store, or returns nil for
// a store that keeps no session keys. The start-up step loadSessionKeys loads
// it, and the ring refuses each seal and each open until then.
func newSessionRing(cfg *settings) (*sessionkeysvc.Ring, error) {
	// A store with no session keys gives a nil ring and the error
	// errNoSessionKeys, which the caller reads as no ring.
	keys, ok := cfg.namespaceStore.(session.KeyStore)
	if !ok {
		// A store that lists session keys and lacks another method would lose
		// the console sign-in with no message.
		if _, lists := cfg.namespaceStore.(keyLister); lists {
			return nil, errPartialKeyStore
		}

		return nil, errNoSessionKeys
	}

	ring, err := sessionkeysvc.BuildRing(sessionkeysvc.RingConfig{
		Store: keys, Wrapper: cfg.secretWrapper, Clock: cfg.now,
		Setting: keyRotationOf(newSettingService(cfg, nil)), Logger: cfg.logger, SealCountLimit: 0,
	})
	if err != nil {
		return nil, fmt.Errorf("build the session key ring: %w", err)
	}

	return ring, nil
}

// loadSessionKeys is the start-up step that loads the session key ring, or
// makes its first version. A stored version that does not unwrap with the
// key-encryption key stops the start.
func (s *Server) loadSessionKeys(ctx context.Context) error {
	if s.sessionKeys == nil {
		return nil
	}

	if err := s.sessionKeys.Load(ctx); err != nil {
		return fmt.Errorf("load the session key ring: %w", err)
	}

	return nil
}

// keyRotationOf returns the reader of the setting session.keyRotationDays
// from the settings service: the effective value and its layer. With no
// settings service the default applies.
func keyRotationOf(svc *setting.Service) func(context.Context) (sessionkeysvc.RotationSetting, error) {
	return func(ctx context.Context) (sessionkeysvc.RotationSetting, error) {
		if svc == nil {
			return sessionkeysvc.RotationSetting{
				Layer: string(setting.SourceDefault), Days: session.DefaultKeyRotationDays,
			}, nil
		}

		item, err := svc.Effective(ctx, setting.InstallationScope(), session.SettingKeyRotationDays)
		if err != nil {
			return sessionkeysvc.RotationSetting{}, fmt.Errorf(
				"read the setting %s: %w",
				session.SettingKeyRotationDays,
				err,
			)
		}

		days, err := session.ParseKeyRotationDays(item.Value)
		if err != nil {
			return sessionkeysvc.RotationSetting{}, err
		}

		return sessionkeysvc.RotationSetting{Layer: string(item.Source), Days: days}, nil
	}
}

// consoleParts are the session key ring, the session policy service and the
// console sign-in.
type consoleParts struct {
	ring     *sessionkeysvc.Ring
	policies *session.Policies
	signIn   *serverapi.SignIn
}

// newConsoleParts builds the session key ring and then the console sign-in,
// so that the sign-in can seal with the ring.
func newConsoleParts(cfg *settings, svc services, early earlyParts) (consoleParts, error) {
	none := consoleParts{ring: nil, policies: nil, signIn: nil}

	ring, err := newSessionRing(cfg)
	if err != nil && !errors.Is(err, errNoSessionKeys) {
		return none, err
	}

	policies, signIn, err := newConsoleSignIn(cfg, svc.tokens, early.gates, ring)
	if err != nil {
		return none, err
	}

	return consoleParts{ring: ring, policies: policies, signIn: signIn}, nil
}
