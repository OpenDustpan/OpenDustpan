package sessionkeytest

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// firstKeyRounds is the number of times that a case repeats a race of two
// first starts. Each round needs an empty store.
const firstKeyRounds = 20

// FirstKeyHarness is the stores of two first starts on one empty database, and
// a reader of the entries of the scope audit.ServerScope. The two stores are
// two handles where the database accepts two servers, and else one handle.
type FirstKeyHarness struct {
	Stores  [2]session.KeyStore
	Entries func(t *testing.T) []audit.Entry
}

// RunFirstKey runs the conformance suite of session.KeyStore.AddFirstKey and
// of two first starts at the same time. The factory returns an empty store.
func RunFirstKey(t *testing.T, factory func(t *testing.T) FirstKeyHarness) {
	t.Helper()

	cases := map[string]func(t *testing.T, factory func(t *testing.T) FirstKeyHarness){
		"AddFirstStoresOneVersionOnly":           firstKeyStoresOneVersionOnly,
		"AddFirstWithABadInputChangesNothing":    firstKeyBadInput,
		"ConcurrentAddFirstStoresOneVersion":     firstKeyConcurrentAdds,
		"TwoFirstStartsWithDifferentKeysHaveOne": firstKeyDifferentKeys,
		"TwoFirstStartsWithTheSameKeyShareIt":    firstKeySameKey,
	}

	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fn(t, factory)
		})
	}
}

// eachRound runs one race on a new store in each round. A round is a subtest,
// so its stores close before the next round opens its own.
func eachRound(
	t *testing.T, factory func(t *testing.T) FirstKeyHarness, race func(t *testing.T, h FirstKeyHarness),
) {
	t.Helper()

	for round := range firstKeyRounds {
		t.Run(fmt.Sprintf("round %d", round), func(t *testing.T) { race(t, factory(t)) })
	}
}

// addFirst calls AddFirstKey with a new version and returns the version.
func addFirst(t *testing.T, s session.KeyStore) (session.WrappedKey, bool, error) {
	t.Helper()

	k := wrapped(keyStoreStart())
	stored, err := s.AddFirstKey(t.Context(), k, keyEntry(sessionkeysvc.ActionKeyAdded, k.ID))

	return k, stored, err
}

func firstKeyStoresOneVersionOnly(t *testing.T, factory func(t *testing.T) FirstKeyHarness) {
	t.Helper()

	h := factory(t)

	first, stored, err := addFirst(t, h.Stores[0])
	wantOK(t, err)

	if !stored || !hasEntry(h.Entries(t), sessionkeysvc.ActionKeyAdded, "session-key:"+first.ID) {
		t.Fatalf("the first call: stored = %t, want true and its audit entry", stored)
	}

	second, stored, err := addFirst(t, h.Stores[1])
	wantOK(t, err)

	if stored || hasEntry(h.Entries(t), sessionkeysvc.ActionKeyAdded, "session-key:"+second.ID) {
		t.Fatalf("the second call: stored = %t, want false and no audit entry", stored)
	}

	if got := ids(list(t, h.Stores[1])); len(got) != 1 || got[0] != first.ID {
		t.Fatalf("ListKeys = %v, want %s only", got, first.ID)
	}
}

func firstKeyBadInput(t *testing.T, factory func(t *testing.T) FirstKeyHarness) {
	t.Helper()

	s := factory(t).Stores[0]

	bad := wrapped(keyStoreStart())
	bad.Ciphertext = nil

	if stored, err := s.AddFirstKey(t.Context(), bad, keyEntry(sessionkeysvc.ActionKeyAdded, bad.ID)); stored ||
		!errors.Is(err, session.ErrInvalid) {
		t.Fatalf("an invalid version: %t, %v, want ErrInvalid", stored, err)
	}

	if stored, err := s.AddFirstKey(t.Context(), wrapped(keyStoreStart()), badEntry()); stored ||
		!errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("an invalid entry: %t, %v, want ErrInvalidEntry", stored, err)
	}

	if got := list(t, s); len(got) != 0 {
		t.Fatalf("ListKeys has %d keys, want none", len(got))
	}

	// A store with a version refuses the same input: it does not answer that
	// another version is there.
	_, _, err := addFirst(t, s)
	wantOK(t, err)

	if _, err := s.AddFirstKey(t.Context(), bad, keyEntry(sessionkeysvc.ActionKeyAdded, bad.ID)); !errors.Is(
		err, session.ErrInvalid,
	) {
		t.Fatalf("an invalid version for a store with a version: %v, want ErrInvalid", err)
	}

	if _, err := s.AddFirstKey(t.Context(), wrapped(keyStoreStart()), badEntry()); !errors.Is(
		err, audit.ErrInvalidEntry,
	) {
		t.Fatalf("an invalid entry for a store with a version: %v, want ErrInvalidEntry", err)
	}
}

func firstKeyConcurrentAdds(t *testing.T, factory func(t *testing.T) FirstKeyHarness) {
	t.Helper()

	eachRound(t, factory, func(t *testing.T, h FirstKeyHarness) {
		t.Helper()

		var (
			wg     sync.WaitGroup
			stored [2]bool
			errs   [2]error
		)

		start := make(chan struct{})

		for i, s := range h.Stores {
			wg.Go(func() {
				<-start

				_, stored[i], errs[i] = addFirst(t, s)
			})
		}

		close(start)
		wg.Wait()
		wantOK(t, errors.Join(errs[:]...))

		if got := list(t, h.Stores[0]); stored[0] == stored[1] || len(got) != 1 {
			t.Fatalf("stored = %v with %d keys, want one call that stores one key", stored, len(got))
		}
	})
}

// meetingStore holds the first list of a ring until the other ring listed
// too. So both rings see the store before either one adds its version.
type meetingStore struct {
	session.KeyStore

	meet *sync.WaitGroup
	once *sync.Once
}

// ListKeys implements session.KeyStore.
func (s meetingStore) ListKeys(ctx context.Context) ([]session.WrappedKey, error) {
	ks, err := s.KeyStore.ListKeys(ctx)

	s.once.Do(func() {
		s.meet.Done()
		s.meet.Wait()
	})

	if err != nil {
		return nil, fmt.Errorf("list the session keys: %w", err)
	}

	return ks, nil
}

// newWrapper returns a wrapper with a new key-encryption key.
func newWrapper(t *testing.T) *secret.BuiltinWrapper {
	t.Helper()

	key := make([]byte, 32)
	_, _ = rand.Read(key)

	w, err := secret.NewBuiltinWrapper(key)
	if err != nil {
		t.Fatalf("NewBuiltinWrapper: %v", err)
	}

	return w
}

// startTwo starts a ring on each store of h at the same time, each with its
// own wrapper. Both list the store before either one adds a version.
func startTwo(t *testing.T, h FirstKeyHarness, wrappers [2]secret.Wrapper) ([2]*sessionkeysvc.Ring, [2]error) {
	t.Helper()

	var (
		wg    sync.WaitGroup
		meet  sync.WaitGroup
		rings [2]*sessionkeysvc.Ring
		errs  [2]error
	)

	meet.Add(len(h.Stores))

	for i, s := range h.Stores {
		wg.Go(func() {
			rings[i], errs[i] = sessionkeysvc.NewRing(t.Context(), sessionkeysvc.RingConfig{
				Store:   meetingStore{KeyStore: s, meet: &meet, once: &sync.Once{}},
				Wrapper: wrappers[i], Clock: harnessStart,
				Setting: func(context.Context) (sessionkeysvc.RotationSetting, error) {
					return sessionkeysvc.RotationSetting{Layer: "default", Days: session.DefaultKeyRotationDays}, nil
				},
				Logger: slog.New(slog.DiscardHandler), SealCountLimit: 0,
			})
		})
	}

	wg.Wait()

	return rings, errs
}

func firstKeyDifferentKeys(t *testing.T, factory func(t *testing.T) FirstKeyHarness) {
	t.Helper()

	eachRound(t, factory, func(t *testing.T, h FirstKeyHarness) {
		t.Helper()

		wrappers := [2]secret.Wrapper{newWrapper(t), newWrapper(t)}
		_, errs := startTwo(t, h, wrappers)

		winner, loser := 0, 1
		if errs[0] != nil {
			winner, loser = 1, 0
		}

		if errs[winner] != nil || !errors.Is(errs[loser], sessionkeysvc.ErrKeyUnwrap) {
			t.Fatalf("errors = %v, want one start and one ErrKeyUnwrap", errs)
		}

		got := list(t, h.Stores[0])
		if len(got) != 1 || got[0].WrapperID != wrappers[winner].ID() {
			t.Fatalf("%d session keys, want one, of the start that won", len(got))
		}
	})
}

func firstKeySameKey(t *testing.T, factory func(t *testing.T) FirstKeyHarness) {
	t.Helper()

	eachRound(t, factory, func(t *testing.T, h FirstKeyHarness) {
		t.Helper()

		w := newWrapper(t)

		rings, errs := startTwo(t, h, [2]secret.Wrapper{w, w})
		if err := errors.Join(errs[:]...); err != nil {
			t.Fatalf("%v, want two starts", err)
		}

		if got := list(t, h.Stores[0]); len(got) != 1 {
			t.Fatalf("%d session keys, want one", len(got))
		}

		for i, r := range rings {
			sealed, err := r.StateSealer().SealNonce(t.Context(), harnessStart())
			wantOK(t, err)

			if _, err = rings[1-i].StateSealer().OpenNonce(t.Context(), sealed, harnessStart()); err != nil {
				t.Fatalf("the ring %d does not open a value of the ring %d: %v", 1-i, i, err)
			}
		}
	})
}
