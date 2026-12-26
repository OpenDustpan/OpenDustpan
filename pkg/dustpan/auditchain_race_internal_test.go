package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/audit/audittest"
)

// racingChainStore is a chain store with another instance: before each of
// the first len(others) swaps, the other instance stores its own record.
type racingChainStore struct {
	audit.ChainStore

	others []audit.ChainRecord
	always bool
	swaps  int
}

func (s *racingChainStore) SwapChainRecord(ctx context.Context, old, next audit.ChainRecord) error {
	s.swaps++

	if s.always {
		return audit.ErrChainRecordChanged
	}

	if len(s.others) > 0 {
		other := s.others[0]
		s.others = s.others[1:]

		if err := audittest.StoreRecord(ctx, s.ChainStore, other); err != nil {
			return err
		}
	}

	return s.ChainStore.SwapChainRecord(ctx, old, next)
}

// raceRecord returns a chain record that no person waits for.
func raceRecord(state audit.ChainState, by string) audit.ChainRecord {
	return audit.ChainRecord{
		ChangedAt: time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC), ChangedBy: by, State: state,
		Pending: false, EnteredMaintenance: false, MigratingAt: time.Time{}, LogReplaced: false,
	}
}

// newRacingChain returns the chain of an instance with setting whose store
// holds stored, and other as the writes of another instance.
func newRacingChain(
	t *testing.T, setting audit.ChainSetting, stored audit.ChainRecord, others ...audit.ChainRecord,
) (*auditChain, *racingChainStore) {
	t.Helper()

	chain := newTestAuditChain(t, setting)
	if err := audittest.StoreRecord(t.Context(), chain.store, stored); err != nil {
		t.Fatalf("store chain record: %v", err)
	}

	racing := &racingChainStore{ChainStore: chain.store, others: others, always: false, swaps: 0}
	chain.store = racing

	return chain, racing
}

// checkRecord fails the test unless the store of chain holds want.
func checkRecord(t *testing.T, chain *auditChain, want audit.ChainRecord) {
	t.Helper()

	got, err := chain.store.ChainRecord(t.Context())
	if err != nil {
		t.Fatalf("read chain record: %v", err)
	}

	if got != want {
		t.Fatalf("chain record = %+v, want %+v", got, want)
	}
}

// TestStartKeepsTheMigrationOfAnotherInstance starts an instance with the
// chain off. After it reads that the chain is on, another instance ends the
// approved migration to off. The start must not write the old state back.
func TestStartKeepsTheMigrationOfAnotherInstance(t *testing.T) {
	t.Parallel()

	done := raceRecord(audit.ChainStateOff, "alice")
	done.ChangedAt = done.ChangedAt.Add(time.Hour)

	chain, racing := newRacingChain(t, audit.ChainOff, raceRecord(audit.ChainStateOn, ""), done)

	if err := chain.startUp(t.Context()); err != nil {
		t.Fatalf("start: %v", err)
	}

	if racing.swaps == 0 {
		t.Fatal("the start tried no write, so the test proves no race")
	}

	checkRecord(t, chain, done)
}

// TestStartComparesALogThatWasReplacedDuringTheStart starts an instance with the chain on
// while a change waits. Before it clears the wait, a restore replaces the
// log. The start must compare the restored log, not clear the note.
func TestStartComparesALogThatWasReplacedDuringTheStart(t *testing.T) {
	t.Parallel()

	waiting := raceRecord(audit.ChainStateOn, "")
	waiting.Pending = true

	replaced := waiting
	replaced.LogReplaced = true

	chain, racing := newRacingChain(t, audit.ChainOn, waiting, replaced)

	if err := chain.startUp(t.Context()); err != nil {
		t.Fatalf("start: %v", err)
	}

	// The refused swap, the swap of the comparison and the swap that cancels
	// the wait.
	if racing.swaps != 3 {
		t.Fatalf("swaps of the start = %d, want 3: the comparison of the restored log is one of them", racing.swaps)
	}

	checkRecord(t, chain, raceRecord(audit.ChainStateOn, ""))
}

// TestMaintenanceNoteKeepsTheWaitOfAnotherInstance notes that the chain
// entered maintenance mode while another instance sets a wait. Both must
// stay in the record.
func TestMaintenanceNoteKeepsTheWaitOfAnotherInstance(t *testing.T) {
	t.Parallel()

	waiting := raceRecord(audit.ChainStateOn, "")
	waiting.Pending = true

	chain, _ := newRacingChain(t, audit.ChainOff, raceRecord(audit.ChainStateOn, ""), waiting)

	if err := chain.markEnteredMaintenance(t.Context()); err != nil {
		t.Fatalf("note maintenance mode: %v", err)
	}

	want := waiting
	want.EnteredMaintenance = true
	checkRecord(t, chain, want)
}

// TestRestoreStepComparesTheRecordOfAnotherInstance runs the step after a
// restore while another instance compares the same log first.
func TestRestoreStepComparesTheRecordOfAnotherInstance(t *testing.T) {
	t.Parallel()

	replaced := raceRecord(audit.ChainStateOn, "")
	replaced.LogReplaced = true

	compared := raceRecord(audit.ChainStateOn, "")
	compared.Pending = true

	chain, racing := newRacingChain(t, audit.ChainOn, replaced, compared)

	if err := chain.afterRestore(t.Context()); err != nil {
		t.Fatalf("after restore: %v", err)
	}

	if racing.swaps != 1 {
		t.Fatalf("swaps = %d, want 1: the other instance already compared the log", racing.swaps)
	}

	checkRecord(t, chain, compared)
}

// TestStartFailsClosedWhenEachWriteLoses proves that the start ends with an
// error, and never serves with a state that it did not store.
func TestStartFailsClosedWhenEachWriteLoses(t *testing.T) {
	t.Parallel()

	chain, racing := newRacingChain(t, audit.ChainOff, raceRecord(audit.ChainStateOn, ""))
	racing.always = true

	if err := chain.startUp(t.Context()); !errors.Is(err, audit.ErrChainRecordChanged) {
		t.Fatalf("start: err = %v, want ErrChainRecordChanged", err)
	}

	if racing.swaps != decideAttempts {
		t.Fatalf("swaps = %d, want %d", racing.swaps, decideAttempts)
	}

	checkRecord(t, chain, raceRecord(audit.ChainStateOn, ""))
}

// TestClearedNoteKeepsTheWaitOfAnotherInstance clears the maintenance note
// after this instance left maintenance mode. Before the write, another
// instance sets a wait and enters maintenance mode for it. The wait and its
// note must stay, or no instance leaves maintenance mode later.
func TestClearedNoteKeepsTheWaitOfAnotherInstance(t *testing.T) {
	t.Parallel()

	noted := raceRecord(audit.ChainStateOn, "")
	noted.EnteredMaintenance = true

	waiting := noted
	waiting.Pending = true

	chain, racing := newRacingChain(t, audit.ChainOn, noted, waiting)

	got, err := chain.clearMaintenanceNote(t.Context())
	if err != nil {
		t.Fatalf("clear the maintenance note: %v", err)
	}

	if racing.swaps == 0 {
		t.Fatal("the clear tried no write, so the test proves no race")
	}

	if got != waiting {
		t.Fatalf("returned record = %+v, want the wait of the other instance %+v", got, waiting)
	}

	checkRecord(t, chain, waiting)
}
