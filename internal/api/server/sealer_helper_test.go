package server_test

import (
	"context"
	"crypto/rand"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// testKeyBytes is the length of a key-encryption key of the tests.
const testKeyBytes = 32

// testSealer returns the sealer of a new test ring, for the sign-in of a test
// handler.
func testSealer() sessionkeysvc.RingSealer { return testRing().Sealer() }

// testStateSealer returns the state sealer of a new test ring, for the sign-in
// request cookie of a test handler.
func testStateSealer() sessionkeysvc.RingStateSealer { return testRing().StateSealer() }

// testRing returns a loaded session key ring over a store in memory. It panics on an error: a test
// helper with no *testing.T cannot fail a test.
func testRing() *sessionkeysvc.Ring {
	return testRingOver(sessionkeytest.NewMemKeyStore())
}

// testRingOver shares the version that authenticates a redirect with the
// session store that checks it when the provider exchange ends.
func testRingOver(store session.KeyStore) *sessionkeysvc.Ring {
	key := make([]byte, testKeyBytes)
	_, _ = rand.Read(key)

	w, err := secret.NewBuiltinWrapper(key)
	if err != nil {
		panic(err)
	}

	ring, err := sessionkeysvc.NewRing(context.Background(), sessionkeysvc.RingConfig{
		Store: store, Wrapper: w, Clock: time.Now,
		Setting: func(context.Context) (sessionkeysvc.RotationSetting, error) {
			return sessionkeysvc.RotationSetting{Layer: "default", Days: session.DefaultKeyRotationDays}, nil
		},
		Logger: slog.New(slog.DiscardHandler), SealCountLimit: 0,
	})
	if err != nil {
		panic(err)
	}

	return ring
}
