//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package job_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

var (
	errGateInjected = errors.New("injected gate failure")
	errGateReserve  = errors.New("injected chunk reserve")
	errGateOverlap  = errors.New("injected overlap")
	errAuditDown    = errors.New("the audit log does not answer")
)

// recordingGate is an ApplyClaimGate that counts its calls and returns err.
type recordingGate struct {
	err error

	mu    sync.Mutex
	calls int
}

func (g *recordingGate) ApplyClaimHeld(context.Context, job.PhaseClaim) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.calls++

	return g.err
}

func (g *recordingGate) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.calls
}

// gateWrites is a record store that counts each write that the apply gate
// guards. The embedded interface is nil: any other store call panics.
type gateWrites struct {
	job.RecordStore

	mu     sync.Mutex
	writes int
}

func (s *gateWrites) BeginStep(context.Context, job.PhaseClaim, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.writes++

	return nil
}

func (s *gateWrites) BeginCommit(context.Context, job.PhaseClaim, job.DeliveryIntent) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.writes++

	return nil
}

func (s *gateWrites) ReserveLogChunk(
	context.Context, job.PhaseClaim, string, job.ChunkReserve, *job.NewLog,
) (job.ChunkPlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.writes++

	return job.ChunkPlan{}, errGateReserve
}

func (s *gateWrites) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.writes
}

// gateJobs is a job store that holds one job. The embedded interface is nil:
// any call but Get panics, so a write of the claimer fails the test.
type gateJobs struct {
	job.Store

	job job.Job
}

func (s *gateJobs) Get(context.Context, job.ID) (job.Job, error) { return s.job, nil }

// gateRefusals drops every refusal of the artifact blobs.
type gateRefusals struct{}

func (gateRefusals) RecordOutOfScope(context.Context, namespace.ID, string, scopeaudit.Where) error {
	return nil
}

// gateBlobs and the other holders below are blob store, item sealer and
// namespace reader values that the denied writes never reach.
type gateBlobs struct{ blob.Store }

type gateSealer struct{ secret.ItemSealer }

type gateNamespaces struct{ job.NamespaceReader }

// gateRig is a recorder and a claimer over one job, behind one gate.
type gateRig struct {
	recorder *job.DurableRecorder
	claimer  *job.DurableClaimer
	jobs     *gateJobs
	gate     *recordingGate
	store    *gateWrites
	claim    job.PhaseClaim
}

// newGateRig returns a rig with a job of tool whose only phase has kind, and a
// gate that returns gateErr.
func newGateRig(t *testing.T, tool string, kind job.PhaseKind, gateErr error) *gateRig {
	t.Helper()

	return newAuditedGateRig(t, tool, kind, gateErr, nil)
}

// newAuditedGateRig is newGateRig with the auditor of the denied applies. A nil
// auditor gives a rig with an auditor that keeps its entries to itself.
func newAuditedGateRig(
	t *testing.T, tool string, kind job.PhaseKind, gateErr error, auditor job.DenialAuditor,
) *gateRig {
	t.Helper()

	if auditor == nil {
		auditor = &denialLog{err: nil, mu: sync.Mutex{}, entries: nil}
	}

	spec := gateJob{tool: tool, kind: kind, gateErr: gateErr}

	return newLoggedGateRig(t, spec, auditor, slog.New(slog.DiscardHandler))
}

// gateJob names the job of a rig: its tool, the kind of its phase, and the
// answer of its gate.
type gateJob struct {
	tool    string
	kind    job.PhaseKind
	gateErr error
}

// newLoggedGateRig is newAuditedGateRig with the logger of the recorder. The
// recorder and the claimer share the auditor.
func newLoggedGateRig(t *testing.T, spec gateJob, auditor job.DenialAuditor, log *slog.Logger) *gateRig {
	t.Helper()

	tool, kind, gateErr := spec.tool, spec.kind, spec.gateErr

	unit, err := identity.UnitObject(tool, "acme", "network")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	var j job.Job

	j.ID = "job-1"
	j.Spec.Unit = unit
	j.Phases = make([]job.Phase, 1)
	j.Phases[0].Kind = kind

	var pc job.PhaseClaim

	pc.Job, pc.Fence.Namespace = "job-1", "acme"

	gate := &recordingGate{err: gateErr, mu: sync.Mutex{}, calls: 0}
	jobs := &gateJobs{Store: nil, job: j}
	store := &gateWrites{RecordStore: nil, mu: sync.Mutex{}, writes: 0}

	artifacts, err := job.NewArtifactBlobs(gateBlobs{Store: nil}, gateRefusals{})
	if err != nil {
		t.Fatalf("artifact blobs: %v", err)
	}

	recorder, err := job.NewRecorder(job.RecorderConfig{
		Store: store, Jobs: jobs, Blobs: artifacts, Sealer: gateSealer{ItemSealer: nil},
		Namespaces: gateNamespaces{NamespaceReader: nil},
		Retention:  history.RetentionSettings{Plan: history.MinRetention, JobLog: history.MinRetention},
		ApplyGate:  gate, DenialAudit: auditor, Now: time.Now, Log: log,
	})
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}

	claimer, err := job.NewApplyClaimer(job.ApplyClaimerConfig{
		Jobs: jobs, Operations: nil, Namespaces: gateNamespaces{NamespaceReader: nil}, Gates: jobtest.NoGates{},
		Gate: gate, Denials: auditor,
	})
	if err != nil {
		t.Fatalf("claimer: %v", err)
	}

	return &gateRig{recorder: recorder, claimer: claimer, jobs: jobs, gate: gate, store: store, claim: pc}
}

// write runs the write that op names.
func (g *gateRig) write(t *testing.T, op string) error {
	t.Helper()

	ctx := t.Context()

	switch op {
	case "begin":
		return g.recorder.BeginStep(ctx, g.claim, "apply")
	case "log":
		return g.recorder.AppendLogCapped(ctx, g.claim, job.CappedChunk{
			Step: "apply", Seq: 0, Body: strings.NewReader("x"),
			Caps: job.LogCaps{ChunksPerStep: 1, BytesPerStep: 1, ChunksPerPhase: 1, BytesPerPhase: 1},
		})
	case "end":
		rec := job.StepRecord{
			Name: "apply", Token: 0, ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, Log: nil,
			Earlier:     nil,
			CleanupMode: "",
			RunAs:       nil,
		}

		return g.recorder.EndStepChecked(ctx, g.claim, rec, job.LogExpectation{Chunks: 0, SHA256: ""})
	case "finish":
		return g.claimer.Finish(
			ctx,
			g.claim,
			job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil},
		)
	}

	t.Fatalf("unknown write %q", op)

	return nil
}

// TestApplyPhaseDeniedWithoutAcceptedClaim proves the job-layer guard of the
// apply gate alone: each write of an apply phase (begin step, log chunk, end
// step, finish) returns ErrApplyClaimRequired and writes nothing when the gate
// denies. A Pulumi job that the gate allows, and a plan phase that the gate
// does not see, reach the store.
func TestApplyPhaseDeniedWithoutAcceptedClaim(t *testing.T) {
	t.Parallel()

	const tofu = "opentofu"

	errReq := job.ErrApplyClaimRequired
	denied := fmt.Errorf("%w: no accepted claim", errReq)

	tests := []struct {
		name      string
		tool      string
		kind      job.PhaseKind
		gateErr   error
		op        string
		wantErr   error
		wantGate  int
		wantWrite bool
	}{
		{"begin step of a denied apply", tofu, job.PhaseApply, denied, "begin", errReq, 1, false},
		{"log chunk of a denied apply", tofu, job.PhaseApply, denied, "log", errReq, 1, false},
		{"checked end step of a denied apply", tofu, job.PhaseApply, denied, "end", errReq, 1, false},
		{"finish of a denied apply", tofu, job.PhaseApply, denied, "finish", errReq, 1, false},
		{"begin step of a Pulumi apply that the gate allows", "pulumi", job.PhaseApply, nil, "begin", nil, 1, true},
		{"begin step of a plan phase", tofu, job.PhasePlan, denied, "begin", nil, 0, true},
		{"log chunk of a plan phase", tofu, job.PhasePlan, denied, "log", errGateReserve, 0, true},
		{"a gate that fails", tofu, job.PhaseApply, errGateInjected, "begin", errGateInjected, 1, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rig := newGateRig(t, tt.tool, tt.kind, tt.gateErr)

			got := rig.write(t, tt.op)
			if !errors.Is(got, tt.wantErr) && (tt.wantErr != nil || got != nil) {
				t.Fatalf("%s = %v, want %v", tt.op, got, tt.wantErr)
			}

			if rig.gate.count() != tt.wantGate {
				t.Fatalf("gate calls = %d, want %d", rig.gate.count(), tt.wantGate)
			}

			if writes := rig.store.count(); (writes > 0) != tt.wantWrite {
				t.Fatalf("store writes = %d, want a write: %v", writes, tt.wantWrite)
			}
		})
	}

	runOutOfRangePhases(t, tofu, denied)
}

// runOutOfRangePhases runs the hostile phases: the job has one phase (index
// 0). A phase below zero or above the last phase names no kind, so the write
// returns ErrNotFound with no store write: the gate never runs with an empty
// kind.
func runOutOfRangePhases(t *testing.T, tool string, denied error) {
	t.Helper()

	for _, phase := range []int{-1, 1, 1 << 20} {
		for _, op := range []string{"log", "finish"} {
			t.Run(fmt.Sprintf("%s with out-of-range phase %d", op, phase), func(t *testing.T) {
				t.Parallel()

				rig := newGateRig(t, tool, job.PhaseApply, denied)
				rig.claim.Phase = phase

				got := rig.write(t, op)
				if !errors.Is(got, job.ErrNotFound) {
					t.Fatalf("%s = %v, want %v", op, got, job.ErrNotFound)
				}

				if writes := rig.store.count(); writes != 0 {
					t.Fatalf("store writes = %d, want 0", writes)
				}
			})
		}
	}
}

// TestClaimerWithoutApplyGateDeniesApplyFinish proves that a claimer built
// without WithApplyClaimGate fails closed: the finish of an apply phase returns
// ErrApplyClaimRequired. The job store panics on each write, so a write fails
// the test.
func TestClaimerWithoutApplyGateDeniesApplyFinish(t *testing.T) {
	t.Parallel()

	rig := newGateRig(t, "opentofu", job.PhaseApply, nil)

	claimer := job.NewClaimer(rig.jobs, nil, gateNamespaces{NamespaceReader: nil}, jobtest.NoGates{})

	err := claimer.Finish(
		t.Context(),
		rig.claim,
		job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil},
	)
	if !errors.Is(err, job.ErrApplyClaimRequired) {
		t.Fatalf("Finish = %v, want %v", err, job.ErrApplyClaimRequired)
	}
}

// denialLog is a job.DenialAuditor that checks each entry as the audit log does
// and keeps it, or returns err.
type denialLog struct {
	err error

	mu      sync.Mutex
	entries []audit.Entry
}

func (d *denialLog) Append(_ context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.err != nil {
		return audit.Entry{}, d.err
	}

	if err := e.Validate(); err != nil {
		return audit.Entry{}, err
	}

	if e.Namespace != fence.Namespace {
		return audit.Entry{}, audit.ErrInvalidEntry
	}

	d.entries = append(d.entries, e)

	return e, nil
}

func (d *denialLog) list() []audit.Entry {
	d.mu.Lock()
	defer d.mu.Unlock()

	return append([]audit.Entry(nil), d.entries...)
}

// wantDenialEntry fails the test unless entries is one entry of the apply
// denial with the outcome denied and the named fields.
func wantDenialEntry(t *testing.T, entries []audit.Entry, code, state, blocker string) {
	t.Helper()

	if len(entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(entries))
	}

	e := entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != history.ServerSubject || e.JobID != "job-1" ||
		e.Action != string(job.ActionRunnerClaim) {
		t.Fatalf("entry = %+v, want outcome denied by the server for job-1", e)
	}

	got := map[string]string{}

	for _, c := range e.Changes {
		got[c.Key] = c.New
	}

	if got["code"] != code || got["claimState"] != state || got["blockerId"] != blocker || got["phase"] != "0" {
		t.Fatalf("entry changes = %v, want code %s, state %s, blocker %s, phase 0", got, code, state, blocker)
	}
}

// TestApplyDenialAuditedAtJobLayer proves that each denial of the job layer
// (begin step, log chunk, end step and finish of an apply phase) writes one
// audit entry with the outcome denied, the job ID, the phase and the claim
// state or the blocking claim. A gate that fails for another reason denies the
// write too, with the code claim-check-failed. A plan phase writes no entry.
func TestApplyDenialAuditedAtJobLayer(t *testing.T) {
	t.Parallel()

	const tofu = "opentofu"

	refused := &job.ApplyDenialError{
		Code: job.ApplyDenialOverlap, ClaimState: "refused", Blocker: "clm-9", Err: errGateOverlap,
	}
	missing := &job.ApplyDenialError{Code: job.ApplyDenialRequired, ClaimState: "none", Blocker: "", Err: nil}
	plain := fmt.Errorf("%w: no accepted claim", job.ErrApplyClaimRequired)

	for _, op := range []string{"begin", "log", "end", "finish"} {
		for _, tc := range []struct {
			name, code, state, blocker string
			gateErr                    error
		}{
			{"refused claim", job.ApplyDenialOverlap, "refused", "clm-9", refused},
			{"no claim", job.ApplyDenialRequired, "none", "none", missing},
			{"a denial with no detail", job.ApplyDenialRequired, "none", "none", plain},
			{"a gate that fails", job.ApplyDenialCheckFailed, "unknown", "none", errGateInjected},
		} {
			t.Run(op+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				log := &denialLog{err: nil, mu: sync.Mutex{}, entries: nil}
				rig := newAuditedGateRig(t, tofu, job.PhaseApply, tc.gateErr, log)

				if err := rig.write(t, op); !errors.Is(err, tc.gateErr) {
					t.Fatalf("%s = %v, want %v", op, err, tc.gateErr)
				}

				if writes := rig.store.count(); writes != 0 {
					t.Fatalf("store writes = %d, want 0", writes)
				}

				wantDenialEntry(t, log.list(), tc.code, tc.state, tc.blocker)
			})
		}
	}

	t.Run("a plan phase", func(t *testing.T) {
		t.Parallel()

		log := &denialLog{err: nil, mu: sync.Mutex{}, entries: nil}
		rig := newAuditedGateRig(t, tofu, job.PhasePlan, plain, log)

		t.Logf("begin = %v", rig.write(t, "begin"))

		if got := log.list(); len(got) != 0 {
			t.Fatalf("audit entries = %d, want none", len(got))
		}
	})
}

// TestDenialAuditFailureStillDenies proves that an audit write that fails does
// not turn the denial into an allow: each write of an apply phase still returns
// ErrApplyClaimRequired and the store gets no write.
func TestDenialAuditFailureStillDenies(t *testing.T) {
	t.Parallel()

	for _, op := range []string{"begin", "log", "end", "finish"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()

			log := &denialLog{err: errAuditDown, mu: sync.Mutex{}, entries: nil}
			rig := newAuditedGateRig(t, "opentofu", job.PhaseApply, job.ErrApplyClaimRequired, log)

			if err := rig.write(t, op); !errors.Is(err, job.ErrApplyClaimRequired) {
				t.Fatalf("%s = %v, want ErrApplyClaimRequired", op, err)
			}

			if writes := rig.store.count(); writes != 0 {
				t.Fatalf("store writes = %d, want 0", writes)
			}
		})
	}
}
