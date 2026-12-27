package jobstore_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errCount = errors.New("count unavailable")

type limitTx struct {
	*fakeTx

	unit, total, failAt int
	reads               []string
	starts              int
}

func (tx *limitTx) CountOpen(_ context.Context, ns namespace.Name, id string) (int, error) {
	tx.reads = append(tx.reads, string(ns)+"/"+id)
	count := tx.unit
	if id == "" {
		count = tx.total
	}

	if len(tx.reads) == tx.failAt {
		return count, errCount
	}

	return count, nil
}

func (*limitTx) CoveringLocks(context.Context, namespace.Name, string) ([]manuallock.Lock, error) {
	return nil, nil
}

func (tx *limitTx) StartOperation(ctx context.Context, req *durable.StartRequest) (string, error) {
	tx.starts++
	return tx.fakeTx.StartOperation(ctx, req)
}

func createPlan(t *testing.T, tx *limitTx) (job.Job, bool, error) {
	t.Helper()

	s := jobstore.New(changingRunner{tx: tx, beforeWrite: func() {}}, idempotency.JobStartRetention())
	unit := testUnit(t)
	j := testJob(unit, tx.now)
	j.Spec.Operation = job.OperationPlan
	j.Spec.Steps[0].Name = "plan"
	j.Spec.Steps[0].Phase = job.PhasePlan
	j.Spec.Steps[0].ChangesResources = false
	j.Phases = []job.Phase{testPhase(job.PhasePlan, "")}
	d := &durable.StartRequest{
		Key:     job.PhaseKey(j.ID, j.Current),
		Kind:    job.RunnerKind(j.Spec.Pool),
		Version: job.PhaseVersion,
		Input:   nil,
	}

	return s.Create(t.Context(), j, d, testFence(), []audit.Entry{startEntry(unit, tx.now)})
}

func TestCreateOpenJobLimits(t *testing.T) {
	t.Parallel()

	first := []string{"acme/unt-1"}
	both := []string{"acme/unt-1", "acme/"}
	tests := []struct {
		name                string
		unit, total, failAt int
		reads               []string
		limit               string
		max                 int
		message             string
	}{
		{"both full", 16, 1000, 0, first, job.OpenLimitUnit, 16, "too many open jobs: unit unt-1 has 16 open jobs"},
		{"unit above", 17, 17, 0, first, job.OpenLimitUnit, 16, "too many open jobs: unit unt-1 has 17 open jobs"},
		{
			"namespace full",
			15,
			1000,
			0,
			both,
			job.OpenLimitNamespace,
			1000,
			"too many open jobs: namespace acme has 1000 open jobs",
		},
		{
			"namespace above",
			15,
			1001,
			0,
			both,
			job.OpenLimitNamespace,
			1000,
			"too many open jobs: namespace acme has 1001 open jobs",
		},
		{"unit read fails", 16, 1000, 1, first, "", 0, ""},
		{"namespace read fails", 15, 1000, 2, both, "", 0, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tx := &limitTx{
				fakeTx: newFakeTx(time.UnixMilli(testClockMs).UTC()),
				unit:   tt.unit,
				total:  tt.total,
				failAt: tt.failAt,
				reads:  nil,
				starts: 0,
			}
			got, created, err := createPlan(t, tx)
			if !slices.Equal(tx.reads, tt.reads) {
				t.Fatalf("reads = %q, want %q", tx.reads, tt.reads)
			}

			writes := [3]int{len(tx.rows), tx.starts, len(tx.audits)}
			if created || got.ID != "" || writes != [3]int{} {
				t.Fatalf("refusal = %q, %t, rows/starts/audits %v", got.ID, created, writes)
			}

			checkLimitError(t, err, tt.limit, tt.max, tt.message)
		})
	}
}

func checkLimitError(t *testing.T, err error, want string, maxJobs int, message string) {
	t.Helper()

	limit, ok := errors.AsType[*job.LimitError](err)
	if want == "" {
		if !errors.Is(err, errCount) || errors.Is(err, job.ErrLimit) || ok {
			t.Fatalf("count failure = %v, want only the read error", err)
		}

		return
	}

	if !ok || !errors.Is(err, job.ErrLimit) || err.Error() != message {
		t.Fatalf("error = %T %v, want LimitError %q", err, err, message)
	}

	if limit.Limit() != want || limit.Max() != maxJobs {
		t.Fatalf("limit = %s %d, want %s %d", limit.Limit(), limit.Max(), want, maxJobs)
	}
}

func TestCreateLastOpenJob(t *testing.T) {
	t.Parallel()

	tx := &limitTx{
		fakeTx: newFakeTx(time.UnixMilli(testClockMs).UTC()),
		unit:   job.MaxOpenPerUnit - 1, total: job.MaxOpenPerNamespace - 1,
		failAt: 0, reads: nil, starts: 0,
	}
	got, created, err := createPlan(t, tx)
	writes := [3]int{len(tx.rows), tx.starts, len(tx.audits)}
	if err != nil || !created || got.ID == "" || writes != [3]int{1, 1, 1} {
		t.Fatalf("create = %q, %t, %v, rows/starts/audits %v", got.ID, created, err, writes)
	}
}
