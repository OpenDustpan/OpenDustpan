package samlreplay_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/samlreplay"
	"opendustpan.org/opendustpan/internal/samlreplay/samlreplaytest"
	"opendustpan.org/opendustpan/pkg/session"
)

var errStore = errors.New("samlreplay test: the store failed")

// spyStore answers err and keeps the arguments of the last call. It checks
// nothing.
type spyStore struct {
	err       error
	at, until time.Time
	digest    samlreplay.Digest
	calls     int
}

func newSpy(err error) *spyStore {
	return &spyStore{err: err, at: time.Time{}, until: time.Time{}, digest: samlreplay.Digest{}, calls: 0}
}

func (s *spyStore) UseAssertion(_ context.Context, _ string, d samlreplay.Digest, at, until time.Time) error {
	s.calls++
	s.digest, s.at, s.until = d, at, until

	return s.err
}

func (s *spyStore) PruneAssertions(context.Context, time.Time) (int64, error) {
	return 0, s.err
}

func start() time.Time {
	return time.UnixMilli(1_800_000_000_000)
}

func assertions(t *testing.T, store samlreplay.Store, now func() time.Time) *samlreplay.Assertions {
	t.Helper()

	a, err := samlreplay.New(store, now)
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	return a
}

// TestUseRefusesHostileInput proves that Use refuses each value alone: the store
// of this test checks nothing.
func TestUseRefusesHostileInput(t *testing.T) {
	t.Parallel()

	end := start().Add(5 * time.Minute)

	for _, tc := range []struct {
		end          time.Time
		name         string
		provider, id string
	}{
		{name: "no provider", provider: "", id: "_a", end: end},
		{name: "a long provider", provider: strings.Repeat("p", 33), id: "_a", end: end},
		{name: "no ID", provider: "corp", id: "", end: end},
		{name: "a long ID", provider: "corp", id: strings.Repeat("a", samlreplay.MaxAssertionIDLength+1), end: end},
		{name: "no end", provider: "corp", id: "_a", end: time.Time{}},
		{name: "an end past the limit", provider: "corp", id: "_a", end: longestEnd(start()).Add(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			spy := newSpy(nil)

			err := assertions(t, spy, start).Use(t.Context(), tc.provider, tc.id, tc.end)
			if !errors.Is(err, session.ErrMethodInput) || spy.calls != 0 {
				t.Fatalf("Use() = %v with %d writes, want ErrMethodInput and no write", err, spy.calls)
			}
		})
	}
}

// TestUseFailsClosed proves that a failed write is an error, and not a pass.
func TestUseFailsClosed(t *testing.T) {
	t.Parallel()

	err := assertions(t, newSpy(errStore), start).Use(t.Context(), "corp", "_a", start().Add(time.Minute))
	if !errors.Is(err, errStore) || errors.Is(err, session.ErrReplay) {
		t.Fatalf("Use() = %v, want the error of the store", err)
	}
}

// TestAReplayIsRefusedWhileTheAssertionCounts proves that a record lives as long
// as a server can accept the assertion: its end plus the clock skew. The end is
// between two milliseconds, and the longest that the limit allows: a life of 1 hour
// from an identity provider whose clock is 2 minutes ahead.
func TestAReplayIsRefusedWhileTheAssertionCounts(t *testing.T) {
	t.Parallel()

	now := start().Add(300 * time.Microsecond)
	a := assertions(t, samlreplaytest.NewMemoryStore(), func() time.Time { return now })
	end := longestEnd(now)

	if err := a.Use(t.Context(), "corp", "_a", end); err != nil {
		t.Fatalf("first Use() = %v, want nil", err)
	}

	for _, at := range []time.Time{
		now, end.Add(-time.Nanosecond), end, end.Add(samlreplay.ClockSkew - time.Second),
		end.Add(samlreplay.ClockSkew - time.Nanosecond),
	} {
		now = at

		if err := a.Use(t.Context(), "corp", "_a", end); !errors.Is(err, session.ErrReplay) {
			t.Fatalf("replay at the end %s = %v, want ErrReplay", at.Sub(end), err)
		}
	}

	now = end.Add(samlreplay.ClockSkew + time.Millisecond)

	if err := a.Use(t.Context(), "corp", "_a", end); !errors.Is(err, session.ErrMethodInput) {
		t.Fatalf("Use() of an ended assertion = %v, want ErrMethodInput", err)
	}
}

// TestUseRoundsTheEndUp proves that a store that cuts a time to milliseconds
// does not end a record early.
func TestUseRoundsTheEndUp(t *testing.T) {
	t.Parallel()

	spy := newSpy(nil)
	end := start().Add(time.Minute + time.Nanosecond)

	if err := assertions(t, spy, start).Use(t.Context(), "corp", "_a", end); err != nil {
		t.Fatalf("Use() = %v", err)
	}

	want := start().Add(time.Minute + samlreplay.ClockSkew + time.Millisecond)
	if !spy.until.Equal(want) || !spy.at.Equal(start()) || spy.digest != samlreplay.DigestOf("_a") {
		t.Fatalf("the store got %v until %v, want until %v and the digest of the ID", spy.at, spy.until, want)
	}
}

// TestNewNeedsAStoreAndAClock is the table of the arguments of New.
func TestNewNeedsAStoreAndAClock(t *testing.T) {
	t.Parallel()

	if _, err := samlreplay.New(nil, start); !errors.Is(err, session.ErrMethodInput) {
		t.Errorf("New() with no store = %v, want ErrMethodInput", err)
	}

	if _, err := samlreplay.New(samlreplaytest.NewMemoryStore(), nil); !errors.Is(err, session.ErrMethodInput) {
		t.Errorf("New() with no clock = %v, want ErrMethodInput", err)
	}
}

// longestEnd returns the latest NotOnOrAfter that a server accepts at now. The
// numbers are written out, so a changed limit fails the tests.
func longestEnd(now time.Time) time.Time {
	return now.Add(time.Hour + 2*time.Minute)
}
