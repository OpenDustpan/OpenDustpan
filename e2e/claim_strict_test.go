//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errStrictClaim names the failures of the strict claim step.
var errStrictClaim = errors.New("the strict claim step failed")

// Display parts of the plans of the claim steps: a plan of managed resources
// alone, and a plan whose configuration reads a data source.
const (
	claimPlanManaged = `{"format_version":"1.2","configuration":{"root_module":{"resources":[` +
		`{"address":"aws_instance.a","mode":"managed","type":"aws_instance","name":"a"}]}}}`
	claimPlanDataSource = `{"format_version":"1.2","configuration":{"root_module":{"resources":[` +
		`{"address":"data.aws_ami.a","mode":"data","type":"aws_ami","name":"a"}]}}}`
)

// storeClaimPlan uploads and commits the plan of the phase of run, with the
// display part display. The server reads it when the job registers its claim.
func storeClaimPlan(ctx context.Context, t *testing.T, run *launched, display string) {
	t.Helper()

	apply := runnerApplyPlanApply + run.job
	parts := []protocol.PlanPart{planPartOf("plan-display", []byte(display)), planPartOf("plan-apply", []byte(apply))}

	for i, content := range []string{display, apply} {
		wantNoContent(t, "upload the part "+parts[i].Kind, func() (int, []byte) {
			return run.launcher.PutLog(
				ctx, t, planPartPath(protocol.PathSessionPlanUpload, parts[i].Kind), []byte(content),
			)
		})
	}

	wantNoContent(t, "commit the plan of job "+run.job, func() (int, []byte) {
		return run.launcher.Post(ctx, t, protocol.PathSessionPlanCommit, protocol.PlanCommit{Parts: parts})
	})
}

// strictClaimDoc is the part of a claim document that the strict claim step
// reads.
type strictClaimDoc struct {
	ID          string `json:"id"`
	JobID       string `json:"jobID"`
	State       string `json:"state"`
	BlockerID   string `json:"blockerID"`
	RefusalCase string `json:"refusalCase"`
	PlanID      string `json:"planID"`
}

// TestDataSourceClaimTakesTurns proves that the claim of a job whose stored
// plan reads a data source is refused while another claim is live, although
// the two claims share no address.
func TestDataSourceClaimTakesTurns(t *testing.T) {
	t.Parallel()

	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			dataSourceClaimTakesTurns(t, env)
		})
	}
}

func dataSourceClaimTakesTurns(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	runA, issuedA := jobTokenOfAJob(t, env)
	wsID := env.WorkspaceIDByName(ctx, t, jobsUnit)
	base := disjointBase(ctx, t, env, &wsID)
	runB, issuedB := secondJobToken(ctx, t, env)

	storeClaimPlan(ctx, t, runA, claimPlanManaged)
	storeClaimPlan(ctx, t, runB, claimPlanDataSource)

	path := "/runner/v1/workspaces/" + wsID + "/claims"
	headers := map[string]string{"Dustpan-Release": claimsRelease, "Content-Type": "application/json"}

	register := func(token, jobID, address string, want int, check func(string) error) {
		env.APIStepWithHeadersAs(ctx, t, token, e2e.APIStepSpec{
			UserAgent: claimsAgent, Name: "strict claim: register the claim of job " + jobID,
			Method: http.MethodPost, Path: path,
			Body: fmt.Sprintf(`{"base":%q,"jobID":%q,"addresses":[%q]}`, *base, jobID, address),
			Want: want, Scheme: "", Check: check,
		}, headers)
	}

	// The rule for a job that only plans comes before the turns: the plan of job B
	// reads a data source, and its refusal stores no claim.
	register(issuedB.Token, runB.job, "aws_instance.b", http.StatusForbidden, func(body string) error {
		if !strings.Contains(body, "the job has no apply phase") {
			return fmt.Errorf("%w: the refusal does not say why: %s", errStrictClaim, body)
		}

		return nil
	})

	env.AddApplyPhaseToJob(ctx, t, runA.job)
	env.AddApplyPhaseToJob(ctx, t, runB.job)

	register(issuedA.Token, runA.job, "aws_instance.a", http.StatusCreated, nil)
	register(issuedB.Token, runB.job, "aws_instance.b", http.StatusConflict, func(body string) error {
		if !strings.Contains(body, protocol.ErrorClaimOverlap) || !strings.Contains(body, `case data-source"`) {
			return fmt.Errorf("%w: the refusal names no case: %s", errStrictClaim, body)
		}

		return nil
	})

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: claimsAgent, Name: "strict claim: list the claims", Method: http.MethodGet, Path: path,
		Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error { return checkStrictRefusal(body, runA.job, runB.job) },
	}, headers)
}

// checkStrictRefusal checks that the list holds the accepted claim of holder
// and the refused claim of refused, which names the holder and the case.
func checkStrictRefusal(body, holder, refused string) error {
	var list struct {
		Claims []strictClaimDoc `json:"claims"`
	}

	if err := json.Unmarshal([]byte(body), &list); err != nil {
		return fmt.Errorf("%w: decode the list: %w", errStrictClaim, err)
	}

	if len(list.Claims) != 2 {
		return fmt.Errorf("%w: %d claims, want 2", errStrictClaim, len(list.Claims))
	}

	first, second := list.Claims[0], list.Claims[1]
	if first.JobID != holder || first.State != "accepted" || first.PlanID == "" {
		return fmt.Errorf("%w: first claim %+v, want the accepted claim of job %s", errStrictClaim, first, holder)
	}

	if second.JobID != refused || second.State != "refused" || second.BlockerID != first.ID ||
		second.RefusalCase != "data-source" {
		return fmt.Errorf("%w: second claim %+v, want the refused claim of job %s", errStrictClaim, second, refused)
	}

	return nil
}
