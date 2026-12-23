package mfasvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

var errCountDown = errors.New("count down")

// glassOnly has a person for every ID. Only prn-glass is a break-glass account.
type glassOnly struct{}

func (glassOnly) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	var p principal.Principal

	p.ID, p.BreakGlass = id, id == "prn-glass"

	return p, nil
}

// alertCounter is a count that locks at its limit. It fails the calls after
// failAfter of them.
type alertCounter struct {
	authgate.NameLockCounter

	added     []time.Time
	failAfter int
	// others is the count of calls for a person who is no break-glass account.
	others int
}

func (c *alertCounter) AddNameFailure(ctx context.Context, f authgate.NameFailure) (authgate.NameLock, error) {
	var none authgate.NameLock

	if err := ctx.Err(); err != nil {
		return none, fmt.Errorf("count: %w", err)
	}

	if f.Name != "prn-glass" {
		c.others++

		return none, nil
	}

	c.added = append(c.added, time.Now())

	switch {
	case len(c.added) > c.failAfter:
		return none, errCountDown
	case len(c.added) > f.Rule.Limit:
		return none, authgate.ErrNameLocked
	default:
		return none, nil
	}
}

// countingService returns a service that counts failures with counter.
func countingService(t *testing.T, counter authgate.NameLockCounter) *Service {
	t.Helper()

	s := queueService(t)
	s.log = slog.New(slog.DiscardHandler)
	s.WatchBreakGlass(glassOnly{}, counter)

	return s
}

// failTimes leaves n failures of the person personID.
func failTimes(s *Service, personID string, n int) {
	var actor Actor

	var key mfa.Passkey

	key.PersonID = personID

	for range n {
		s.noteFailure(actor.Entry, &key)
	}
}

// TestFloodOfFailuresHasOneWriter sends 1,000 failures at one time, two times. The
// requests write nothing. One run writes the count one second later, stops at the
// alert, and then makes one try for all failures of the next second.
func TestFloodOfFailuresHasOneWriter(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		count := &alertCounter{NameLockCounter: nil, added: nil, failAfter: 1 << 20, others: 0}
		s := countingService(t, count)
		begin := time.Now()

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})

		go func() {
			defer close(done)

			s.RunGlassFailures(ctx)
		}()

		for _, want := range []int{authgate.BreakGlassAlertLimit, authgate.BreakGlassAlertLimit + 1} {
			before := len(count.added)

			failTimes(s, "prn-glass", 1000)
			failTimes(s, "prn-other", 1)
			synctest.Wait()

			if len(count.added) != before {
				t.Fatalf("counts in the time of the requests = %d, want 0", len(count.added)-before)
			}

			<-time.After(glassCountPause)
			synctest.Wait()

			if len(count.added) != want {
				t.Fatalf("counts = %d, want %d", len(count.added), want)
			}
		}

		if count.others != 0 {
			t.Errorf("counts of a person who is no break-glass account = %d, want 0", count.others)
		}

		if first := count.added[0].Sub(begin); first != glassCountPause {
			t.Errorf("first count after %s, want %s", first, glassCountPause)
		}

		cancel()
		<-done
	})
}

// TestFailuresOfAStoppedServer stops the run before its write. The last call
// writes the count, and a second one writes nothing.
func TestFailuresOfAStoppedServer(t *testing.T) {
	t.Parallel()

	count := &alertCounter{NameLockCounter: nil, added: nil, failAfter: 1 << 20, others: 0}
	s := countingService(t, count)

	failTimes(s, "prn-glass", 3)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.RunGlassFailures(ctx)

	for range 2 {
		s.CountGlassFailures(t.Context())
	}

	if len(count.added) != 3 {
		t.Fatalf("counts = %d, want 3", len(count.added))
	}
}

// TestFailedCountStops makes the count fail at its second call. The write ends
// there, so a store that is down gets no more calls.
func TestFailedCountStops(t *testing.T) {
	t.Parallel()

	count := &alertCounter{NameLockCounter: nil, added: nil, failAfter: 1, others: 0}
	s := countingService(t, count)

	failTimes(s, "prn-glass", 5)
	s.CountGlassFailures(t.Context())

	if len(count.added) != 2 {
		t.Fatalf("counts = %d, want 2", len(count.added))
	}
}

// slowCounter is a count that takes one second, or the time to the end of the
// context.
type slowCounter struct {
	authgate.NameLockCounter

	added atomic.Int32
}

func (c *slowCounter) AddNameFailure(ctx context.Context, _ authgate.NameFailure) (authgate.NameLock, error) {
	var none authgate.NameLock

	select {
	case <-ctx.Done():
		return none, fmt.Errorf("count: %w", ctx.Err())
	case <-time.After(time.Second):
		c.added.Add(1)

		return none, nil
	}
}

// TestStopDuringACount stops the server while a run writes counts. The run writes
// the failures that it took, and a slow store holds it for denyTimeout at most.
func TestStopDuringACount(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		failures int
		want     int32
		took     time.Duration
	}{
		{name: "all written", failures: 3, want: 3, took: 3 * time.Second},
		{name: "time limit", failures: 9, want: 5, took: denyTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				count := &slowCounter{NameLockCounter: nil, added: atomic.Int32{}}
				s := countingService(t, count)
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})

				go func() {
					defer close(done)

					s.RunGlassFailures(ctx)
				}()

				failTimes(s, "prn-glass", tc.failures)

				<-time.After(glassCountPause)
				synctest.Wait()

				begin := time.Now()

				cancel()
				<-done

				took := time.Since(begin)
				if n := count.added.Load(); n < tc.want-1 || n > tc.want || took != tc.took {
					t.Errorf("counts = %d after %s, want %d after %s", n, took, tc.want, tc.took)
				}
			})
		})
	}
}
