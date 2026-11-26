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

// errRefusedClaim is the failure of a check of the refused-claim step.
var errRefusedClaim = errors.New("refused claim")

// claimPhaseDoc is one phase of the job document that the claim steps read.
type claimPhaseDoc struct {
	Kind string `json:"kind"`
}

// claimJobDoc is the part of the job document that the claim steps read.
type claimJobDoc struct {
	State  string          `json:"state"`
	Reason string          `json:"reason"`
	Phases []claimPhaseDoc `json:"phases"`
}

// claimPoolDoc is the part of the pool document that the claim steps read.
type claimPoolDoc struct {
	ID string `json:"id"`
}

// refusedClaimDoc is the part of a claim that the refusal step reads.
type refusedClaimDoc struct {
	ID      string `json:"id"`
	State   string `json:"state"`
	Blocker string `json:"blockerID"`
	Overlap string `json:"overlapAddress"`
	JobID   string `json:"jobID"`
}

// refusedClaimListDoc is the claim list of the refusal step.
type refusedClaimListDoc struct {
	Claims []refusedClaimDoc `json:"claims"`
}

// aRefusedRunnerClaim proves that a runner job that registers a claim over
// an accepted claim of the same workspace is refused with the blocking claim,
// keeps a refused claim record, and ends blocked. The refused job runs a plan
// phase only, so it makes no provider call: its assignment holds no apply
// step.
func aRefusedRunnerClaim(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	wsID := "ws-missing"

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: claimsAgent, Name: "refused claim: read the workspace ID", Method: http.MethodGet,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces/" + claimUnit,
		Body: "", Want: http.StatusOK, Scheme: "",
		Check: func(body string) error { return checkRefusedClaimWorkspaceID(body, &wsID) },
	})

	base := refusedClaimBase(ctx, t, env, &wsID)

	var poolID string

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "refused claim: create the runner pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"refused-claims","purpose":"jobs"}`, Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error { return checkRefusedClaimPool(body, &poolID) },
	})

	jobC := startRefusedClaimJob(ctx, t, env, "refused claim: start job C")

	runner := env.JoinFakeRunner(ctx, t, e2e.Namespace, poolID, "refused-claim-runner")

	work := runner.Poll(ctx, t, pollWait)
	if work == nil || work.Job != jobC.ID {
		t.Fatalf("poll = %+v, want the phase of job %s", work, jobC.ID)
	}

	handoff := runner.Handoff(ctx, t, work.Operation)
	launcher := env.OpenSession(ctx, t, handoff)

	if len(launcher.Assignment.Steps) == 0 {
		t.Fatalf("assignment = %+v, want the steps of job %s", launcher.Assignment, jobC.ID)
	}

	token := launcher.JobToken(ctx, t, launcher.Assignment.Steps[0].Name)
	path := "/runner/v1/workspaces/" + wsID + "/claims"
	headers := map[string]string{"Dustpan-Release": claimsRelease, "Content-Type": "application/json"}

	var accepted string

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: claimsAgent, Name: "refused claim: register the accepted claim", Method: http.MethodPost,
		Path: path,
		Body: `{"base":` + fmt.Sprintf("%q", *base) + `,"addresses":["aws_instance.a"]}`,
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error { return checkAcceptedClaim(body, &accepted) },
	}, headers)

	jobHeaders := map[string]string{
		"Dustpan-Release": claimsRelease, "Content-Type": "application/json",
		"Authorization": "Bearer " + token.Token,
	}

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: claimsAgent, Name: "refused claim: register the claim of job C", Method: http.MethodPost,
		Path: path,
		Body: `{"base":` + fmt.Sprintf("%q", *base) + `,"addresses":["aws_instance.a"],` +
			`"jobID":` + fmt.Sprintf("%q", jobC.ID) + `}`,
		Want: http.StatusConflict, Scheme: "",
		Check: func(body string) error { return checkRefusedClaimError(body, accepted) },
	}, jobHeaders)

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "refused claim: read job C", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, jobC.ID), Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error { return checkBlockedClaimJob(body, accepted) },
	})

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: claimsAgent, Name: "refused claim: list the claims", Method: http.MethodGet, Path: path,
		Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error { return checkRefusedClaimList(body, accepted, jobC.ID) },
	}, headers)
}

// checkRefusedClaimWorkspaceID reads the workspace ID of the answer.
func checkRefusedClaimWorkspaceID(body string, wsID *string) error {
	var doc disjointWorkspaceDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return fmt.Errorf("decode workspace: %w", err)
	}

	*wsID = doc.Data.ID

	return nil
}

// checkRefusedClaimPool reads the pool ID of the answer.
func checkRefusedClaimPool(body string, poolID *string) error {
	var doc claimPoolDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.ID == "" {
		return fmt.Errorf("decode pool %s: %w", body, err)
	}

	*poolID = doc.ID

	return nil
}

// checkAcceptedClaim reads the accepted claim ID of the answer.
func checkAcceptedClaim(body string, accepted *string) error {
	var doc refusedClaimDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.ID == "" || doc.State != "accepted" {
		return fmt.Errorf("decode claim %s: %w", body, err)
	}

	*accepted = doc.ID

	return nil
}

// checkRefusedClaimError checks the refusal answer of the job claim.
func checkRefusedClaimError(body, accepted string) error {
	if !strings.Contains(body, "claim-overlap") || !strings.Contains(body, accepted) ||
		!strings.Contains(body, "aws_instance.a") {
		return fmt.Errorf("%w: the refusal names no blocker %s at aws_instance.a: %s", errRefusedClaim, accepted, body)
	}

	return nil
}

// checkBlockedClaimJob checks that job C is blocked by the accepted claim and
// ran a plan phase only.
func checkBlockedClaimJob(body, accepted string) error {
	var doc claimJobDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return fmt.Errorf("decode job: %w", err)
	}

	if doc.State != "blocked" || !strings.Contains(doc.Reason, accepted) {
		return fmt.Errorf("%w: job state %s, reason %q; want blocked by %s",
			errRefusedClaim, doc.State, doc.Reason, accepted)
	}

	for _, phase := range doc.Phases {
		if phase.Kind != "plan" {
			return fmt.Errorf("%w: job of the refused claim ran a %s phase, want plan only",
				errRefusedClaim, phase.Kind)
		}
	}

	return nil
}

// checkRefusedClaimList checks the accepted claim and the one refused claim.
func checkRefusedClaimList(body, accepted, jobID string) error {
	var doc refusedClaimListDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return fmt.Errorf("decode claims: %w", err)
	}

	if len(doc.Claims) != 2 {
		return fmt.Errorf("%w: claims = %d, want the accepted and the refused claim", errRefusedClaim, len(doc.Claims))
	}

	var refused int

	for i := range doc.Claims {
		c := &doc.Claims[i]
		if c.State != "refused" {
			continue
		}

		refused++

		if c.Blocker != accepted || c.Overlap != "aws_instance.a" || c.JobID != jobID {
			return fmt.Errorf("%w: refused claim = %+v, want blocker %s at aws_instance.a for job %s",
				errRefusedClaim, c, accepted, jobID)
		}
	}

	if refused != 1 {
		return fmt.Errorf("%w: claims = %+v, want one refused claim", errRefusedClaim, doc.Claims)
	}

	return nil
}

// startRefusedClaimJob starts a plan job on claimUnit in the pool
// refused-claims as the fresh administrator, the person of the claim steps,
// and returns its document. A job token names the job of its starter, so the
// starter must be a person with a record.
func startRefusedClaimJob(ctx context.Context, t *testing.T, env *e2e.Env, name string) jobDoc {
	t.Helper()

	body := fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":"plan","pool":"refused-claims",`+
		`"location":{"repository":"acme/infra","ref":"main","directory":"net"},"reason":"e2e"}`, claimUnit)

	status, answer := env.FreshAdminAPIStatus(ctx, t, e2e.SessionRequest{
		Method: http.MethodPost, Path: jobsRoute, Body: body,
	})
	if status != http.StatusCreated {
		t.Fatalf("%s = %d %s, want 201", name, status, answer)
	}

	var doc jobDoc
	if err := json.Unmarshal([]byte(answer), &doc); err != nil {
		t.Fatalf("%s: decode job: %v", name, err)
	}

	if doc.State != "dispatched" || doc.PoolID == "" {
		t.Fatalf("%s: state %s, pool %q; want dispatched", name, doc.State, doc.PoolID)
	}

	return doc
}

// refusedClaimBase locks the workspace, creates its base state version, and
// unlocks it again.
func refusedClaimBase(ctx context.Context, t *testing.T, env *e2e.Env, wsID *string) *string {
	t.Helper()

	base := new(string)
	*base = "sv-missing"

	lock := func(action string) {
		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: claimsAgent, Name: "refused claim: " + action + " the workspace", Method: http.MethodPost,
			Path: "/api/v2/workspaces/" + *wsID + "/actions/" + action,
			Body: `{"data":{}}`, Want: http.StatusOK, Scheme: "", Check: nil,
		})
	}

	lock("lock")

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: claimsAgent, Name: "refused claim: create the base state version", Method: http.MethodPost,
		Path: "/api/v2/workspaces/" + *wsID + "/state-versions",
		Body: `{"data":{"type":"state-versions","attributes":{"serial":1,"lineage":"refused-claims",` +
			`"md5":"d41d8cd98f00b204e9800998ecf8427e"}}}`,
		Want: http.StatusCreated, Scheme: "",
		Check: func(body string) error {
			var doc disjointStateVersionDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("decode state version: %w", err)
			}

			*base = doc.Data.ID

			return nil
		},
	})

	lock("unlock")

	return base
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
