//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// labelsGuideUnit is the workspace of the jobs of the required labels steps.
const labelsGuideUnit = "labels-network"

// labelsGuideMissingPool is a pool ID with the shape of a pool ID that no pool
// has.
const labelsGuideMissingPool = "rp-doesnotexist0000000000"

// labelsGuideAgentBody is the body that the tool sends to create an agent
// token.
const labelsGuideAgentBody = `{"data":{"type":"authentication-tokens","attributes":{"description":"runner"}}}`

// labelsGuideShortPoll is the wait of a poll that must find no work.
const labelsGuideShortPoll = 2 * time.Second

// runnerPoolsAgentTokenSteps runs the commands of the TFE agent token section
// of docs/guides/runner-pools.md: a pool ID that does not exist gets 404, a
// caller without namespace:manage-runners on the namespace of the pool gets
// 403, and a caller with the grant gets the refusal that names the route that
// makes a join token.
func runnerPoolsAgentTokenSteps(ctx context.Context, t *testing.T, env *e2e.Env, poolID string) {
	t.Helper()

	agentPath := func(id string) string { return "/api/v2/agent-pools/" + id + "/authentication-tokens" }

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: runnerPoolsDocsAgent, Name: "agent token for an unknown pool", Method: http.MethodPost,
		Path: agentPath(labelsGuideMissingPool), Body: labelsGuideAgentBody, Want: http.StatusNotFound,
		Scheme: "", Check: tfeCodeCheck("runner.not-found"),
	})

	reader := runnersReaderToken(ctx, t, env)

	env.APIStep(ctx, t, reader, e2e.APIStepSpec{
		UserAgent: runnerPoolsDocsAgent, Name: "agent token without the grant", Method: http.MethodPost,
		Path: agentPath(poolID), Body: labelsGuideAgentBody, Want: http.StatusForbidden,
		Scheme: "", Check: func(body string) error {
			if strings.Contains(body, "runner.tfe-agent-token-refused") || strings.Contains(body, "join-tokens") {
				return fmt.Errorf("%w: a caller without the grant gets the refusal of the token: %s",
					errRunnerPoolsDocs, body)
			}

			return poolsGuideBodyHas(`"status":"403"`)(body)
		},
	})

	route := "POST /api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools/" + poolID + "/join-tokens"

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: runnerPoolsDocsAgent, Name: "agent token with the grant", Method: http.MethodPost,
		Path: agentPath(poolID), Body: labelsGuideAgentBody, Want: http.StatusForbidden,
		Scheme: "", Check: func(body string) error {
			if err := tfeCodeCheck("runner.tfe-agent-token-refused")(body); err != nil {
				return err
			}

			return poolsGuideBodyHas(route)(body)
		},
	})
}

// tfeCodeCheck returns a check of the code of a JSON:API error.
func tfeCodeCheck(code string) func(string) error {
	return poolsGuideBodyHas(`"code":"` + code + `"`)
}

// runnersReaderToken makes a person who holds namespace:read and
// namespace:read-runners on the namespace, and no namespace:manage-runners,
// and returns a personal token of that person.
func runnersReaderToken(ctx context.Context, t *testing.T, env *e2e.Env) string {
	t.Helper()

	var person e2ePrincipal

	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/principals",
		body: `{"subject":"` + e2e.SignInSubject("runners-reader") + `","kind":"person"}`,
		want: http.StatusCreated,
	}, &person)

	var role e2eRole

	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/roles",
		body: `{"name":"runners-reader","description":"read runners, no manage",` +
			`"actions":["namespace:read","namespace:read-runners"]}`,
		want: http.StatusCreated,
	}, &role)

	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/namespaces/" + e2e.Namespace + "/grants",
		body: `{"subject":"principal:` + person.ID + `","role":"` + role.ID + `"}`,
		want: http.StatusCreated,
	}, nil)

	return env.PersonalToken(ctx, t, person.ID, "runners-reader").Secret
}

// labelsGuideJob is the part of the job document that the required labels
// steps read.
type labelsGuideJob struct {
	ID             string            `json:"id"`
	State          string            `json:"state"`
	RequiredLabels map[string]string `json:"requiredLabels"`
	MissingLabels  map[string]string `json:"missingLabels"`
	LabelWait      *labelsGuideWait  `json:"labelWait"`
}

// labelsGuideWait is the label wait of a job document.
type labelsGuideWait struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

// decode reads body into j and checks the required labels gpu=a100.
func (j *labelsGuideJob) decode(body string) error {
	*j = labelsGuideJob{ID: "", State: "", RequiredLabels: nil, MissingLabels: nil, LabelWait: nil}

	if err := json.Unmarshal([]byte(body), j); err != nil {
		return fmt.Errorf("%w: job %s: %w", errRunnerPoolsDocs, body, err)
	}

	if j.ID == "" || !reflect.DeepEqual(j.RequiredLabels, map[string]string{"gpu": "a100"}) {
		return fmt.Errorf("%w: job %s, want an id and requiredLabels gpu=a100", errRunnerPoolsDocs, body)
	}

	return nil
}

// checkWaits checks a job that stays queued for the label gpu=a100.
func (j *labelsGuideJob) checkWaits(body string) error {
	if err := j.decode(body); err != nil {
		return err
	}

	const message = "job stays queued; no runner reports labels gpu=a100"

	if !j.waitsForRunner() || !reflect.DeepEqual(j.MissingLabels, map[string]string{"gpu": "a100"}) ||
		j.LabelWait == nil || j.LabelWait.State != "queued" || j.LabelWait.Reason != message {
		return fmt.Errorf("%w: job %s, want a wait for a runner with missingLabels gpu=a100 and the label wait",
			errRunnerPoolsDocs, body)
	}

	return nil
}

// checkMatched checks a queued job whose required labels a runner reports.
func (j *labelsGuideJob) checkMatched(body string) error {
	if err := j.decode(body); err != nil {
		return err
	}

	if !j.waitsForRunner() || len(j.MissingLabels) != 0 || j.LabelWait != nil {
		return fmt.Errorf("%w: job %s, want a wait for a runner with no missing label", errRunnerPoolsDocs, body)
	}

	return nil
}

// waitsForRunner reports whether the job waits for the claim of a runner: a
// job that no runner claimed is queued, or dispatched when it waits for a
// runner of its pool.
func (j *labelsGuideJob) waitsForRunner() bool {
	return j.State == "queued" || j.State == "dispatched"
}

// runnerPoolsLabelSteps runs the commands of the required labels section of
// docs/guides/runner-pools.md on the pool jobs: a job with a label that no
// runner holds stays queued and its read lists the label, a runner without the
// label gets no work, and a runner that joins with the label claims the job.
func runnerPoolsLabelSteps(ctx context.Context, t *testing.T, env *e2e.Env, poolID string) {
	t.Helper()

	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace

	step := func(name, method, path, body string, want int, check func(string) error) {
		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: runnerPoolsDocsAgent, Name: name, Method: method, Path: path, Body: body,
			Want: want, Scheme: "token", Check: check,
		})
	}

	// The job runs on a workspace. The guide starts a job on a unit that exists.
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: runnerPoolsDocsAgent, Name: "labels: create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + labelsGuideUnit + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: nil,
	})

	var job labelsGuideJob

	start := fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":"plan","pool":"jobs",`+
		`"location":{"repository":"acme/infra","ref":"main","directory":"net"},`+
		`"requiredLabels":{"gpu":"a100"},"reason":"needs a GPU"}`, labelsGuideUnit)

	step("start a job with required labels", http.MethodPost, base+"/jobs", start, http.StatusCreated, job.decode)

	if job.ID == "" {
		t.Fatal("the start of the job with required labels gave no job ID")
	}

	read := base + "/jobs/" + job.ID

	step("read a job that waits for a label", http.MethodGet, read, "", http.StatusOK, job.checkWaits)

	// A runner without the label gets no work, and the job stays queued.
	plain := env.JoinFakeRunner(ctx, t, e2e.Namespace, poolID, "plain-runner")
	if work := plain.Poll(ctx, t, labelsGuideShortPoll); work != nil {
		t.Errorf("poll of a runner without the label = job %s, want no work", work.Job)
	}

	step("read the job after a runner without the label polls", http.MethodGet, read, "", http.StatusOK,
		job.checkWaits)
	step("list the labels of the runners", http.MethodGet, base+"/runner-pools/jobs/runners", "", http.StatusOK,
		poolsGuideBodyHas(`"labels":{}`))

	// A runner that joins with the label claims the job.
	gpu := env.JoinFakeRunnerAs(ctx, t, e2e.RunnerJoin{
		Namespace: e2e.Namespace, Pool: poolID, Name: "gpu-runner",
		Labels: map[string]string{"gpu": "a100", "zone": "eu-1"}, Isolation: "",
	})

	step("read the job after a runner with the label joins", http.MethodGet, read, "", http.StatusOK,
		job.checkMatched)

	work := gpu.Poll(ctx, t, pollWait)
	if work == nil || work.Job != job.ID {
		t.Fatalf("poll of the runner with the label = %+v, want the phase of job %s", work, job.ID)
	}
}
