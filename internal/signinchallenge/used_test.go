package signinchallenge_test

import (
	"encoding/binary"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/signinchallenge"
)

// start returns the claims of the start number n at the time at.
func start(n uint64, at time.Time) *signinchallenge.Claims {
	c := &signinchallenge.Claims{
		CreatedAt: at, ExpiresAt: at.Add(5 * time.Minute), Kind: "sign-in",
		Challenge: [signinchallenge.Size]byte{},
	}
	binary.BigEndian.PutUint64(c.Challenge[:], n)

	return c
}

func TestUsedTakesAChallengeOnce(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	u, c := signinchallenge.NewUsed(), start(1, at)

	var (
		taken atomic.Int64
		done  sync.WaitGroup
	)

	for range 50 {
		done.Go(func() {
			if u.Take(c, at) {
				taken.Add(1)
			}
		})
	}

	done.Wait()

	if n := taken.Load(); n != 1 {
		t.Fatalf("%d calls took one challenge, want 1", n)
	}

	if !u.Take(start(2, at), at) {
		t.Fatal("a used challenge refused another one")
	}

	u.GiveBack(c)

	if !u.Take(c, at) || u.Take(c, at) {
		t.Fatal("a challenge that came back must work one more time")
	}
}

// TestUsedForgetsTheOldest proves the bound of the memory: over MaxUsed only the
// oldest challenge is forgotten, and an expired one makes room.
func TestUsedForgetsTheOldest(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	u := signinchallenge.NewUsed()

	for n := range uint64(signinchallenge.MaxUsed) {
		if !u.Take(start(n, at), at) {
			t.Fatalf("challenge %d was refused", n)
		}
	}

	if u.Take(start(0, at), at) || u.Take(start(1, at), at) {
		t.Fatal("a challenge was forgotten under the bound")
	}

	if !u.Take(start(signinchallenge.MaxUsed, at), at) {
		t.Fatal("a new challenge was refused at the bound")
	}

	if u.Take(start(1, at), at) {
		t.Fatal("the second challenge was forgotten, want only the oldest")
	}

	if !u.Take(start(0, at), at) {
		t.Fatal("the oldest challenge is kept over the bound")
	}

	later := at.Add(5 * time.Minute)
	if !u.Take(start(3, at), later) {
		t.Fatal("an expired challenge is kept")
	}
}
