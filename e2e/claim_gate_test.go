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
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Names of the unit and the pool of the claim steps. The pool
// holds the jobs of these steps only, so a claim finds no other job.
const (
	claimUnit = "claim-network"
	claimPool = "claims"
)

// claimStartBody returns the body of a plan job on the unit of the claim steps.
func claimStartBody() string {
	return fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":"plan","pool":%q,`+
		`"location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"e2e"}`,
		claimUnit, claimPool)
}

// claimJobDoc is the part of the job document that the claim steps read.
type claimJobDoc struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

// aGateStopsAClaim proves that the gates of a unit hold at the claim of a
// phase, not only at the start of its job: a job starts with no gate, an
// enforced gate at state.write is saved, and the poll of a runner over the
// runner protocol fails the job with the name of the gate and a denied
// runner:claim entry. A gate in evaluate mode then lets the claim of
// the next job go on.
func aGateStopsAClaim(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	// The steps save gates through the in-process server.
	if e2e.UseBinaryServer() {
		t.Log("skip the claim gate steps: they need the in-process server")

		return
	}

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "claim gate: create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + claimUnit + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "claim gate: create the runner pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"` + claimPool + `","purpose":"jobs"}`,
		Want: http.StatusCreated, Scheme: "token", Check: nil,
	})

	scope, err := gate.UnitScope(namespace.Name(e2e.Namespace), "opentofu", claimUnit)
	if err != nil {
		t.Fatalf("unit scope: %v", err)
	}

	first := startClaimJob(ctx, t, env, "claim gate: start a job with no gate")
	fake := env.JoinFakeRunner(ctx, t, e2e.Namespace, first.PoolID, "claim-runner")

	enforced := claimGate(scope, "no-claims", gate.ModeEnforce)
	must(t, env.PutGate(ctx, t, enforced))

	if work := fake.Poll(ctx, t, pollWait); work != nil {
		t.Fatalf("poll with a gate saved after the start = job %s; want no work", work.Job)
	}

	checkClaimRefused(ctx, t, env, first.ID, fake.ID())
	must(t, env.DeleteGate(ctx, t, scope, enforced.ID))

	// A gate in evaluate mode stops nothing.
	second := startClaimJob(ctx, t, env, "claim gate: start a job after the refused claim")
	watch := claimGate(scope, "watch-claims", gate.ModeEvaluate)
	must(t, env.PutGate(ctx, t, watch))

	work := fake.Poll(ctx, t, pollWait)
	if work == nil || work.Job != second.ID {
		t.Fatalf("poll with a gate in evaluate mode = %+v; want the phase of job %s", work, second.ID)
	}

	must(t, env.DeleteGate(ctx, t, scope, watch.ID))
}

// errOverlapStep names the failures of the overlapping claim step.
var errOverlapStep = errors.New("the overlapping claim step failed")

// overlapClaimDoc is the part of a claim document that the overlap step reads.
type overlapClaimDoc struct {
	ID      string `json:"id"`
	JobID   string `json:"jobID"`
	State   string `json:"state"`
	Blocker string `json:"blockerID"`
	Overlap string `json:"overlapAddress"`
}

// overlapListDoc is the claim list that the overlap step reads.
type overlapListDoc struct {
	Claims []overlapClaimDoc `json:"claims"`
}

// TestOverlappingClaimRefused drives the claim route with two jobs on one
// workspace, on a server of each store.
func TestOverlappingClaimRefused(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			overlappingClaimRefused(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

// overlappingClaimRefused proves that a job whose claim overlaps the accepted
// claim of another job on the same workspace is refused: job A registers an
// accepted claim with its job token, job C registers an overlapping claim with
// its own job token and gets 409 claim-overlap. The claim list then holds two
// records (A accepted, C refused with the blocking claim and the overlapping
// address), job C has no accepted claim, and the job read of C shows the state
// blocked with the reason that names the blocking claim and the address. No
// provider runs in this step.
func overlappingClaimRefused(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	runA, issuedA := jobTokenOfAJob(t, env)

	wsID := "ws-missing"

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: claimsAgent, Name: "overlap: read the workspace ID", Method: http.MethodGet,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces/" + jobsUnit,
		Body: "", Want: http.StatusOK, Scheme: "",
		Check: func(body string) error {
			var doc disjointWorkspaceDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("%w: decode workspace: %w", errOverlapStep, err)
			}

			wsID = doc.Data.ID

			return nil
		},
	})

	base := disjointBase(ctx, t, env, &wsID)
	runC, issuedC := secondJobToken(ctx, t, env)

	storeClaimPlan(ctx, t, runA, claimPlanManaged)
	storeClaimPlan(ctx, t, runC, claimPlanManaged)

	path := "/runner/v1/workspaces/" + wsID + "/claims"
	headers := map[string]string{"Dustpan-Release": claimsRelease, "Content-Type": "application/json"}

	register := func(token, jobID string, addresses []string, want int, check func(string) error) {
		env.APIStepWithHeadersAs(ctx, t, token, e2e.APIStepSpec{
			UserAgent: claimsAgent, Name: "overlap: register the claim of job " + jobID, Method: http.MethodPost,
			Path: path,
			Body: `{"base":` + fmt.Sprintf("%q", *base) + `,"jobID":` + fmt.Sprintf("%q", jobID) +
				`,"addresses":` + addressesJSON(addresses) + `}`,
			Want: want, Scheme: "", Check: check,
		}, headers)
	}

	// Only a job that applies registers a claim.
	env.AddApplyPhaseToJob(ctx, t, runA.job)
	env.AddApplyPhaseToJob(ctx, t, runC.job)
	register(issuedA.Token, runA.job, []string{"aws_instance.a", "aws_instance.b"}, http.StatusCreated, nil)
	register(issuedC.Token, runC.job, []string{"aws_instance.b", "aws_instance.c"}, http.StatusConflict,
		func(body string) error {
			if !strings.Contains(body, "claim-overlap") {
				return fmt.Errorf("%w: the refusal names no claim-overlap code: %s", errOverlapStep, body)
			}

			return nil
		})

	var records overlapListDoc

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: claimsAgent, Name: "overlap: list the claims", Method: http.MethodGet, Path: path,
		Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			return json.Unmarshal([]byte(body), &records)
		},
	}, headers)

	reason := checkOverlapRecords(t, &records, runA.job, runC.job)

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "overlap: the job of the refused claim is blocked", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, runC.job), Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc claimJobDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("decode job: %w", err)
			}

			if doc.State != "blocked" || doc.Reason != reason {
				return fmt.Errorf("%w: state %s, reason %q; want blocked with reason %q",
					errOverlapStep, doc.State, doc.Reason, reason)
			}

			return nil
		},
	})
}

// checkOverlapRecords checks the claim list: two records, the claim of job A
// accepted, the claim of job C refused with the blocking claim and the
// overlapping address, and no accepted claim of job C. It returns the reason
// text that the job read of C must show.
func checkOverlapRecords(t *testing.T, list *overlapListDoc, jobA, jobC string) string {
	t.Helper()

	if len(list.Claims) != 2 {
		t.Fatalf("claims = %+v, want 2 records", list.Claims)
	}

	accepted := findOverlapClaim(list, jobA, "accepted")
	refused := findOverlapClaim(list, jobC, "refused")

	if accepted == nil || refused == nil {
		t.Fatalf("claims = %+v, want one accepted of job %s and one refused of job %s", list.Claims, jobA, jobC)
	}

	if findOverlapClaim(list, jobC, "accepted") != nil {
		t.Fatalf("job %s has an accepted claim", jobC)
	}

	if refused.Blocker != accepted.ID || refused.Overlap != "aws_instance.b" {
		t.Fatalf("refused claim = %+v, want blocker %s and overlap aws_instance.b", *refused, accepted.ID)
	}

	return "claim " + refused.Blocker + " overlaps " + refused.Overlap
}

// findOverlapClaim returns the claim of the job jobID in state, or nil.
func findOverlapClaim(list *overlapListDoc, jobID, state string) *overlapClaimDoc {
	for i := range list.Claims {
		if c := &list.Claims[i]; c.JobID == jobID && c.State == state {
			return c
		}
	}

	return nil
}

// secondJobToken starts a second plan job on the workspace of the first one,
// lets a second fake runner claim its phase, opens the session of the claim
// and returns the job and its job token of the first step.
func secondJobToken(ctx context.Context, t *testing.T, env *e2e.Env) (*launched, protocol.CredentialsResponse) {
	t.Helper()

	return nextJobToken(ctx, t, env, "builder-2")
}

// nextJobToken starts one more plan job on the unit of the claim steps, runs it
// on a new fake runner with the name runner, and returns the job token of its
// first step.
func nextJobToken(
	ctx context.Context, t *testing.T, env *e2e.Env, runner string,
) (*launched, protocol.CredentialsResponse) {
	t.Helper()

	var second jobDoc

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "overlap: start the second job", Method: http.MethodPost, Path: jobsRoute,
		Body: startBody(jobsPool, "plan"), Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error {
			doc, err := checkStarted(body)
			second = doc

			return err
		},
	})

	fake := env.JoinFakeRunner(ctx, t, e2e.Namespace, second.PoolID, runner)

	work := fake.Poll(ctx, t, pollWait)
	if work == nil || work.Job != second.ID {
		t.Fatalf("poll = %+v, want the phase of the job %s", work, second.ID)
	}

	launcher := env.OpenSession(ctx, t, fake.Handoff(ctx, t, work.Operation))
	if launcher.Assignment.Job != second.ID || len(launcher.Assignment.Steps) == 0 {
		t.Fatalf("assignment = %+v, want the steps of the job %s", launcher.Assignment, second.ID)
	}

	run := &launched{env: env, job: second.ID, handoff: "", launcher: launcher}

	return run, launcher.JobToken(ctx, t, launcher.Assignment.Steps[0].Name)
}

// claimGate returns a deny gate at state.write of scope in mode.
func claimGate(scope gate.Scope, id string, mode gate.Mode) gate.Gate {
	return gate.Gate{
		Scope: scope, ID: gate.ID(id), Version: 0, DecisionPoint: gate.PointStateWrite, Condition: "", Unless: "",
		Outcome: gate.OutcomeDeny, Message: "Plans are frozen.", Mode: mode, OnError: gate.OnErrorFail, Final: false,
		CheckedWith: gate.CheckedWith{Engine: "", Schema: gate.SchemaVersion{Subject: "", Major: 0, Minor: 0}},
		State:       "", Reads: nil,
	}
}

// startClaimJob starts a plan job on the unit of the claim steps and returns
// its document. The job waits dispatched for the claim of a runner.
func startClaimJob(ctx context.Context, t *testing.T, env *e2e.Env, name string) jobDoc {
	t.Helper()

	var doc jobDoc

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: name, Method: http.MethodPost, Path: jobsRoute, Body: claimStartBody(),
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error {
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("decode job: %w", err)
			}

			if doc.State != "dispatched" || doc.PoolID == "" {
				return fmt.Errorf("%w: state %s, pool %q; want dispatched in a pool", errJobDoc, doc.State, doc.PoolID)
			}

			return nil
		},
	})

	return doc
}

// checkClaimRefused checks that the job id failed with the name of the gate,
// and that the refused claim of the runner runnerID wrote a denied runner:claim entry.
func checkClaimRefused(ctx context.Context, t *testing.T, env *e2e.Env, id, runnerID string) {
	t.Helper()

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "claim gate: the job failed at the claim", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, id), Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc claimJobDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("decode job: %w", err)
			}

			if doc.State != "failed" || !strings.Contains(doc.Reason, "no-claims at state.write") {
				return fmt.Errorf("%w: state %s, reason %q; want failed by the gate no-claims", errJobDoc,
					doc.State, doc.Reason)
			}

			return nil
		},
	})

	entries, err := env.AuditEntries(ctx, namespace.Name(e2e.Namespace))
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	for i := range entries {
		e := &entries[i]
		if e.Action == string(job.ActionRunnerClaim) && e.JobID == id && e.Outcome == audit.OutcomeDenied &&
			e.Subject == runnerID && strings.Contains(e.Reason, "no-claims") {
			return
		}
	}

	t.Fatalf("no denied runner:claim entry of job %s among %d entries", id, len(entries))
}
