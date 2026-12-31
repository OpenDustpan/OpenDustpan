//go:build e2e

//nolint:exhaustruct_v5 // Optional fields keep their zero values.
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

// errJobTokenClaims names the failures of the job token claim step.
var errJobTokenClaims = errors.New("the job token claim step failed")

// jobTokenClaimDoc is the part of a claim document that the job token claim
// step reads.
type jobTokenClaimDoc struct {
	ID        string   `json:"id"`
	JobID     string   `json:"jobID"`
	State     string   `json:"state"`
	Base      string   `json:"base"`
	Addresses []string `json:"addresses"`
	EndedAt   string   `json:"endedAt"`
}

// jobTokenClaimList is the claim list that the job token claim step reads.
type jobTokenClaimList struct {
	Claims []jobTokenClaimDoc `json:"claims"`
}

// TestJobTokenClaimsEndWithTheirJobs drives the claim route with the job
// tokens of two real runner jobs on one workspace, on a server of each store.
func TestJobTokenClaimsEndWithTheirJobs(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			jobTokenClaimsEnd(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

// jobTokenClaimsEnd proves the job token path of the claim route: two runner
// jobs on one workspace each register a disjoint claim with the job token of
// their phase and the job ID, and both claims are accepted. When the
// launcher of the first job finishes its phase, the job ends and its claim
// ends with it, while the claim of the second job stays accepted. When the
// second job ends, its claim ends too.
func jobTokenClaimsEnd(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	runA, issuedA := jobTokenOfAJob(t, env)
	wsID := env.WorkspaceIDByName(ctx, t, jobsUnit)
	base := disjointBase(ctx, t, env, &wsID)
	runB, issuedB := secondJobToken(ctx, t, env)

	storeClaimPlan(ctx, t, runA, claimPlanManaged)
	storeClaimPlan(ctx, t, runB, claimPlanManaged)

	path := "/runner/v1/workspaces/" + wsID + "/claims"
	headers := map[string]string{"Dustpan-Release": claimsRelease, "Content-Type": "application/json"}

	register := func(token, jobID, address string) string {
		var claim jobTokenClaimDoc

		env.APIStepWithHeadersAs(ctx, t, token, e2e.APIStepSpec{
			UserAgent: claimsAgent, Name: "job token claims: register the claim of job " + jobID,
			Method: http.MethodPost, Path: path,
			Body: fmt.Sprintf(`{"base":%q,"jobID":%q,"addresses":[%q]}`, *base, jobID, address),
			Want: http.StatusCreated, Scheme: "",
			Check: func(body string) error {
				if err := json.Unmarshal([]byte(body), &claim); err != nil {
					return fmt.Errorf("%w: decode claim: %w", errJobTokenClaims, err)
				}

				if claim.ID == "" || claim.State != "accepted" || claim.JobID != jobID || claim.Base != *base {
					return fmt.Errorf("%w: claim %+v, want an accepted claim of job %s",
						errJobTokenClaims, claim, jobID)
				}

				return nil
			},
		}, headers)

		return claim.ID
	}

	// Both jobs only plan, so the server refuses a claim. A job that applies gets one.
	env.APIStepWithHeadersAs(ctx, t, issuedA.Token, e2e.APIStepSpec{
		UserAgent: claimsAgent, Name: "job token claims: refuse the claim of a plan job", Method: http.MethodPost,
		Path: path, Body: fmt.Sprintf(`{"base":%q,"jobID":%q,"addresses":["aws_instance.a"]}`, *base, runA.job),
		Want: http.StatusForbidden, Scheme: "",
		Check: func(body string) error {
			if !strings.Contains(body, "the job has no apply phase") {
				return fmt.Errorf("%w: the refusal does not say why: %s", errJobTokenClaims, body)
			}

			return nil
		},
	}, headers)

	env.AddApplyPhaseToJob(ctx, t, runA.job)
	env.AddApplyPhaseToJob(ctx, t, runB.job)

	claimA := register(issuedA.Token, runA.job, "aws_instance.a")
	claimB := register(issuedB.Token, runB.job, "aws_instance.b")

	list := func(name string, want map[string]string) {
		env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
			UserAgent: claimsAgent, Name: "job token claims: " + name, Method: http.MethodGet, Path: path,
			Body: "", Want: http.StatusOK, Scheme: "token",
			Check: func(body string) error { return checkJobTokenClaims(body, want) },
		}, headers)
	}

	list("both claims are accepted", map[string]string{claimA: "accepted", claimB: "accepted"})

	finishJobTokenPhase(ctx, t, runA)
	list("the claim of the first job ends with its job", map[string]string{claimA: "ended", claimB: "accepted"})

	finishJobTokenPhase(ctx, t, runB)
	list("the claim of the second job ends with its job", map[string]string{claimA: "ended", claimB: "ended"})
}

// finishJobTokenPhase finishes the phase of the job of run through its
// launcher session. The phase fails, so the job ends.
func finishJobTokenPhase(ctx context.Context, t *testing.T, run *launched) {
	t.Helper()

	wantNoContent(t, "finish the phase of job "+run.job, func() (int, []byte) {
		return run.launcher.Post(
			ctx,
			t,
			protocol.PathSessionFinish,
			protocol.Finish{
				Succeeded:     false,
				Message:       "the claim step ends the job",
				ResourcesLeft: nil,
				LeaseLost:     false,
			},
		)
	})
}

// checkJobTokenClaims checks that the list holds each claim of want in its
// state, with an end time for an ended claim and none for an accepted claim.
func checkJobTokenClaims(body string, want map[string]string) error {
	var doc jobTokenClaimList
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return fmt.Errorf("%w: decode claim list: %w", errJobTokenClaims, err)
	}

	found := 0

	for i := range doc.Claims {
		c := &doc.Claims[i]

		state, ok := want[c.ID]
		if !ok {
			continue
		}

		found++

		if c.State != state || (state == "ended") != (c.EndedAt != "") {
			return fmt.Errorf(
				"%w: claim %s is %s with end %q, want %s",
				errJobTokenClaims,
				c.ID,
				c.State,
				c.EndedAt,
				state,
			)
		}
	}

	if found != len(want) {
		return fmt.Errorf("%w: the list holds %d of the %d claims: %s", errJobTokenClaims, found, len(want), body)
	}

	return nil
}
