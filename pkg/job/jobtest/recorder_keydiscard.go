package jobtest

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// keyDiscardCases returns the cases of the item key blob after a reserve that the
// store refused, and after one whose commit is unknown.
func keyDiscardCases() []recorderCase {
	return []recorderCase{
		{"key discard: chunk 0 above the byte cap leaves no key blob", testCappedChunkNoKeyBlob},
		{"key discard: a refused log reserve leaves no key blob", testRefusedLogNoKeyBlob},
		{"key discard: a refused plan reserve leaves no key blob", testRefusedPlanNoKeyBlob},
		{"key discard: an unknown answer of a log reserve keeps the key blob", testUnknownLogReserve},
		{"key discard: a commit that the recorder did not see keeps the key blob", testUnseenCommitKeyBlob},
	}
}

// trackedPuts keeps the key of each write to a blob store.
type trackedPuts struct {
	blob.Store

	keys []blob.Key
}

func (p *trackedPuts) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	p.keys = append(p.keys, key)

	return p.Store.Put(ctx, key, r)
}

// left returns the number of the written blobs that are still in the store.
func (p *trackedPuts) left(t *testing.T) int {
	t.Helper()

	n := 0

	for _, key := range p.keys {
		if (&firstPut{Store: p.Store, key: key}).exists(t) {
			n++
		}
	}

	return n
}

// wantBlobs fails t unless the store got puts writes and holds left of them.
func (p *trackedPuts) wantBlobs(t *testing.T, puts, left int) {
	t.Helper()

	if got := p.left(t); len(p.keys) != puts || got != left {
		t.Errorf("key blobs = %d written and %d left, want %d and %d", len(p.keys), got, puts, left)
	}
}

// hookedRecords runs before in front of each reserve, and gives answer, when set, in
// place of the answer of the store.
type hookedRecords struct {
	job.RecordStore

	before func()
	answer error
}

func (s *hookedRecords) ReservePlan(ctx context.Context, c job.PhaseClaim, np *job.NewPlan) (job.PlanRef, error) {
	s.before()

	ref, err := s.RecordStore.ReservePlan(ctx, c, np)
	if s.answer != nil {
		return job.PlanRef{}, errors.Join(s.answer, err)
	}

	return ref, err
}

func (s *hookedRecords) ReserveLogChunk(
	ctx context.Context, c job.PhaseClaim, step string, r job.ChunkReserve, nl *job.NewLog,
) (job.ChunkPlan, error) {
	s.before()

	plan, err := s.RecordStore.ReserveLogChunk(ctx, c, step, r, nl)
	if s.answer != nil {
		return job.ChunkPlan{}, errors.Join(s.answer, err)
	}

	return plan, err
}

// testCappedChunkNoKeyBlob sends chunk 0 five times with a content that is larger
// than the byte cap of the step. Each call writes a key blob, and the refusal of the
// store proves that no record names it.
func testCappedChunkNoKeyBlob(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := logCaseStep(t, h)
	blobs := &trackedPuts{Store: h.Blobs, keys: nil}
	rec := recorderOver(t, h, h.Records, blobs)

	caps := wideCaps()
	caps.BytesPerStep = 4

	const calls = 5

	for range calls {
		err := rec.AppendLogCapped(t.Context(), a.Claim, job.CappedChunk{
			Step: stepPrepare, Seq: 0, Body: strings.NewReader("above"), Caps: caps,
		})
		wantCap(t, "chunk 0 above the step byte cap", err, job.LogCapStepBytes)
	}

	blobs.wantBlobs(t, calls, 0)
}

// bumpBefore returns a record store whose namespace gets a new failover version in
// front of the reserve, so that the store refuses it after the recorder wrote the
// key blob.
func bumpBefore(t *testing.T, h RecorderHarness, fence namespace.Fence) *hookedRecords {
	t.Helper()

	return &hookedRecords{RecordStore: h.Records, answer: nil, before: func() {
		if _, err := h.Domain.BumpFence(t.Context(), fence); err != nil {
			t.Fatalf("BumpFence = %v", err)
		}
	}}
}

func testRefusedLogNoKeyBlob(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := logCaseStep(t, h)
	blobs := &trackedPuts{Store: h.Blobs, keys: nil}

	err := recorderOver(t, h, bumpBefore(t, h, a.Claim.Fence), blobs).AppendLog(
		t.Context(), a.Claim, stepPrepare, 0, strings.NewReader("line\n"),
	)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("AppendLog with a fence that ends before the reserve = %v, want ErrFenced", err)
	}

	blobs.wantBlobs(t, 1, 0)
}

func testRefusedPlanNoKeyBlob(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := openPlan(t, h, setUp(t, h.Harness), "")
	blobs := &trackedPuts{Store: h.Blobs, keys: nil}

	_, err := recorderOver(t, h, bumpBefore(t, h, a.Claim.Fence), blobs).BeginPlan(t.Context(), a.Claim)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("BeginPlan with a fence that ends before the reserve = %v, want ErrFenced", err)
	}

	blobs.wantBlobs(t, 1, 0)
}

// testUnknownLogReserve loses the answer of the reserve of chunk 0, before and after
// its commit. The recorder cannot know that no record names the key blob, so the
// blob stays.
func testUnknownLogReserve(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := logCaseStep(t, h)
	blobs := &trackedPuts{Store: h.Blobs, keys: nil}
	rival := &rivalRecords{RecordStore: h.Records, t: t, unknown: errLostAnswer, calls: 0}
	committed := &hookedRecords{RecordStore: h.Records, answer: errLostAnswer, before: func() {}}

	for i, records := range []job.RecordStore{rival, committed} {
		err := recorderOver(t, h, records, blobs).AppendLog(
			t.Context(), a.Claim, stepPrepare, 0, strings.NewReader("line\n"),
		)
		if !errors.Is(err, errLostAnswer) {
			t.Fatalf("AppendLog with a lost answer = %v, want the lost answer", err)
		}

		blobs.wantBlobs(t, i+1, i+1)
	}
}

// testUnseenCommitKeyBlob gives the recorder the answer of a refusal for a reserve
// that did commit. The record names the key blob, so the blob stays: the content of
// the item could never open again.
func testUnseenCommitKeyBlob(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	records := &hookedRecords{RecordStore: h.Records, answer: job.ErrConflict, before: func() {}}
	planBlobs := &trackedPuts{Store: h.Blobs, keys: nil}

	p := openPlan(t, h, f, "")

	_, err := recorderOver(t, h, records, planBlobs).BeginPlan(t.Context(), p.Claim)
	if !errors.Is(err, job.ErrConflict) {
		t.Fatalf("BeginPlan = %v, want ErrConflict", err)
	}

	planBlobs.wantBlobs(t, 1, 1)

	a := openApply(t, h, f, "unit-0")
	mustBegin(t, h, a, stepPrepare)

	logBlobs := &trackedPuts{Store: h.Blobs, keys: nil}

	err = recorderOver(t, h, records, logBlobs).AppendLog(
		t.Context(), a.Claim, stepPrepare, 0, strings.NewReader("line\n"),
	)
	if !errors.Is(err, job.ErrConflict) {
		t.Fatalf("AppendLog = %v, want ErrConflict", err)
	}

	logBlobs.wantBlobs(t, 1, 1)
}
