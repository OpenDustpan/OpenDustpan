//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package runnerapi_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

type lossReader struct {
	runnerapi.JobReader

	seen atomic.Pointer[job.PhaseClaim]
}

func (r *lossReader) ReportLeaseLoss(_ context.Context, pc job.PhaseClaim) error {
	if pc.Fence.Namespace == "" || pc.Claim.Token < 1 {
		return job.ErrClaimLost
	}
	r.seen.Store(&pc)
	return nil
}

func TestFinishRefusesUnprovenSuccessButReportsLoss(t *testing.T) {
	t.Parallel()
	var jobs lossReader
	s, log := newAuditedSessionEnvWith(
		t,
		backends()[0],
		func(cfg *runnerapi.Config) {
			jobs.JobReader = cfg.Jobs
			cfg.Jobs = &jobs
		},
	)
	l := s.launch()
	req := protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: true}
	invalid := l.post(protocol.PathSessionFinish, req)
	invalid.noProof = true
	if status, _ := l.do(invalid); status == http.StatusNoContent || jobs.seen.Load() != nil {
		t.Fatal("unverified loss reached the store")
	}
	l.expect(t, "finish", l.post(protocol.PathSessionFinish, req), http.StatusBadRequest, protocol.ErrorInvalid)
	got := jobs.seen.Load()
	if got == nil || string(got.Job) != s.work.Job || got.Claim != s.opState().Claim || got.Phase != s.work.Phase {
		t.Fatalf("wrong loss report: %+v", got)
	}
	if s.claimer.finished.Load() != 0 || len(log.entriesOf("runner.finish.refused")) != 1 {
		t.Fatal("unsupported success escaped the normal refusal")
	}
}
