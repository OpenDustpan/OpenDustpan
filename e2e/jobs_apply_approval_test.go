//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// approvalDoc is the part of a job document that an approver reads: the state,
// and the plan and the gates of each phase.
type approvalDoc struct {
	State  string          `json:"state"`
	Phases []approvalPhase `json:"phases"`
}

// approvalPhase is one phase of an approvalDoc.
type approvalPhase struct {
	Kind  string         `json:"kind"`
	Plan  *approvalPlan  `json:"plan"`
	Gates []approvalGate `json:"gates"`
}

// approvalPlan is the stored plan of a phase.
type approvalPlan struct {
	ID           string             `json:"id"`
	StateVersion string             `json:"stateVersion"`
	Parts        []approvalPlanPart `json:"parts"`
}

// approvalPlanPart is one part of a stored plan.
type approvalPlanPart struct {
	Kind   string `json:"kind"`
	SHA256 string `json:"sha256"`
}

// approvalGate is one gate of a phase.
type approvalGate struct {
	Name      string `json:"name"`
	Filled    int    `json:"filled"`
	Approvals int    `json:"approvals"`
}

// approver is a person who approves the job in a console session.
type approver struct {
	env    *e2e.Env
	person string
	job    string
}

// TestApplyJobWaitsForTwoApprovals starts an apply of an OpenTofu workspace
// through the jobs API, under an approval default of two approvals. The real
// launcher and the real OpenTofu CLI plan it, the job waits, two people
// approve the plan, and a runner applies that plan.
func TestApplyJobWaitsForTwoApprovals(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher runs steps on Linux only")
	}

	if !onMemoryVolume() {
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	}

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary: the worker of the server binary dispatches the apply phase")
	}

	cli := installOneVersion(t, e2e.OpenTofu())
	bin := buildLauncherBinary(t)
	helper := linkAs(t, bin, t.TempDir(), launcher.HelperOpenTofu)

	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			sync := t.TempDir()
			shim := strings.NewReplacer(
				"%SYNC%", sync, "%HELPER%", helper, "%TOFU%", filepath.Join(cli.Dir, "tofu"),
			).Replace(storedPlanShim)

			appliesAfterTwoApprovals(
				t,
				e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store),
				bin,
				sync,
				shim,
			)
		})
	}
}

func appliesAfterTwoApprovals(t *testing.T, env *e2e.Env, bin, sync, shim string) {
	t.Helper()

	ctx := t.Context()

	var (
		ws   string
		base mergeUpload
	)

	setDefaultOfTwo(t, env)

	c := claimAPhaseOfA(t, env, "apply", func(string) { ws, base = seedState(t, env) })
	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)
	writeSync(t, sync, "value", "planned")

	cmd, stderr := startLauncherWith(t, env, bin, c.handoff, shim)
	mergeRun{env: env, ws: ws, base: base.id}.register(t, c.job, tokenOfTheStep(t, sync), "terraform_data.release")
	writeSync(t, sync, "claimed", "")

	if code := waitLauncher(t, cmd); code != int(launcher.ExitOK) {
		t.Fatalf("the launcher of the plan phase ended with %d, want 0:\n%s", code, stderr)
	}

	// The job waits: no runner gets the apply phase before the approvals.
	doc := waitForApproval(t, env, c.job)
	checkFilled(t, &doc, "awaiting-approval", 0)

	if work := c.runner.Poll(ctx, t, pollWait); work != nil {
		t.Fatalf("poll before the approvals = %+v, want no work", work)
	}

	binding := planBindingOf(t, &doc)
	first, second := approverOf(t, env, "approver-one", c.job), approverOf(t, env, "approver-two", c.job)

	// An approval of another plan does not count, and one person fills one place.
	first.approve(t, strings.Replace(binding, `"plan":"`, `"plan":"x`, 1), http.StatusConflict)
	first.approve(t, binding, http.StatusCreated)
	first.approve(t, binding, http.StatusConflict)

	doc = readApproval(t, env, c.job)
	checkFilled(t, &doc, "awaiting-approval", 1)

	if work := c.runner.Poll(ctx, t, pollWait); work != nil {
		t.Fatalf("poll after one approval = %+v, want no work", work)
	}

	second.approve(t, binding, http.StatusCreated)

	writeSync(t, sync, "value", "changed after the plan")

	work := pollFor(ctx, t, c, reconcileWait)
	env.KeepApplyClaim(ctx, t, c.job)

	code, applyErr := runLauncherWith(t, env, bin, c.runner.Handoff(ctx, t, work.Operation), shim)
	if code != int(launcher.ExitOK) {
		t.Fatalf("the launcher of the apply phase ended with %d, want 0:\n%s", code, applyErr)
	}

	doc = readApproval(t, env, c.job)
	checkFilled(t, &doc, "succeeded", 2)
	checkStoredPlanLogs(t, env, c.job)
}

// setDefaultOfTwo sets an approval default of two approvals on the namespace.
func setDefaultOfTwo(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()

	status, body, err := env.ServerAPIStatus(ctx, http.MethodPost, "/api/server/namespaces",
		`{"name":"`+e2e.Namespace+`","defaultPlacement":false}`)
	if err != nil || (status != http.StatusCreated && status != http.StatusConflict) {
		t.Fatalf("make the namespace = %d, %v: %s", status, err, body)
	}

	path := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/approval-default"

	status, body, err = env.ServerAPIStatus(ctx, http.MethodPut, path, `{"count":2,"approvers":{}}`)
	if err != nil || status != http.StatusOK {
		t.Fatalf("set the approval default = %d, %v: %s", status, err, body)
	}
}

// approverOf makes a person who can read and approve the jobs of the namespace,
// and returns the approver of the job.
func approverOf(t *testing.T, env *e2e.Env, name, job string) approver {
	t.Helper()

	var p e2ePrincipal

	principalCall(t.Context(), t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject(name) + `","kind":"person"}`, http.StatusCreated,
	}, &p)
	principalCall(t.Context(), t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/grants",
		`{"subject":"principal:` + p.ID + `","role":"admin"}`, http.StatusCreated,
	}, nil)

	return approver{env: env, person: p.ID, job: job}
}

// approve sends an approval of the binding in a fresh console session, and checks
// the status.
func (a approver) approve(t *testing.T, binding string, want int) {
	t.Helper()

	status, body := a.env.SessionAPIStatus(t.Context(), t, a.person, e2e.SessionRequest{
		Method: http.MethodPost,
		Path:   approvalsRoute(a.job),
		Body:   `{"verdict":"approve","planBinding":` + binding + `}`,
	})
	if status != want {
		t.Fatalf("approve = %d %s, want %d", status, body, want)
	}
}

func readApproval(t *testing.T, env *e2e.Env, job string) approvalDoc {
	t.Helper()

	var doc approvalDoc

	status, body, err := env.APIStatus(t.Context(), http.MethodGet, jobPath(e2e.Namespace, job), "")
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &doc) != nil || len(doc.Phases) != 2 {
		t.Fatalf("read the job = %d, %v: %s, want two phases", status, err, body)
	}

	return doc
}

// waitForApproval reads the job until it leaves the state queued. The reconcile
// of the server moves a planned job with an open gate to awaiting-approval.
func waitForApproval(t *testing.T, env *e2e.Env, job string) approvalDoc {
	t.Helper()

	ctx, stop := context.WithTimeout(t.Context(), reconcileWait)
	defer stop()

	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	for {
		doc := readApproval(t, env, job)
		if doc.State != "queued" {
			return doc
		}

		select {
		case <-tick.C:
		case <-ctx.Done():
			return doc
		}
	}
}

// checkFilled checks the state of the job, and that the apply phase has one
// gate of two approvals with filled places.
func checkFilled(t *testing.T, doc *approvalDoc, state string, filled int) {
	t.Helper()

	gates := doc.Phases[1].Gates
	if doc.State != state || len(doc.Phases[0].Gates) != 0 || len(gates) != 1 ||
		gates[0].Approvals != 2 || gates[0].Filled != filled {
		t.Fatalf("job = %+v, want the state %s and one gate with %d of 2 approvals", doc, state, filled)
	}
}

// planBindingOf returns the plan binding of the stored plan, as JSON.
func planBindingOf(t *testing.T, doc *approvalDoc) string {
	t.Helper()

	plan := doc.Phases[0].Plan
	if plan == nil {
		t.Fatal("the plan phase has no plan")
	}

	sums := map[string]string{}
	for _, part := range plan.Parts {
		sums[part.Kind] = part.SHA256
	}

	return fmt.Sprintf(`{"plan":%q,"displaySha256":%q,"applySha256":%q,"stateVersion":%q}`,
		plan.ID, sums["plan-display"], sums["plan-apply"], plan.StateVersion)
}
