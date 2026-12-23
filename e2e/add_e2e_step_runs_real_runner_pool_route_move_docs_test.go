//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// runnerPoolsDocsAgent is the User-Agent of the requests of the runner pools
// guide.
const runnerPoolsDocsAgent = "opendustpan-e2e-runner-pools-docs"

var errRunnerPoolsDocs = errors.New("runner pools guide")

// TestRunnerPoolsGuideCommands checks the API examples of docs/guides/runner-pools.md
// against a server of each store: make a pool, list the pools, make, list and
// revoke a join token, list the runners of a pool, drain a runner and retire it,
// start a job with required labels and read why it stays queued, join a runner
// with the label that claims the job, and send the refused TFE agent token
// requests.
func TestRunnerPoolsGuideCommands(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)

			runnerPoolsGuideScenario(t.Context(), t, env)
		})
	}
}

func runnerPoolsGuideScenario(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	commands, err := e2e.CollectCommands(repoRoot(t), []string{"docs/guides/runner-pools.md"})
	if err != nil {
		t.Fatal(err)
	}

	g := poolGuide{env: env, commands: commands, personal: poolOperatorToken(ctx, t, env), secrets: nil, runner: ""}
	pool := g.makePool(ctx, t)
	unused := g.issue(ctx, t, pool)
	g.checkTokens(ctx, t, unused, "unused")
	g.call(ctx, t, poolGuideRequest{
		index: -1, method: http.MethodPost, route: guideTokens + "/" + unused.ID + "/revoke",
		data: "", want: http.StatusNoContent,
	}, nil)
	g.checkTokens(ctx, t, unused, "revoked")

	labels := map[string]string{"gpu": "a100"}
	join := e2e.RunnerJoin{Namespace: e2e.Namespace, Pool: pool, Name: "docs-runner", Labels: labels, Isolation: ""}
	rn := env.JoinWithToken(ctx, t, join, g.issue(ctx, t, pool).Token)
	g.runner = rn.ID()
	g.checkRunner(ctx, t, join, "online")
	g.call(ctx, t, poolGuideRequest{
		index: 5, method: http.MethodPost, route: "/runners/$runner/drain",
		data: "", want: http.StatusNoContent,
	}, nil)
	g.checkRunner(ctx, t, join, "draining")
	g.call(ctx, t, poolGuideRequest{
		index: 6, method: http.MethodPost, route: "/runners/$runner/retire",
		data: "", want: http.StatusNoContent,
	}, nil)
	var retired struct {
		Runners []poolsGuideRunner `json:"runners"`
	}
	g.call(ctx, t, poolGuideRequest{
		index: 4, method: http.MethodGet, route: "/runner-pools/jobs/runners",
		data: "", want: http.StatusOK,
	}, &retired)
	if retired.Runners == nil || len(retired.Runners) != 0 {
		t.Fatal("expected empty runner list after retirement")
	}

	runnerPoolsLabelSteps(ctx, t, env, pool)
	runnerPoolsAgentTokenSteps(ctx, t, env, pool)
}

func poolOperatorToken(ctx context.Context, t *testing.T, env *e2e.Env) string {
	t.Helper()

	var role e2eRole
	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/roles",
		body: `{"name":"pool-operator","description":"manage runners",` +
			`"actions":["namespace:read","namespace:read-runners","namespace:manage-runners"]}`,
		want: http.StatusCreated,
	}, &role)

	return changeOrderPerson(ctx, t, env, personGrants{name: "pool-operator", role: role.ID, unitRole: ""})
}

const guideTokens = "/runner-pools/jobs/join-tokens"

type poolGuide struct {
	env      *e2e.Env
	commands []e2e.DocsCommand
	personal string
	secrets  []string
	runner   string
}

type poolGuideRequest struct {
	index               int
	method, route, data string
	want                int
}

// Match complete blocks before substituting the local host and runner ID.
// List and revoke are prose instructions (index -1). Never execute guide text.
func (g *poolGuide) call(ctx context.Context, t *testing.T, req poolGuideRequest, out any) {
	t.Helper()

	path := "/api/dustpan/v1/namespaces/" + e2e.Namespace + req.route
	url := "https://dustpan.example.com" + path
	if strings.Contains(req.route, "$runner") {
		url = `"` + url + `"`
	}

	cmd := exec.CommandContext(ctx, "curl", "-q", "-sS")
	block := `printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS`
	if req.method == http.MethodPost {
		cmd.Args = append(cmd.Args, "-X", req.method)
		block += " -X " + req.method
	}

	block += " " + url + " \\\n  " + "-H @-"
	cmd.Args = append(cmd.Args, g.env.URL+strings.ReplaceAll(path, "$runner", g.runner), "-H", "@-")
	cmd.Stdin = strings.NewReader("Authorization: Bearer " + g.personal + "\n")
	cmd.Env = []string{"CURL_CA_BUNDLE=" + g.env.CABundle()}
	if req.data != "" {
		block += " \\\n  -d '" + req.data + "'"
		cmd.Args = append(cmd.Args, "-d", req.data)
	}
	if req.index >= 0 && (req.index >= len(g.commands) || strings.TrimSpace(g.commands[req.index].Text()) != block) {
		t.Fatalf("runner pools block %d differs from tested command", req.index+1)
	}

	cmd.Args = append(cmd.Args, "-w", "%{http_code}")
	raw, err := cmd.Output()
	if err != nil || len(raw) < 3 {
		t.Fatalf("runner pools curl failed: %v", err)
	}
	body, status := raw[:len(raw)-3], raw[len(raw)-3:]
	if string(status) != strconv.Itoa(req.want) {
		t.Fatalf("%s %s: got %s, want %d", req.method, req.route, status, req.want)
	}
	g.checkResponse(t, body, out)
}

func (g *poolGuide) checkResponse(t *testing.T, body []byte, out any) {
	t.Helper()

	if bytes.Contains(body, []byte(g.personal)) {
		t.Fatal("response repeats personal token")
	}
	for _, secret := range g.secrets {
		if bytes.Contains(body, []byte(secret)) {
			t.Fatal("response repeats join secret")
		}
	}
	if out == nil {
		if len(body) != 0 {
			t.Fatal("unexpected response body")
		}
		return
	}
	if err := json.Unmarshal(body, out); err != nil {
		t.Fatal("invalid runner pools response")
	}
	if tok, ok := out.(*poolsGuideToken); ok && bytes.Count(body, []byte(tok.Token)) != 1 {
		t.Fatal("expected the join secret only once in the issue response")
	}
}

type guidePool struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Purpose     string `json:"purpose"`
	PodCheck    string `json:"podCheck"`
	Lease       int    `json:"lease"`
	Concurrency int    `json:"concurrency"`
}

func (g *poolGuide) makePool(ctx context.Context, t *testing.T) string {
	t.Helper()

	var pool guidePool
	g.call(ctx, t, poolGuideRequest{
		index: 0, method: http.MethodPost, route: "/runner-pools",
		data: `{"name":"jobs","purpose":"jobs"}`, want: http.StatusCreated,
	}, &pool)
	if pool.ID == "" || pool.Name != "jobs" || pool.Purpose != "jobs" ||
		pool.Lease != 90000 || pool.Concurrency != 1 || pool.PodCheck != "designed" {
		t.Fatal("wrong jobs pool identity or defaults")
	}

	var list struct {
		Pools []guidePool `json:"pools"`
	}
	g.call(ctx, t, poolGuideRequest{
		index: 2, method: http.MethodGet, route: "/runner-pools",
		data: "", want: http.StatusOK,
	}, &list)
	if len(list.Pools) != 1 || list.Pools[0] != pool {
		t.Fatal("pool list differs from created pool")
	}
	return pool.ID
}

type poolsGuideToken struct {
	ID        string    `json:"id"`
	Pool      string    `json:"pool"`
	Token     string    `json:"token"`
	Command   string    `json:"command"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	RevokedAt time.Time `json:"revokedAt"`
}

func (g *poolGuide) issue(ctx context.Context, t *testing.T, pool string) poolsGuideToken {
	t.Helper()

	var tok poolsGuideToken
	g.call(ctx, t, poolGuideRequest{
		index: 3, method: http.MethodPost, route: guideTokens,
		data: "", want: http.StatusCreated,
	}, &tok)
	want := "dustpan-runner join --server " + g.env.URL + " --pool " + pool + " --name <name> --token-stdin"
	if tok.ID == "" || tok.Pool != pool || tok.Token == "" || tok.Command != want ||
		tok.ExpiresAt.Sub(tok.CreatedAt) != time.Hour {
		t.Fatal("wrong join token identity, command or lifetime")
	}
	g.secrets = append(g.secrets, tok.Token)
	return tok
}

func (g *poolGuide) checkTokens(ctx context.Context, t *testing.T, made poolsGuideToken, state string) {
	t.Helper()

	var list struct {
		JoinTokens []poolsGuideToken `json:"joinTokens"`
	}
	g.call(ctx, t, poolGuideRequest{
		index: -1, method: http.MethodGet, route: guideTokens,
		data: "", want: http.StatusOK,
	}, &list)
	if len(list.JoinTokens) != 1 || list.JoinTokens[0].RevokedAt.IsZero() != (state == "unused") {
		t.Fatalf("expected one %s join token", state)
	}
	made.RevokedAt = list.JoinTokens[0].RevokedAt
	made.Token, made.Command = "", ""
	if list.JoinTokens[0] != made {
		t.Fatal("expected only metadata for issued join token")
	}
}

type poolsGuideRunner struct {
	ID            string            `json:"id"`
	Pool          string            `json:"pool"`
	Name          string            `json:"name"`
	Status        string            `json:"status"`
	KeyIdentifier string            `json:"keyIdentifier"`
	Draining      *bool             `json:"draining"`
	Labels        map[string]string `json:"labels"`
}

func (g *poolGuide) checkRunner(ctx context.Context, t *testing.T, join e2e.RunnerJoin, status string) {
	t.Helper()

	var list struct {
		Runners []poolsGuideRunner `json:"runners"`
	}
	g.call(ctx, t, poolGuideRequest{
		index: 4, method: http.MethodGet, route: "/runner-pools/jobs/runners",
		data: "", want: http.StatusOK,
	}, &list)
	if len(list.Runners) != 1 {
		t.Fatal("expected one joined runner")
	}
	r := list.Runners[0]
	if r.ID != g.runner || r.Pool != join.Pool || r.Name != join.Name ||
		!maps.Equal(r.Labels, join.Labels) || r.KeyIdentifier == "" {
		t.Fatal("wrong runner identity, labels or key identifier")
	}
	if r.Status != status || r.Draining == nil || *r.Draining != (status == "draining") {
		t.Fatalf("expected %s runner and matching draining flag", status)
	}
}

// poolsGuideBodyHas answers a check that wants the text in the body.
func poolsGuideBodyHas(want string) func(string) error {
	return func(body string) error {
		if !strings.Contains(body, want) {
			return fmt.Errorf("%w: body %s, want %s", errRunnerPoolsDocs, body, want)
		}

		return nil
	}
}
