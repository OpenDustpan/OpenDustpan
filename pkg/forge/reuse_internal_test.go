package forge

import (
	"testing"
	"time"
)

// staleless is a Forge that never becomes stale.
type staleless struct{ Forge }

func (staleless) Stale() bool { return false }

// staleForge is a Forge whose credential was refused.
type staleForge struct{ Forge }

func (staleForge) Stale() bool { return true }

// oneTimer holds the timers that a keptForges starts, so that a test runs them.
type oneTimer struct {
	waits []time.Duration
	run   func()
}

func (o *oneTimer) after(d time.Duration, f func()) { o.waits, o.run = append(o.waits, d), f }

// TestThePurgeNeedsNoOpen keeps Forges and calls nothing but the timer.
func TestThePurgeNeedsNoOpen(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	timer := &oneTimer{waits: nil, run: nil}
	s := newKeptForges(func() time.Time { return now })
	s.after = timer.after

	var from forgeOrigin

	key := func(id string) keptKey { return keptKey{namespace: "acme", connection: id} }

	s.keep(key("old"), &from, staleless{Forge: nil}, now)
	s.keep(key("stale"), &from, staleForge{Forge: nil}, now)
	s.keep(key("young"), &from, staleless{Forge: nil}, now.Add(time.Minute))

	if len(timer.waits) != 1 {
		t.Fatalf("three Forges started %d timers, want 1", len(timer.waits))
	}

	for _, step := range []struct {
		wait         time.Duration
		kept, timers int
	}{
		// The stale one goes at once, and a Forge of the future is of no known age.
		{time.Minute, 2, 2},
		{keptForgeLife - time.Minute, 1, 3},
		{time.Minute, 0, 3},
	} {
		now = now.Add(step.wait)
		timer.run()

		if len(s.byConnection) != step.kept || len(timer.waits) != step.timers {
			t.Fatalf("after %s more: %d Forges and %d timers, want %d and %d",
				step.wait, len(s.byConnection), len(timer.waits), step.kept, step.timers)
		}
	}

	// The next Forge starts the timer again.
	s.keep(key("next"), &from, staleless{Forge: nil}, now)

	if len(timer.waits) != 4 || timer.waits[3] != purgeEvery {
		t.Fatalf("the waits of the timers are %v, want a fourth of %s", timer.waits, purgeEvery)
	}
}

// TestTakeRefusesAForgeByItsAge takes a Forge with no purge before.
func TestTakeRefusesAForgeByItsAge(t *testing.T) {
	t.Parallel()

	at := time.UnixMilli(1_700_000_000_000)

	for name, tt := range map[string]struct {
		age  time.Duration
		want bool
	}{
		"new":              {0, true},
		"under the limit":  {keptForgeLife - time.Millisecond, true},
		"at the limit":     {keptForgeLife, false},
		"a clock set back": {-time.Millisecond, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newKeptForges(func() time.Time { return at })
			s.after = func(time.Duration, func()) {}

			var from forgeOrigin

			key := keptKey{namespace: "acme", connection: "id"}
			s.keep(key, &from, staleless{Forge: nil}, at)

			if got := s.take(key, &from, at.Add(tt.age)) != nil; got != tt.want {
				t.Fatalf("take gave the Forge = %v, want %v", got, tt.want)
			}

			if got := len(s.byConnection) == 1; got != tt.want {
				t.Fatalf("take kept the Forge = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestEachLayerKeepsTheNamespacesApart takes a kept Forge of acme for beta. The
// key alone stops it, and the origin alone stops it.
func TestEachLayerKeepsTheNamespacesApart(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)

	var acme, beta forgeOrigin

	acme.connection.ID, acme.connection.Namespace = "same-id", "acme"
	beta.connection.ID, beta.connection.Namespace = "same-id", "beta"

	for name, tt := range map[string]struct {
		key  keptKey
		from forgeOrigin
		want bool
	}{
		"acme":                   {keyOf(&acme.connection), acme, true},
		"the key of beta":        {keyOf(&beta.connection), acme, false},
		"the origin of beta":     {keyOf(&acme.connection), beta, false},
		"the connection of beta": {keyOf(&beta.connection), beta, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newKeptForges(func() time.Time { return now })
			s.keep(keyOf(&acme.connection), &acme, staleless{Forge: nil}, now)

			if got := s.take(tt.key, &tt.from, now) != nil; got != tt.want {
				t.Fatalf("take gave a Forge = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestKeepRefusesANilPointer keeps an interface that holds a nil pointer. The
// next take would call a method of it.
func TestKeepRefusesANilPointer(t *testing.T) {
	t.Parallel()

	var none *staleless

	var from forgeOrigin

	s := newKeptForges(func() time.Time { return time.Time{} })
	if s.keep(keptKey{namespace: "acme", connection: "id"}, &from, none, time.Time{}) != nil {
		t.Fatal("keep kept a nil pointer")
	}
}
