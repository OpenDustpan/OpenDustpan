// Package samlreplaytest holds the conformance suite of samlreplay.Store and an
// in-memory store for tests.
package samlreplaytest

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/samlreplay"
	"opendustpan.org/opendustpan/pkg/session"
)

// suiteProvider is the ID of the provider of the cases.
const suiteProvider = "corp"

// The times and the counts of the cases.
const (
	startMillis    = 1_800_000_000_000
	midpointOffset = 30 * time.Minute
	skewInterval   = 2 * time.Minute
	endedCount     = 2
	// fractionalOffset is a part of a millisecond.
	fractionalOffset = 300 * time.Microsecond
)

// longProvider is one more than the longest ID of a provider.
const longProvider = 33

// The numbers of the assertions of the cases.
const (
	first = iota
	second
	third
)

// Harness gives Run its handles on one database.
type Harness struct {
	// Open returns a handle on the database of the case. Two calls give two
	// handles on the same rows, as two servers of one installation hold. A
	// store that allows one handle may return the same handle again.
	Open func(t *testing.T) samlreplay.Store
	// Reopen closes the handle old and returns a new handle on the same
	// rows, as a restart does.
	Reopen func(t *testing.T, old samlreplay.Store) samlreplay.Store
}

// Run runs the conformance suite of a samlreplay.Store. The
// factory returns a harness over an empty database.
func Run(t *testing.T, factory func(t *testing.T) Harness) {
	t.Helper()

	cases := []struct {
		run  func(t *testing.T, h Harness)
		name string
	}{
		{name: "TheFirstUseIsNil", run: caseTheFirstUseIsNil},
		{name: "ASecondUseIsErrReplay", run: caseASecondUseIsErrReplay},
		{name: "AReplayDoesNotMoveTheUntil", run: caseAReplayDoesNotMoveTheUntil},
		{name: "ADifferentDigestOrProviderIsIndependent", run: caseADifferentDigestOrProviderIsIndependent},
		{name: "ARecordEndsAtItsUntil", run: caseARecordEndsAtItsUntil},
		{name: "AnotherHandleSeesTheRecord", run: caseAnotherHandleSeesTheRecord},
		{name: "AReopenedStoreKeepsTheRecord", run: caseAReopenedStoreKeepsTheRecord},
		{name: "ConcurrentUsesOfOneAssertionPassOnce", run: caseConcurrentUsesOfOneAssertionPassOnce},
		{name: "ConcurrentUsesAfterAnExpiryPassOnce", run: caseConcurrentUsesAfterAnExpiryPassOnce},
		{name: "PruneDeletesTheEndedRecordsOnly", run: casePruneDeletesTheEndedRecordsOnly},
		{name: "TheLongestAssertionWorksOnce", run: caseTheLongestAssertionWorksOnce},
		{name: "HostileInputIsErrMethodInput", run: caseHostileInputIsErrMethodInput},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(t, factory(t))
		})
	}
}

// suiteStart() returns the time at which the cases start.
func suiteStart() time.Time {
	return time.UnixMilli(startMillis)
}

// digestOf returns the digest of the assertion number i.
func digestOf(i int) samlreplay.Digest {
	return samlreplay.DigestOf("_" + strconv.Itoa(i) + "-assertion")
}

// caseTheFirstUseIsNil is the case TheFirstUseIsNil.
func caseTheFirstUseIsNil(t *testing.T, h Harness) {
	t.Helper()

	err := h.Open(t).
		UseAssertion(t.Context(), suiteProvider, digestOf(second), suiteStart(), suiteStart().Add(samlreplay.MaxLife))
	if err != nil {
		t.Fatalf("UseAssertion() = %v, want nil", err)
	}
}

// caseASecondUseIsErrReplay is the case ASecondUseIsErrReplay.
func caseASecondUseIsErrReplay(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t)
	until := suiteStart().Add(samlreplay.MaxLife)

	if err := s.UseAssertion(t.Context(), suiteProvider, digestOf(second), suiteStart(), until); err != nil {
		t.Fatalf("UseAssertion() = %v, want nil", err)
	}

	err := s.UseAssertion(t.Context(), suiteProvider, digestOf(second), suiteStart().Add(time.Minute), until)
	if !errors.Is(err, session.ErrReplay) {
		t.Fatalf("second UseAssertion() = %v, want ErrReplay", err)
	}
}

// caseAReplayDoesNotMoveTheUntil is the case AReplayDoesNotMoveTheUntil: a
// refused replay with a later until must not extend the record.
func caseAReplayDoesNotMoveTheUntil(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t)

	err := s.UseAssertion(
		t.Context(),
		suiteProvider,
		digestOf(second),
		suiteStart(),
		suiteStart().Add(time.Hour),
	)
	if err != nil {
		t.Fatalf("UseAssertion() = %v, want nil", err)
	}

	later := suiteStart().Add(midpointOffset)

	err = s.UseAssertion(t.Context(), suiteProvider, digestOf(second), later, later.Add(time.Hour))
	if !errors.Is(err, session.ErrReplay) {
		t.Fatalf("replay with a later until = %v, want ErrReplay", err)
	}

	// The first record ended at suiteStart() plus 1 hour. A moved until would
	// still refuse here.
	end := suiteStart().Add(time.Hour + time.Second)
	if err := s.UseAssertion(t.Context(), suiteProvider, digestOf(second), end, end.Add(time.Hour)); err != nil {
		t.Fatalf("UseAssertion() after the first until = %v, want nil", err)
	}
}

// caseTheLongestAssertionWorksOnce is the case TheLongestAssertionWorksOnce: an
// assertion of 1 hour, from a clock that is 2 minutes ahead, passes, and a second use
// in the last second of the skew does not. The time is between two milliseconds,
// because a store can keep milliseconds only.
func caseTheLongestAssertionWorksOnce(t *testing.T, h Harness) {
	t.Helper()

	now := suiteStart().Add(fractionalOffset)
	end := now.Add(time.Hour + skewInterval)

	a, err := samlreplay.New(h.Open(t), func() time.Time { return now })
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	err = a.Use(t.Context(), suiteProvider, "_longest", end.Add(time.Second))
	if !errors.Is(err, session.ErrMethodInput) {
		t.Fatalf("Use() of an end one second later = %v, want ErrMethodInput", err)
	}

	if err := a.Use(t.Context(), suiteProvider, "_longest", end); err != nil {
		t.Fatalf("Use() of the longest assertion = %v, want nil", err)
	}

	for _, before := range []time.Duration{time.Second, time.Nanosecond} {
		now = end.Add(skewInterval - before)

		if err := a.Use(t.Context(), suiteProvider, "_longest", end); !errors.Is(err, session.ErrReplay) {
			t.Fatalf("Use() %s before the end of the skew = %v, want ErrReplay", before, err)
		}
	}
}

// caseADifferentDigestOrProviderIsIndependent is the case
// ADifferentDigestOrProviderIsIndependent.
func caseADifferentDigestOrProviderIsIndependent(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t)
	until := suiteStart().Add(samlreplay.MaxLife)

	for _, c := range []struct {
		provider string
		digest   samlreplay.Digest
	}{{suiteProvider, digestOf(second)}, {suiteProvider, digestOf(third)}, {"other", digestOf(second)}} {
		if err := s.UseAssertion(t.Context(), c.provider, c.digest, suiteStart(), until); err != nil {
			t.Fatalf("UseAssertion(%q) = %v, want nil", c.provider, err)
		}
	}

	err := s.UseAssertion(
		t.Context(),
		"other",
		digestOf(second),
		suiteStart(),
		until,
	)
	if !errors.Is(err, session.ErrReplay) {
		t.Fatalf("second UseAssertion(other) = %v, want ErrReplay", err)
	}
}

// caseARecordEndsAtItsUntil is the case ARecordEndsAtItsUntil: at the until
// itself, the record is ended.
func caseARecordEndsAtItsUntil(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t)
	until := suiteStart().Add(time.Hour)

	if err := s.UseAssertion(t.Context(), suiteProvider, digestOf(second), suiteStart(), until); err != nil {
		t.Fatalf("UseAssertion() = %v, want nil", err)
	}

	err := s.UseAssertion(
		t.Context(),
		suiteProvider,
		digestOf(second),
		until.Add(-time.Millisecond),
		until.Add(time.Hour),
	)
	if !errors.Is(err, session.ErrReplay) {
		t.Fatalf("UseAssertion() before the until = %v, want ErrReplay", err)
	}

	err = s.UseAssertion(t.Context(), suiteProvider, digestOf(second), until, until.Add(time.Hour))
	if err != nil {
		t.Fatalf("UseAssertion() at the until = %v, want nil", err)
	}
}

// caseAnotherHandleSeesTheRecord is the case AnotherHandleSeesTheRecord: the
// replay across two servers.
func caseAnotherHandleSeesTheRecord(t *testing.T, h Harness) {
	t.Helper()

	until := suiteStart().Add(samlreplay.MaxLife)

	if err := h.Open(t).UseAssertion(t.Context(), suiteProvider, digestOf(second), suiteStart(), until); err != nil {
		t.Fatalf("UseAssertion() on the first handle = %v, want nil", err)
	}

	err := h.Open(t).UseAssertion(t.Context(), suiteProvider, digestOf(second), suiteStart(), until)
	if !errors.Is(err, session.ErrReplay) {
		t.Fatalf("UseAssertion() on the second handle = %v, want ErrReplay", err)
	}
}

// caseAReopenedStoreKeepsTheRecord is the case AReopenedStoreKeepsTheRecord:
// the replay after a restart.
func caseAReopenedStoreKeepsTheRecord(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t)
	until := suiteStart().Add(samlreplay.MaxLife)

	if err := s.UseAssertion(t.Context(), suiteProvider, digestOf(second), suiteStart(), until); err != nil {
		t.Fatalf("UseAssertion() = %v, want nil", err)
	}

	reopened := h.Reopen(t, s)

	err := reopened.UseAssertion(t.Context(), suiteProvider, digestOf(second), suiteStart(), until)
	if !errors.Is(err, session.ErrReplay) {
		t.Fatalf("UseAssertion() after a reopen = %v, want ErrReplay", err)
	}
}

// caseConcurrentUsesOfOneAssertionPassOnce is the case
// ConcurrentUsesOfOneAssertionPassOnce: 16 callers over two handles.
func caseConcurrentUsesOfOneAssertionPassOnce(t *testing.T, h Harness) {
	t.Helper()

	race(t, []samlreplay.Store{h.Open(t), h.Open(t)}, suiteStart(), suiteStart().Add(samlreplay.MaxLife))
}

// caseConcurrentUsesAfterAnExpiryPassOnce is the case
// ConcurrentUsesAfterAnExpiryPassOnce: the replace of an ended record is
// atomic too.
func caseConcurrentUsesAfterAnExpiryPassOnce(t *testing.T, h Harness) {
	t.Helper()

	stores := []samlreplay.Store{h.Open(t), h.Open(t)}

	err := stores[0].UseAssertion(
		t.Context(),
		suiteProvider,
		digestOf(second),
		suiteStart(),
		suiteStart().Add(time.Minute),
	)
	if err != nil {
		t.Fatalf("UseAssertion() = %v, want nil", err)
	}

	at := suiteStart().Add(skewInterval)

	race(t, stores, at, at.Add(samlreplay.MaxLife))
}

// race calls UseAssertion for one assertion from 16 goroutines and requires that
// exactly one returns nil and the others ErrReplay.
func race(t *testing.T, stores []samlreplay.Store, at, until time.Time) {
	t.Helper()

	const n = 16

	var (
		wg      sync.WaitGroup
		passed  atomic.Int64
		replays atomic.Int64
	)

	for i := range n {
		wg.Go(func() {
			switch err := stores[i%len(stores)].UseAssertion(t.Context(), suiteProvider, digestOf(second), at,
				until); {
			case err == nil:
				passed.Add(1)
			case errors.Is(err, session.ErrReplay):
				replays.Add(1)
			default:
				t.Errorf("UseAssertion() = %v", err)
			}
		})
	}

	wg.Wait()

	if passed.Load() != 1 || replays.Load() != n-1 {
		t.Fatalf("passed %d and replays %d, want 1 and %d", passed.Load(), replays.Load(), n-1)
	}
}

// casePruneDeletesTheEndedRecordsOnly is the case PruneDeletesTheEndedRecordsOnly.
func casePruneDeletesTheEndedRecordsOnly(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t)

	for i, until := range []time.Duration{time.Minute, skewInterval, time.Hour} {
		err := s.UseAssertion(
			t.Context(),
			suiteProvider,
			digestOf(i),
			suiteStart(),
			suiteStart().Add(until),
		)
		if err != nil {
			t.Fatalf("UseAssertion(%d) = %v, want nil", i, err)
		}
	}

	// A prune at the end of the second record deletes nothing: the clock of this
	// server can be ahead of the one that still accepts the assertion.
	n, err := s.PruneAssertions(t.Context(), suiteStart().Add(skewInterval))
	if err != nil || n != 0 {
		t.Fatalf("PruneAssertions() before the delay = %d, %v, want 0 and nil", n, err)
	}

	early := suiteStart().Add(skewInterval - time.Second)

	err = s.UseAssertion(t.Context(), suiteProvider, digestOf(second), early, suiteStart().Add(skewInterval))
	if !errors.Is(err, session.ErrReplay) {
		t.Fatalf("UseAssertion() at a slower server after the prune = %v, want ErrReplay", err)
	}

	// The delay after minute 2, the records of minutes 1 and 2 are old enough.
	n, err = s.PruneAssertions(t.Context(), suiteStart().Add(skewInterval+samlreplay.PruneDelay))
	if err != nil {
		t.Fatalf("PruneAssertions() = %v", err)
	}

	if n != endedCount {
		t.Fatalf("PruneAssertions() deleted %d records, want %d", n, endedCount)
	}

	err = s.UseAssertion(t.Context(), suiteProvider, digestOf(third), suiteStart().Add(skewInterval),
		suiteStart().Add(time.Hour))
	if !errors.Is(err, session.ErrReplay) {
		t.Fatalf("UseAssertion() of the record that did not end = %v, want ErrReplay", err)
	}

	err = s.UseAssertion(
		t.Context(),
		suiteProvider,
		digestOf(first),
		suiteStart().Add(skewInterval),
		suiteStart().Add(time.Hour),
	)
	if err != nil {
		t.Fatalf("UseAssertion() of a pruned record = %v, want nil", err)
	}
}

// caseHostileInputIsErrMethodInput is the case HostileInputIsErrMethodInput:
// the store checks its input at its own boundary, as if the layers above it
// had failed.
func caseHostileInputIsErrMethodInput(t *testing.T, h Harness) {
	t.Helper()

	s := h.Open(t)
	until := suiteStart().Add(time.Hour)

	for _, c := range []struct {
		until    time.Time
		provider string
		name     string
		digest   samlreplay.Digest
	}{
		{name: "empty provider", provider: "", digest: digestOf(second), until: until},
		{name: "long provider", provider: strings.Repeat("p", longProvider), digest: digestOf(second), until: until},
		{name: "provider with a space", provider: "corp idp", digest: digestOf(second), until: until},
		{name: "provider that is not UTF-8", provider: "corp\xff", digest: digestOf(second), until: until},
		{name: "zero digest", provider: suiteProvider, digest: samlreplay.Digest{}, until: until},
		{name: "zero until", provider: suiteProvider, digest: digestOf(second), until: time.Time{}},
		{name: "control character", provider: "corp\x00", digest: digestOf(second), until: until},
		{
			name: "until in the millisecond of now", provider: suiteProvider, digest: digestOf(second),
			until: suiteStart().Add(time.Millisecond - time.Nanosecond),
		},
		{
			name: "until one step past the limit", provider: suiteProvider, digest: digestOf(second),
			until: suiteStart().Add(samlreplay.MaxLife + 2*samlreplay.ClockSkew + time.Millisecond + time.Nanosecond),
		},
		{name: "until at now", provider: suiteProvider, digest: digestOf(second), until: suiteStart()},
		{name: "until before now", provider: suiteProvider, digest: digestOf(second), until: suiteStart().Add(-time.Hour)},
		{
			name: "until past the limit", provider: suiteProvider, digest: digestOf(second),
			until: suiteStart().Add(samlreplay.MaxLife + 2*samlreplay.ClockSkew + skewInterval),
		},
	} {
		err := s.UseAssertion(t.Context(), c.provider, c.digest, suiteStart(), c.until)
		if !errors.Is(err, session.ErrMethodInput) {
			t.Errorf("UseAssertion(%s) = %v, want ErrMethodInput", c.name, err)
		}
	}

	// A refused hostile call wrote nothing, so the assertion is still unused.
	if err := s.UseAssertion(t.Context(), suiteProvider, digestOf(second), suiteStart(), until); err != nil {
		t.Fatalf("UseAssertion() after the refusals = %v, want nil", err)
	}
}
