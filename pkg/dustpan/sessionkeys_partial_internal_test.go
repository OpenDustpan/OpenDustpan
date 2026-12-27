package dustpan

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

// listOnlyStore has one method of session.KeyStore.
type listOnlyStore struct{ namespace.Store }

func (listOnlyStore) ListKeys(context.Context) ([]session.WrappedKey, error) { return nil, nil }

// TestAPartialSessionKeyStoreStopsTheStart proves that a store with some of the
// methods of session.KeyStore does not start as a store that keeps no keys.
func TestAPartialSessionKeyStoreStopsTheStart(t *testing.T) {
	t.Parallel()

	cfg := defaultSettings()

	cfg.namespaceStore = listOnlyStore{Store: nil}
	if _, err := newSessionRing(cfg); !errors.Is(err, errPartialKeyStore) {
		t.Errorf("a store with ListKeys only: %v, want errPartialKeyStore", err)
	}

	cfg.namespaceStore = struct{ namespace.Store }{nil}
	if _, err := newSessionRing(cfg); !errors.Is(err, errNoSessionKeys) {
		t.Errorf("a store with no session keys: %v, want errNoSessionKeys", err)
	}
}
