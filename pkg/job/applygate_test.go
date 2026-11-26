package job_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// denyGate denies every apply claim with ErrApplyClaimRequired.
type denyGate struct{}

func (denyGate) ApplyClaimHeld(context.Context, job.PhaseClaim) error {
	return job.ErrApplyClaimRequired
}

// allowGate allows every apply claim.
type allowGate struct{}

func (allowGate) ApplyClaimHeld(context.Context, job.PhaseClaim) error { return nil }

// gateJob returns a running job of tool with one phase of kind.
func gateJob(tool string, kind job.PhaseKind) *job.Job {
	unit, err := identity.UnitObject(tool, "acme", "network")
	if err != nil {
		panic(err)
	}

	unit = unit.WithUnitID("unt-network")

	return &job.Job{
		ID:          "job-1",
		NamespaceID: "ns-1",
		Spec: job.Spec{
			Unit: unit, Operation: job.OperationApply, Purpose: job.PurposeNone,
			Executor: job.ExecutorRunner,
			Location: job.Location{
				Connection: "", Repository: "", Ref: "", Directory: "", Revision: "",
			},
			LocationSource: "", Steps: nil, Pool: "pool", Profile: "", Edits: nil, Delivery: "",
			Defaulted: nil,
		},
		State: job.StateRunning, Wait: job.WaitNone, Reason: "",
		Phases: []job.Phase{{
			Kind: kind, Operation: "op-1", Claims: 0, Executor: "", Steps: nil, StateVersion: "",
			Plan: nil, Gates: nil, Approvals: nil, StartedAt: time.Time{}, FinishedAt: time.Time{},
		}},
		Current: 0, StartedBy: "ada", Source: job.SourceAPI, Agent: "", AgentMode: "", BreakGlass: nil,
		Trigger: nil, Delivery: nil, Closed: nil, Verification: job.VerificationNone, IdempotencyKey: "",
		RequestHash: "", Version: 0, CreatedAt: time.Time{}, UpdatedAt: time.Time{},
		StateChangedAt: time.Time{},
	}
}

// gateClaim returns the phase claim of the gate jobs.
func gateClaim() job.PhaseClaim {
	return job.PhaseClaim{
		Job:   "job-1",
		Phase: 0,
		Claim: durable.Claim{
			Operation: "op-1", Owner: "runner-1", Token: 1, ExpiresAt: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		},
		Fence: namespace.Fence{Namespace: "acme", FailoverVersion: 1},
	}
}

// gateJobs is a job.Store that answers Get with j.
type gateJobs struct {
	job.Store

	j job.Job
}

func (g *gateJobs) Get(context.Context, job.ID) (job.Job, error) { return g.j, nil }

// gateRecords is a job.RecordStore that fails the test when a write reaches
// it. A denied apply must not reach the store.
type gateRecords struct {
	job.RecordStore

	t *testing.T
}

func (g *gateRecords) BeginStep(context.Context, job.PhaseClaim, string) error {
	g.t.Helper()
	g.t.Fatal("BeginStep reached the store after the gate denied")

	return nil
}

func (g *gateRecords) EndStep(context.Context, job.PhaseClaim, string, int, *job.LogClose) error {
	g.t.Helper()
	g.t.Fatal("EndStep reached the store after the gate denied")

	return nil
}

func (g *gateRecords) ReserveLogChunk(
	context.Context, job.PhaseClaim, string, job.ChunkReserve, *job.NewLog,
) (job.ChunkPlan, error) {
	g.t.Helper()
	g.t.Fatal("ReserveLogChunk reached the store after the gate denied")

	return job.ChunkPlan{Version: "", CreateLog: false, Insert: false, Duplicate: false}, nil
}

// allowRecords is a job.RecordStore that allows the write. A plan phase and
// a Pulumi apply reach it, which proves the gate did not deny.
type allowRecords struct {
	job.RecordStore
}

func (allowRecords) BeginStep(context.Context, job.PhaseClaim, string) error { return nil }

// gateNamespaces answers the fence of acme.
type gateNamespaces struct {
	ns namespace.Namespace
}

func (g gateNamespaces) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return g.ns, nil
}

// errUnreachableGate is the error of a sealer call that the gate never
// reaches: the gate denies before any blob.
var errUnreachableGate = errors.New("unreachable: gate denies first")

// dummySealer is a secret.ItemSealer that the gate never reaches.
type dummySealer struct{}

func (dummySealer) NewItemKey(
	context.Context, secret.ItemKeyTx, secret.ItemRef, namespace.Fence,
) (secret.ItemKey, error) {
	return secret.ItemKey{}, errUnreachableGate
}

func (dummySealer) SealContent(
	context.Context, secret.ItemRef, []byte, io.Reader,
) (io.Reader, error) {
	return nil, errUnreachableGate
}

func (dummySealer) OpenContent(
	context.Context, secret.ItemRef, []byte, io.Reader,
) (io.ReadCloser, error) {
	return nil, errUnreachableGate
}

func (dummySealer) SealContents(
	context.Context, secret.ItemRef, []secret.ContentPart,
) ([][]byte, error) {
	return nil, errUnreachableGate
}

func (dummySealer) OpenContents(
	context.Context, secret.ItemRef, []secret.ContentPart,
) ([][]byte, error) {
	return nil, errUnreachableGate
}

func testNamespace() namespace.Namespace {
	return namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.Time{}, Name: "acme", PrimaryInstallation: "",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
}

// gateRecorder builds a recorder over fakes with gate. The blobs are an
// empty record: the gate denies before any blob, so they are never used.
func gateRecorder(t *testing.T, j *job.Job, gate job.ApplyClaimGate) *job.DurableRecorder {
	t.Helper()

	return gateRecorderWith(t, j, gate, &gateRecords{RecordStore: nil, t: t})
}

// gateRecorderWith builds a recorder over fakes with gate and store.
func gateRecorderWith(
	t *testing.T, j *job.Job, gate job.ApplyClaimGate, store job.RecordStore,
) *job.DurableRecorder {
	t.Helper()

	ns := testNamespace()

	rec, err := job.NewRecorder(job.RecorderConfig{
		Store: store, Jobs: &gateJobs{Store: nil, j: *j}, Blobs: &job.ArtifactBlobs{},
		Sealer: dummySealer{}, Namespaces: gateNamespaces{ns: ns},
		Retention: history.DefaultRetentionSettings(), ApplyGate: gate, Now: time.Now,
		Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}

	return rec
}

// gateClaimer builds a claimer over fakes with gate.
func gateClaimer(j *job.Job, gate job.ApplyClaimGate) *job.DurableClaimer {
	ns := testNamespace()

	// The job names ns-1, but the fence check of Finish reads the namespace
	// by name and compares IDs. Point the job at the fake namespace so the
	// gate, not the fence, decides.
	cp := *j
	cp.NamespaceID = ns.ID

	c := job.NewClaimer(
		&gateJobs{Store: nil, j: cp}, nil, gateNamespaces{ns: ns}, nil,
		job.WithApplyClaimGate(gate),
	)

	return c
}

// TestApplyPhaseDeniedWithoutAcceptedClaim proves that an apply phase without
// an accepted claim denies every apply write with ErrApplyClaimRequired, and
// that a plan phase and a Pulumi apply do not.
func TestApplyPhaseDeniedWithoutAcceptedClaim(t *testing.T) {
	t.Parallel()

	emptyNS := namespace.Namespace{
		ID: "", CreatedAt: time.Time{}, Name: "", PrimaryInstallation: "",
		FailoverVersion: 0, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	// NewRecorder refuses no gate.
	_, err := job.NewRecorder(job.RecorderConfig{
		Store: &gateRecords{RecordStore: nil, t: t},
		Jobs:  &gateJobs{Store: nil, j: *gateJob("opentofu", job.PhaseApply)},
		Blobs: &job.ArtifactBlobs{}, Sealer: dummySealer{},
		Namespaces: gateNamespaces{ns: emptyNS}, Retention: history.DefaultRetentionSettings(),
		ApplyGate: nil, Now: time.Now, Log: slog.New(slog.DiscardHandler),
	})
	if !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("NewRecorder with no gate = %v, want ErrInvalid", err)
	}

	// Each hostile apply write of an OpenTofu apply without a claim is denied
	// before it reaches the store.
	t.Run("BeginStep", func(t *testing.T) {
		t.Parallel()

		rec := gateRecorder(t, gateJob("opentofu", job.PhaseApply), denyGate{})

		if err := rec.BeginStep(t.Context(), gateClaim(), "apply"); !errors.Is(err, job.ErrApplyClaimRequired) {
			t.Fatalf("BeginStep of a denied apply = %v, want ErrApplyClaimRequired", err)
		}
	})

	t.Run("AppendLogCapped", func(t *testing.T) {
		t.Parallel()

		rec := gateRecorder(t, gateJob("opentofu", job.PhaseApply), denyGate{})

		chunk := job.CappedChunk{
			Step: "apply", Seq: 0, Body: strings.NewReader("line\n"),
			Caps: job.LogCaps{ChunksPerStep: 0, BytesPerStep: 0, ChunksPerPhase: 0, BytesPerPhase: 0},
		}

		if err := rec.AppendLogCapped(t.Context(), gateClaim(), chunk); !errors.Is(
			err, job.ErrApplyClaimRequired,
		) {
			t.Fatalf("AppendLogCapped of a denied apply = %v, want ErrApplyClaimRequired", err)
		}
	})

	t.Run("EndStepChecked", func(t *testing.T) {
		t.Parallel()

		rec := gateRecorder(t, gateJob("opentofu", job.PhaseApply), denyGate{})

		recStep := job.StepRecord{
			Name: "apply", Token: 1, ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{},
			Log: nil,
		}

		want := job.LogExpectation{Chunks: 0, SHA256: ""}

		if err := rec.EndStepChecked(t.Context(), gateClaim(), recStep, want); !errors.Is(
			err, job.ErrApplyClaimRequired,
		) {
			t.Fatalf("EndStepChecked of a denied apply = %v, want ErrApplyClaimRequired", err)
		}
	})

	t.Run("Finish", func(t *testing.T) {
		t.Parallel()

		c := gateClaimer(gateJob("opentofu", job.PhaseApply), denyGate{})

		if err := c.Finish(t.Context(), gateClaim(), job.Outcome{Succeeded: true, Message: ""}); !errors.Is(
			err, job.ErrApplyClaimRequired,
		) {
			t.Fatalf("Finish of a denied apply = %v, want ErrApplyClaimRequired", err)
		}
	})

	// A Pulumi apply needs no claim: the gate allows it, so the write reaches
	// the store and the store, not the gate, answers.
	t.Run("Pulumi apply is not blocked", func(t *testing.T) {
		t.Parallel()

		rec := gateRecorderWith(t, gateJob("pulumi", job.PhaseApply), allowGate{}, allowRecords{RecordStore: nil})

		if err := rec.BeginStep(t.Context(), gateClaim(), "apply"); errors.Is(
			err, job.ErrApplyClaimRequired,
		) {
			t.Fatalf("BeginStep of a Pulumi apply = %v, want no ErrApplyClaimRequired", err)
		}
	})

	// A plan phase needs no claim.
	t.Run("plan phase is not blocked", func(t *testing.T) {
		t.Parallel()

		rec := gateRecorderWith(t, gateJob("opentofu", job.PhasePlan), denyGate{}, allowRecords{RecordStore: nil})

		if err := rec.BeginStep(t.Context(), gateClaim(), "plan"); errors.Is(
			err, job.ErrApplyClaimRequired,
		) {
			t.Fatalf("BeginStep of a plan phase = %v, want no ErrApplyClaimRequired", err)
		}
	})
}
