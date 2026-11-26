package runnerapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestApplySessionClaimRuleByTool proves the session layer of the apply claim
// rule: the session of the apply phase of a Pulumi stack needs no claim, and
// the session of an apply of any other tool is refused when the server cannot
// find an accepted claim. These servers have no claim registry.
func TestApplySessionClaimRuleByTool(t *testing.T) {
	t.Parallel()

	cases := []struct {
		tool   string
		status int
	}{
		{"pulumi", http.StatusOK},
		{"opentofu", http.StatusConflict},
		{"terraform", http.StatusConflict},
		{"Pulumi", http.StatusConflict},
	}

	for _, b := range wiringBackends() {
		for _, tc := range cases {
			t.Run(b.name+"/"+tc.tool, func(t *testing.T) {
				t.Parallel()

				s := newPlanEnvOf(t, b, 1, storedPlan(), tc.tool)

				status, body := s.sendExchange(s.newExchange(s.runner.handoff(s.work.Operation)))
				if status != tc.status {
					t.Fatalf("session of the apply of a %s unit = %d %s, want %d", tc.tool, status, body, tc.status)
				}

				if tc.status == http.StatusConflict && !strings.Contains(string(body), protocol.ErrorClaimRequired) {
					t.Fatalf("refused session of a %s unit = %s, want the code %s",
						tc.tool, body, protocol.ErrorClaimRequired)
				}
			})
		}
	}
}

// toolJobs is a job reader with one job, whose apply phase belongs to a unit
// of the tool tool.
type toolJobs struct {
	tool string
}

func (f toolJobs) Get(_ context.Context, id job.ID) (job.Job, error) {
	unit, err := identity.UnitObject(f.tool, "acme", "network")
	if err != nil {
		return job.Job{}, fmt.Errorf("unit: %w", err)
	}

	var (
		j     job.Job
		apply job.Phase
	)

	apply.Kind, apply.Operation = job.PhaseApply, string(id)
	j.ID, j.Spec.Unit, j.Phases = id, unit, []job.Phase{apply}

	return j, nil
}

// missingJobs is a job reader that has no job.
type missingJobs struct{}

func (missingJobs) Get(context.Context, job.ID) (job.Job, error) { return job.Job{}, job.ErrNotFound }

// TestApplyClaimGateRuleByTool proves the job layer of the apply claim rule:
// the gate allows the apply of a Pulumi stack with no claim, and denies the
// apply of an OpenTofu workspace with no claim registry, of an unknown tool
// and of a job that it cannot read.
func TestApplyClaimGateRuleByTool(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		jobs runnerapi.JobReader
		want error
	}{
		{"pulumi", toolJobs{tool: "pulumi"}, nil},
		{"opentofu with no claim registry", toolJobs{tool: "opentofu"}, job.ErrApplyClaimRequired},
		{"an unknown tool", toolJobs{tool: "terraform"}, job.ErrApplyClaimRequired},
		{"a tool name in another case", toolJobs{tool: "Pulumi"}, job.ErrApplyClaimRequired},
		{"a job that does not exist", missingJobs{}, job.ErrNotFound},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gate := runnerapi.NewApplyClaimGate(tc.jobs, nil)

			var pc job.PhaseClaim

			pc.Job = "job-1"

			err := gate.ApplyClaimHeld(t.Context(), pc)
			if tc.want == nil && err != nil {
				t.Fatalf("ApplyClaimHeld = %v, want nil", err)
			}

			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("ApplyClaimHeld = %v, want %v", err, tc.want)
			}
		})
	}
}
