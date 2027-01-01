package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errFinishGap is the error of an end write that could not reach the database.
var errFinishGap = fmt.Errorf("commit: %w", namespace.ErrUnreachable)

// gapRegistry answers each end write with errFinishGap.
type gapRegistry struct {
	Registry
}

func (gapRegistry) GetBackup(context.Context, ID) (Record, error) {
	return Record{}, errFinishGap
}

func (gapRegistry) FinishBackup(
	context.Context, durable.StepFence, ID, End,
) (Record, error) {
	return Record{}, errFinishGap
}

// TestBackupEndWritesInAGapAreNotPermanent proves that an end write that could
// not reach the database is no permanent error: the row still runs, so the
// operation must run again.
func TestBackupEndWritesInAGapAreNotPermanent(t *testing.T) {
	t.Parallel()

	s := &Service{
		jobs: nil, exporter: nil, kinds: nil, registry: gapRegistry{Registry: nil}, source: nil, opener: nil,
		target: nil, targetName: "", now: time.Now, version: "", maxSQL: 0, maxUnverified: 0, runner: nil,
		operations: nil, lease: 0, logger: nil, onFailure: nil,
	}
	fence := durable.StepFence{Operation: "op", Token: 1, Step: "finish"}
	permanent := durable.Permanent(errFinishGap)

	for name, err := range map[string]error{
		"commit":      s.commitFinishAttempt(t.Context(), fence, stepID, attemptPrefix{id: stepID, attempt: "1"}),
		"mark failed": s.failRow(t.Context(), fence, stepID, ErrCorrupt),
	} {
		if !errors.Is(err, namespace.ErrUnreachable) || fmt.Sprintf("%T", err) == fmt.Sprintf("%T", permanent) {
			t.Errorf("%s in a gap = %T %v, want the gap and no permanent error", name, err, err)
		}
	}
}

// gapEvents answers each read of the audit events with errFinishGap.
type gapEvents struct {
	RestoreLive
}

func (gapEvents) RestoreEvents(context.Context, RestoreID) ([]string, error) {
	return nil, errFinishGap
}

// TestFailedRestoreKeepsItsAuditInAGap proves that a restore that fails after
// its swap does not end without its audit entries because the database cannot
// be reached.
func TestFailedRestoreKeepsItsAuditInAGap(t *testing.T) {
	t.Parallel()

	s := cancelLogService(&cancelLogRecorder{mu: sync.Mutex{}, records: nil})
	s.live = gapEvents{RestoreLive: nil}

	id, backupID := MintRestoreIDs()

	area, err := NewStagingArea(id, 1)
	if err != nil {
		t.Fatalf("staging area: %v", err)
	}

	stage, err := json.Marshal(map[string]any{"area": area.String()})
	if err != nil {
		t.Fatalf("encode the stage result: %v", err)
	}

	op := stepOperation("restore-op")
	op.Steps = []durable.StepRecord{
		{Name: RestoreStepStage, Result: stage, DoneAt: time.Time{}},
		{Name: RestoreStepSwap, Result: nil, DoneAt: time.Time{}},
	}

	end := RestoreEnd{
		ID: id, State: RestoreFailed, Error: "", EndedAt: time.Time{}, DevReport: nil, LeaveMaintenance: false,
		Audit: nil, LiveUnchanged: false,
	}
	in := restoreInput{
		ID: id, BackupID: backupID, PreBackupID: "", CheckOnly: false, Force: false, RequestedBy: "",
		KeepAccessTables: false,
	}
	sc := durable.StepContext{
		Operation: op, Fence: durable.StepFence{Operation: op.ID, Token: 1, Step: RestoreStepAfterApply},
	}

	// gapEvents has no FinishRestore: an end without the entries panics here.
	event := failureAudit{reason: endReason{text: "", denied: false}, swap: swapDone}
	err = s.writeFailedEnd(t.Context(), sc, in, end, event)
	if !errors.Is(err, namespace.ErrUnreachable) {
		t.Fatalf("end of a failed restore in a gap = %v, want the gap", err)
	}
}
