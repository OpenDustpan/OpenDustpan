//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

const operatorPage = "docs/guides/runner-operator-guide.md"

func TestDocsRunnerGuideCommands(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	page, err := os.ReadFile("../" + operatorPage)
	if err != nil {
		t.Fatal(err)
	}
	commands, err := e2e.CollectCommands(root, []string{operatorPage})
	if err != nil {
		t.Fatal(err)
	}
	if len(commands) != 9 {
		t.Fatalf("got %d operator commands, want 9", len(commands))
	}
	for scenario, want := range map[string][]string{
		"expired-token-renew":         {"token-expired", "POST /runner-pools/ci/join-tokens", "revoke an unused token"},
		"wrong-scope-no-claims":       {"poolID", "GET /runner-pools", "select the pool in that namespace"},
		"drain-lets-claim-finish":     {"finishedAt", "no new", "finish its current work"},
		"secret-not-in-shell-history": {"standard input", "private directory", "0600", "body of `POST /runner/v1/join`"},
		"token-used-help":             {"token-used", "revoked it", "POST /runner-pools/ci/join-tokens"},
		"not-found-help":              {"runner.not-found", "GET /runner-pools"},
		"retired-help":                {"retired", "Retirement is final", "GET /runner-pools/ci/runners"},
	} {
		for _, word := range want {
			if !strings.Contains(string(page), word) {
				t.Errorf("%s: missing %s", scenario, word)
			}
		}
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			g := operatorGuide{
				server:   e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store),
				dir:      t.TempDir(),
				commands: commands,
				ids:      map[string]string{},
			}
			writeErr := os.WriteFile(
				filepath.Join(g.dir, "access.header"),
				[]byte("Authorization: Bearer "+g.server.TokenA()+"\n"),
				0o600,
			)
			if writeErr != nil {
				t.Fatal(writeErr)
			}
			g.run(t)
		})
	}
}

type operatorGuide struct {
	server   *e2e.Env
	dir      string
	ids      map[string]string
	commands []e2e.DocsCommand
}

const operatorBase = "/api/dustpan/v1/namespaces/acme"

// Compare the whole block before substituting fixture IDs. Only the expected
// curl arguments can run. No shell evaluates text from the guide.
func (g operatorGuide) call(t *testing.T, index int, route string, opts ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "curl", "-q", "-fsS", "-H", "@access.header")
	cmd.Args = append(cmd.Args, opts...)
	want := strings.Join(cmd.Args, " ") + ` "$api` + route + `"`
	if strings.TrimSpace(g.commands[index].Text()) != want {
		t.Fatalf("operator block %d differs from the tested command", index+1)
	}
	for i, arg := range cmd.Args {
		cmd.Args[i] = strings.Trim(arg, "'")
	}
	url := g.server.URL + operatorBase + route
	for key, id := range g.ids {
		url = strings.ReplaceAll(url, "$"+key, id)
	}
	// The executable and options are constants. The final argument starts with
	// the test server URL. No fixture value can become a curl option.
	cmd.Args = append(cmd.Args, url)
	cmd.Dir = g.dir
	cmd.Env = []string{"CURL_CA_BUNDLE=" + g.server.CABundle()}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("operator block %d: %v", index+1, err)
	}
	return out
}

func (g operatorGuide) issue(t *testing.T) poolsGuideToken {
	t.Helper()
	g.call(t, 1, "/runner-pools/ci/join-tokens", "-X", "POST", "-o", "join.json")
	path := filepath.Join(g.dir, "join.json")
	dir, err := os.OpenRoot(g.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := dir.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	data, err := dir.ReadFile("join.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	var token poolsGuideToken
	if json.Unmarshal(data, &token) != nil || token.ID == "" || token.Token == "" {
		t.Fatal("missing join token or ID")
	}
	return token
}

func (g operatorGuide) run(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	var pool poolsGuideRunner
	body := g.call(t, 0, "/runner-pools", "-d", `'{"name":"ci","purpose":"jobs"}'`)
	if json.Unmarshal(body, &pool) != nil || pool.ID == "" {
		t.Fatal("missing pool ID")
	}
	g.ids["token_id"] = g.issue(t).ID
	g.call(t, 8, "/runner-pools/ci/join-tokens/$token_id/revoke", "-X", "POST")
	fresh := g.issue(t)
	rn := g.server.JoinWithToken(
		ctx,
		t,
		e2e.RunnerJoin{Namespace: e2e.Namespace, Pool: pool.ID, Name: "builder-1", Labels: nil, Isolation: ""},
		fresh.Token,
	)
	g.ids["runner"] = rn.ID()
	if !strings.Contains(string(g.call(t, 2, "/runner-pools")), pool.ID) {
		t.Fatal("pool missing in namespace")
	}
	if !strings.Contains(string(g.call(t, 3, "/runner-pools/ci/runners")), rn.ID()) {
		t.Fatal("runner missing in pool")
	}
	g.drain(t, rn, pool.ID)
}

func (g operatorGuide) drain(t *testing.T, rn *e2e.FakeRunner, poolID string) {
	t.Helper()
	ctx := t.Context()
	createJobsWorkspace(t, g.server)
	g.ids["job"] = startsAJob(ctx, t, g.server).ID
	work := rn.Poll(ctx, t, pollWait)
	if work == nil || work.Job != g.ids["job"] {
		t.Fatal("runner did not claim the plan")
	}
	handoff := rn.Handoff(ctx, t, work.Operation)
	run := launched{env: g.server, job: work.Job, handoff: handoff, launcher: g.server.OpenSession(ctx, t, handoff)}
	g.call(t, 6, "/runners/$runner/drain", "-X", "POST")
	if !strings.Contains(string(g.call(t, 3, "/runner-pools/ci/runners")), `"draining":true`) {
		t.Fatal("runner did not drain")
	}
	run.streamsWhileTheStepRuns(ctx, t, run.launcher.Assignment.Steps[0].Name, []byte("first\n"), []byte("second\n"))
	job := string(g.call(t, 4, "/jobs/$job"))
	for _, want := range []string{poolID, `"claims":1`, `"finishedAt"`} {
		if !strings.Contains(job, want) {
			t.Errorf("job lacks %s", want)
		}
	}
	if !strings.Contains(string(g.call(t, 5, "/jobs/$job/logs/plan")), "second") {
		t.Fatal("plan log missing")
	}
	g.call(t, 7, "/runners/$runner/retire", "-X", "POST")
	if strings.Contains(string(g.call(t, 3, "/runner-pools/ci/runners")), rn.ID()) {
		t.Fatal("retired runner in list")
	}
	resp := rn.PollResponse(ctx, t)
	if resp.Status != http.StatusForbidden ||
		!strings.Contains(string(resp.Body), `"retired"`) {
		t.Fatalf("poll after retirement: %d, want 403 retired", resp.Status)
	}
}
