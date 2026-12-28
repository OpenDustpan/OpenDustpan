package sessionkeysvc_test

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestRotateRefusesAStoreWithAForeignVersion proves that an instance does not
// add its version to a store that another key-encryption key wrapped. After a
// restore emptied the store, an instance with another key can store the first
// version. The instance that ran before then still answers requests.
func TestRotateRefusesAStoreWithAForeignVersion(t *testing.T) {
	t.Parallel()

	for name, retireAll := range map[string]bool{"a rotation": false, "a rotation that retires all": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := sessionkeytest.NewRingHarness(t)

			key := make([]byte, 32)
			_, _ = rand.Read(key)

			foreign, err := secret.NewBuiltinWrapper(key)
			ok(t, err)

			h.Store.Empty()

			other := h
			other.Wrapper = foreign
			other.NewReplica(t, h.Clock, 0)

			before := len(h.Store.Entries())

			_, err = h.Ring.Rotate(
				t.Context(),
				sessionkeysvc.RotateRequest{Reason: "routine rotation", RetireAll: retireAll},
				h.Store.Entries()[0],
			)
			if !errors.Is(err, sessionkeysvc.ErrKeyUnwrap) {
				t.Fatalf("Rotate = %v, want ErrKeyUnwrap", err)
			}

			keys, err := h.Store.ListKeys(t.Context())
			ok(t, err)

			if len(keys) != 1 || keys[0].WrapperID != foreign.ID() || len(h.Store.Entries()) != before {
				t.Fatalf("%d versions and %d new entries, want the foreign version only and no entry",
					len(keys), len(h.Store.Entries())-before)
			}
		})
	}
}

// emptiedStore is a store that a restore empties after each first version.
type emptiedStore struct{ *sessionkeytest.MemKeyStore }

func (s emptiedStore) ListKeys(context.Context) ([]session.WrappedKey, error) { return nil, nil }

// TestALoadThatEndsWithNoVersionFails proves that a ring with no version does
// not count as loaded.
func TestALoadThatEndsWithNoVersionFails(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)

	_, err := sessionkeysvc.NewRing(t.Context(), sessionkeysvc.RingConfig{
		Store: emptiedStore{sessionkeytest.NewMemKeyStore()}, Wrapper: h.Wrapper, Clock: h.Clock.Now,
		Setting: func(context.Context) (sessionkeysvc.RotationSetting, error) {
			return sessionkeysvc.RotationSetting{Layer: "default", Days: session.DefaultKeyRotationDays}, nil
		},
		Logger: slog.New(slog.DiscardHandler), SealCountLimit: 0,
	})
	if err == nil {
		t.Fatal("NewRing with a store that lost its version = nil, want an error")
	}
}
