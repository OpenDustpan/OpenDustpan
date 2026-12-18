package jobtest_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
)

// errCountFailed is the failure of the candidate count.
var errCountFailed = errors.New("injected count failure")

// failedCount is a durable.Store whose candidate count fails. Every other
// method goes to the store under it.
type failedCount struct {
	durable.Store
}

// CountClaimable implements durable.Store. It always fails.
func (failedCount) CountClaimable(context.Context, durable.ClaimRequest, int) (int64, error) {
	return 0, errCountFailed
}

// TestClaimAfterAFailedCountStillAssigns proves that a poll whose candidate
// count fails still claims the job: the count is only for the metric. The
// claimer writes a warning and records no count.
func TestClaimAfterAFailedCountStillAssigns(t *testing.T) {
	t.Parallel()

	h := newMemRecorderHarness(t)

	fence, err := h.Domain.CreateNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	unit, err := h.Domain.CreateUnit(t.Context(), fence, "opentofu", "network")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	j := newPlanJob(unit)
	start := &durable.StartRequest{
		Key: job.PhaseKey(j.ID, 0), Kind: job.RunnerKind(j.Spec.Pool), Version: 1, Input: nil,
	}

	stored, created, err := h.Jobs.Create(t.Context(), *j, start, fence, nil)
	if err != nil || !created {
		t.Fatalf("Create = %v, %v", created, err)
	}

	var logs bytes.Buffer

	counted := 0
	claimer := job.NewClaimer(
		h.Jobs, failedCount{Store: h.Durable}, h.Namespaces, jobtest.NoGates{},
		job.WithClaimerLogger(slog.New(slog.NewTextHandler(&logs, nil))),
		job.WithPollSkipCounter(func(int64) { counted++ }),
	)

	a, err := claimer.Claim(t.Context(), job.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{job.RunnerKind(stored.Spec.Pool)}, MaxVersions: nil,
		Lease: time.Minute, Labels: nil,
	})
	if err != nil {
		t.Fatalf("Claim after a failed count = %v, want the assignment", err)
	}

	if a.Job.ID != stored.ID {
		t.Fatalf("Claim assigned job %q, want %q", a.Job.ID, stored.ID)
	}

	if !strings.Contains(logs.String(), "cannot count job poll candidates") ||
		!strings.Contains(logs.String(), errCountFailed.Error()) {
		t.Fatalf("log = %q, want the warning with the count error", logs.String())
	}

	if counted != 0 {
		t.Fatalf("the counter was called %d times after a failed count, want 0", counted)
	}
}
