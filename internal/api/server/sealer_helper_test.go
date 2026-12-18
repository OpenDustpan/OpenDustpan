package server_test

import (
	"context"
	"crypto/rand"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// testKeyBytes is the length of a key-encryption key of the tests.
const testKeyBytes = 32

// testSealer returns the sealer of a loaded session key ring over a store in
// memory, for the sign-in of a test handler. It panics on an error: a test
// helper with no *testing.T cannot fail a test.
//
//nolint:ireturn // The helper gives the port that the sign-in takes.
func testSealer() session.Sealer {
	key := make([]byte, testKeyBytes)
	_, _ = rand.Read(key)

	w, err := secret.NewBuiltinWrapper(key)
	if err != nil {
		panic(err)
	}

	ring, err := session.NewRing(context.Background(), session.RingConfig{
		Store: sessiontest.NewMemKeyStore(), Wrapper: w, Clock: time.Now,
		Setting: func(context.Context) (session.RotationSetting, error) {
			return session.RotationSetting{Layer: "default", Days: session.DefaultKeyRotationDays}, nil
		},
		Logger: slog.New(slog.DiscardHandler), SealCountLimit: 0,
	})
	if err != nil {
		panic(err)
	}

	return ring.Sealer()
}
