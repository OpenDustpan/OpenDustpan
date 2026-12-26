//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/job"
)

const (
	writeBackRepo = "acme-org/infra"
	// writeBackDir is the directory of the stack or workspace in the repository.
	writeBackDir = "live/app"
	// writeBackStack is the name of the stack in its project.
	writeBackStack = "prod"

	// The values of the edited key, in the order of the steps.
	writeBackFirst  = "size-of-the-first-commit"
	writeBackReview = "size-of-the-review-request"
	writeBackPush   = "size-of-the-direct-push"
	writeBackLost   = "size-that-the-git-host-refuses"

	reviewDelivery = "review-request"
	pushDelivery   = "direct-push"
)

// writeBackTool is what differs between the tools.
type writeBackTool struct {
	tool e2e.Tool
	// api is the name of the tool in the API.
	api string
	// unit is the name of the stack or workspace, and key the edited key.
	unit, key string
	// config is the file of the key in the directory of the code. text is its content,
	// with a verb for the value.
	config, text string
	// program is the file with the program, and code its content for a server.
	program string
	code    func(env *e2e.Env) string
	// create makes the stack or workspace.
	create func(t *testing.T, env *e2e.Env)
	// plan has the commands that show the plan of the code in the directory. The last
	// command prints it.
	plan [][]string
}

func writeBackTofu() writeBackTool {
	return writeBackTool{
		tool: e2e.OpenTofu(), api: "opentofu", unit: jobsUnit, key: "size",
		config: jobsUnit + ".auto.tfvars.json", text: "{\n  \"region\": \"north\",\n  \"size\": %q\n}\n",
		program: "main.tf",
		code: func(env *e2e.Env) string {
			return fmt.Sprintf("terraform {\n  cloud {\n    hostname     = %q\n    organization = %q\n"+
				"    workspaces {\n      name = %q\n    }\n  }\n}\n\n"+
				"variable \"region\" {\n  type = string\n}\n\nvariable \"size\" {\n  type = string\n}\n\n"+
				"resource \"terraform_data\" \"disk\" {\n  input = \"${var.region} ${var.size}\"\n}\n",
				env.Host(), e2e.Namespace, jobsUnit)
		},
		// The setup of the pool makes the workspace.
		create: func(*testing.T, *e2e.Env) {},
		plan: [][]string{
			{"init", "-input=false", "-no-color"},
			{"plan", "-input=false", "-no-color"},
		},
	}
}

func writeBackPulumi() writeBackTool {
	stack := e2e.Namespace + "/" + e2e.Project + "/" + writeBackStack

	return writeBackTool{
		tool: e2e.Pulumi(), api: "pulumi", unit: e2e.Project + "/" + writeBackStack, key: e2e.Project + ":size",
		config:  "Pulumi." + writeBackStack + ".yaml",
		text:    "config:\n  " + e2e.Project + ":region: north # near the users\n  " + e2e.Project + ":size: %s\n",
		program: "Pulumi.yaml",
		code: func(*e2e.Env) string {
			return "name: " + e2e.Project + "\nruntime: yaml\nconfig:\n  region:\n    type: string\n" +
				"  size:\n    type: string\noutputs:\n  disk: ${region} ${size}\n"
		},
		create: func(t *testing.T, env *e2e.Env) {
			t.Helper()
			createStack(t.Context(), t, env, stack)
		},
		plan: [][]string{{"preview", "--non-interactive", "--color=never", "--stack", stack}},
	}
}

// writeBackWorld is a server with a worker, and a stack or workspace whose code is in
// a repository of the fake Git host.
type writeBackWorld struct {
	env  *e2e.Env
	host *e2e.GitHostFake
	tool writeBackTool
	// connection and settings are the ID of the connection and the path of the settings.
	connection, settings string
	// version is the version of the settings.
	version int64
}

// writeBackDoc is the part of a job that the steps read.
type writeBackDoc struct {
	ID       string            `json:"id"`
	State    string            `json:"state"`
	Reason   string            `json:"reason"`
	Executor string            `json:"executor"`
	Delivery writeBackDelivery `json:"delivery"`
}

type writeBackDelivery struct {
	Commit        string `json:"commit"`
	Branch        string `json:"branch"`
	ReviewRequest string `json:"reviewRequest"`
}

// TestWriteBack edits a config value with the jobs API, with the worker of the
// server, a fake Git host, and each version of the CLIs of the matrix. It proves that
// the edit makes one commit with the trailer of the job, that the plan of the CLI
// shows the edit on the branch of the job, and on the main branch only after the
// merge, that the server tries again after an error of the Git host that can pass,
// and that an error that cannot pass fails the job with no second try.
func TestWriteBack(t *testing.T) {
	t.Parallel()

	if e2e.UseBinaryServer() {
		t.Skip("the fake Git host needs the in-process server")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	fetcher := sharedFetcher(t)

	for _, tool := range []writeBackTool{writeBackTofu(), writeBackPulumi()} {
		for _, label := range tool.tool.Versions() {
			t.Run(tool.tool.Name+" "+label, func(t *testing.T) {
				t.Parallel()

				ctx, cancel := context.WithTimeout(t.Context(), installLimit)
				defer cancel()

				cli, err := fetcher.Install(ctx, tool.tool, label)
				if err != nil {
					t.Fatalf("install %s %s: %v", tool.tool.Name, label, err)
				}

				for _, store := range stores {
					t.Run(string(store), func(t *testing.T) {
						t.Parallel()
						skipWithoutStore(t, store)

						w := newWriteBackWorld(t, cli, store, tool)
						w.opensReview(t)
						w.pushesAfterAnError(t)
						w.failsOnARefusal(t)
					})
				}
			})
		}
	}
}

func newWriteBackWorld(t *testing.T, cli e2e.Install, store e2e.Store, tool writeBackTool) *writeBackWorld {
	t.Helper()

	host := e2e.NewWriteBackHost(t)
	env := e2e.NewEnvWithGitHostAndCLI(t.Context(), t, cli, store, host)
	realRunSetup(t, env)
	tool.create(t, env)

	_, err := host.Events().AddRepo(writeBackRepo, map[string][]byte{
		path.Join(writeBackDir, tool.program): []byte(tool.code(env)),
		path.Join(writeBackDir, tool.config):  fmt.Appendf(nil, tool.text, writeBackFirst),
	})
	if err != nil {
		t.Fatalf("add the repository: %v", err)
	}

	scenario := newHostScenario(env, host)
	scenario.create = strings.Replace(scenario.create, `"push":false`, `"push":true`, 1)
	scenario.operatorRegisters(t)

	w := &writeBackWorld{
		env: env, host: host, tool: tool, connection: scenario.makeConnection(t).ID, settings: "", version: 0,
	}
	w.settings = "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/units/" + w.unitID(t) + "/settings"

	return w
}

// unitID returns the stable ID of the stack or workspace.
func (w *writeBackWorld) unitID(t *testing.T) string {
	t.Helper()

	status, body, err := w.env.APIStatus(t.Context(), http.MethodGet,
		"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/units", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list the units = %d, %v: %s", status, err, body)
	}

	var list unitListDoc
	if err = json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("decode the unit list: %v: %s", err, body)
	}

	for _, u := range list.Units {
		if u.Name == w.tool.unit {
			return u.UnitID
		}
	}

	t.Fatalf("the unit list has no %q: %s", w.tool.unit, body)

	return ""
}

// deliverWith stores the settings of the stack or workspace with the delivery.
func (w *writeBackWorld) deliverWith(t *testing.T, delivery string) {
	t.Helper()

	w.env.APIStepWithHeaders(t.Context(), t, e2e.APIStepSpec{
		UserAgent: unitSettingsAgent, Name: "write-back: set the delivery " + delivery, Method: http.MethodPut,
		Path: w.settings,
		Body: fmt.Sprintf(`{"codeLocation":{"connection":%q,"repository":%q,"ref":"main","directory":%q},`+
			`"writeBack":{"delivery":%q}}`, w.connection, writeBackRepo, writeBackDir, delivery),
		Want: http.StatusOK, Scheme: "token", Check: nil,
	}, map[string]string{"If-Match": strconv.Quote(strconv.FormatInt(w.version, 10))})

	w.version++
}

// edit starts a job that changes the key to value and returns its ID.
func (w *writeBackWorld) edit(t *testing.T, value string) string {
	t.Helper()

	var doc writeBackDoc

	w.env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "write-back: change a config value", Method: http.MethodPost, Path: jobsRoute,
		Body: fmt.Sprintf(`{"unit":{"tool":%q,"name":%q},"operation":"apply","reason":"e2e",`+
			`"edits":[{"path":%q,"keys":{%q:%q}}]}`,
			w.tool.api, w.tool.unit, w.tool.config, w.tool.key, value),
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error { return json.Unmarshal([]byte(body), &doc) },
	})

	if doc.ID == "" || doc.Executor != string(job.ExecutorWriteBack) {
		t.Fatalf("the start answered %+v, want a job of the executor %s", doc, job.ExecutorWriteBack)
	}

	return doc.ID
}

// wait reads the job until it has the state want.
func (w *writeBackWorld) wait(t *testing.T, id string, want job.State) writeBackDoc {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), realRunLimit)
	defer cancel()

	tick := time.NewTicker(realRunTick)
	defer tick.Stop()

	last := "not read"

	for {
		status, body, err := w.env.APIStatus(ctx, http.MethodGet, jobPath(e2e.Namespace, id), "")
		if ctx.Err() != nil {
			t.Fatalf("the job is %s after %v, want %s", last, realRunLimit, want)
		}

		if err != nil || status != http.StatusOK {
			t.Fatalf("read the job = %d, %v: %s", status, err, body)
		}

		var doc writeBackDoc
		if err = json.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatalf("decode the job: %v", err)
		}

		if doc.State == string(want) {
			return doc
		}

		if realRunEnded(doc.State) {
			t.Fatalf("the job ended %s (%s), want %s", doc.State, doc.Reason, want)
		}

		last = doc.State

		// The next read reports the end of the wait.
		select {
		case <-tick.C:
		case <-ctx.Done():
		}
	}
}

// head returns the ID of the commit at the head of main.
func (w *writeBackWorld) head(t *testing.T) string {
	t.Helper()

	c, err := w.host.Events().Head(writeBackRepo, "main")
	if err != nil {
		t.Fatalf("read the head: %v", err)
	}

	return c.ID
}

// wantCommit fails unless the head of branch is the one commit of the job on base,
// with the trailer of the job in its last paragraph, and with value as the only change.
func (w *writeBackWorld) wantCommit(t *testing.T, doc *writeBackDoc, branch, base, value string) {
	t.Helper()

	c, err := w.host.Events().Head(writeBackRepo, branch)
	if err != nil {
		t.Fatalf("read the head of %s: %v", branch, err)
	}

	if c.ID != doc.Delivery.Commit || c.Parent != base {
		t.Fatalf(
			"%s is at %s on %s, want the commit %s of the job on %s",
			branch,
			c.ID,
			c.Parent,
			doc.Delivery.Commit,
			base,
		)
	}

	trailer := job.TrailerJob + ": " + doc.ID
	last := c.Message[strings.LastIndex(c.Message, "\n\n")+1:]

	if !slices.Contains(strings.Split(last, "\n"), trailer) || strings.Count(c.Message, job.TrailerJob+":") != 1 ||
		strings.Contains(c.Message, value) {
		t.Fatalf("the message of the commit is %q, want the trailer %q one time and no value", c.Message, trailer)
	}

	files, before := w.files(t, branch), w.files(t, base)
	config := path.Join(writeBackDir, w.tool.config)

	if len(files) != len(before) {
		t.Fatalf("the commit has %d files, want %d", len(files), len(before))
	}

	for name, text := range before {
		if name != config && !bytes.Equal(files[name], text) {
			t.Fatalf("the commit changed %s", name)
		}
	}

	if got := string(files[config]); !w.onlyValue(got, value) {
		t.Fatalf("the commit has the config\n%s\nwant only %s changed to %s", got, w.tool.key, value)
	}
}

// onlyValue reports whether text is the config file with value. An edit can write the
// value with quotes.
func (w *writeBackWorld) onlyValue(text, value string) bool {
	return text == fmt.Sprintf(w.tool.text, value) ||
		text == strings.Replace(w.tool.text, "%s", strconv.Quote(value), 1)
}

func (w *writeBackWorld) files(t *testing.T, ref string) map[string][]byte {
	t.Helper()

	files, err := w.host.Events().Files(writeBackRepo, ref)
	if err != nil {
		t.Fatalf("read the files of %s: %v", ref, err)
	}

	return files
}

// wantPlan checks out ref, as a person or a runner does, and fails unless the plan of
// the CLI has value.
func (w *writeBackWorld) wantPlan(t *testing.T, ref, value string) {
	t.Helper()

	dir := t.TempDir()
	for name, text := range w.files(t, ref) {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatalf("make the directory of %s: %v", name, err)
		}

		w.env.WriteFile(t, file, string(text))
	}

	var out string

	for _, args := range w.tool.plan {
		res, err := w.env.RunIn(t.Context(), filepath.Join(dir, writeBackDir), nil, "", args...)
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("%s on %s = %d, %v:\n%s\n%s", args[0], ref, res.ExitCode, err, res.Stdout, res.Stderr)
		}

		out = res.Stdout
	}

	for _, v := range []string{writeBackFirst, writeBackReview, writeBackPush, writeBackLost} {
		if strings.Contains(out, "north "+v) != (v == value) {
			t.Fatalf("the plan of %s does not show %s alone:\n%s", ref, value, out)
		}
	}
}

// opensReview proves the default delivery: a commit on a new branch and a pull
// request. The main branch has the edit only after the merge.
func (w *writeBackWorld) opensReview(t *testing.T) {
	t.Helper()

	w.deliverWith(t, reviewDelivery)

	base := w.head(t)
	doc := w.wait(t, w.edit(t, writeBackReview), job.StateAwaitingState)

	if doc.Delivery.Branch != "dustpan/"+doc.ID || w.head(t) != base {
		t.Fatalf(
			"the delivery is %+v and main is at %s, want a new branch and main at %s",
			doc.Delivery,
			w.head(t),
			base,
		)
	}

	w.wantCommit(t, &doc, doc.Delivery.Branch, base, writeBackReview)
	w.wantPlan(t, "main", writeBackFirst)
	w.wantPlan(t, doc.Delivery.Branch, writeBackReview)

	number, err := strconv.Atoi(path.Base(doc.Delivery.ReviewRequest))
	if err != nil {
		t.Fatalf("the review request %q has no number: %v", doc.Delivery.ReviewRequest, err)
	}

	if err = w.host.Events().MergePull(writeBackRepo, number); err != nil {
		t.Fatalf("merge the pull request: %v", err)
	}

	w.wantPlan(t, "main", writeBackReview)
}

// pushesAfterAnError proves that the server tries the commit again after an answer
// 503 of the Git host, and makes one commit.
func (w *writeBackWorld) pushesAfterAnError(t *testing.T) {
	t.Helper()

	w.deliverWith(t, pushDelivery)

	base := w.head(t)
	w.host.Events().ResetRequests()
	w.host.Events().BusyCommits(1)

	doc := w.wait(t, w.edit(t, writeBackPush), job.StateAwaitingState)

	w.wantCommit(t, &doc, "main", base, writeBackPush)
	w.wantTries(t, http.StatusServiceUnavailable, http.StatusOK)
	w.wantPlan(t, "main", writeBackPush)

	if doc.Delivery.ReviewRequest != "" {
		t.Fatalf("a direct push opened the review request %s", doc.Delivery.ReviewRequest)
	}
}

// failsOnARefusal proves that a job fails when a rule of the branch refuses its
// commit, with one try and no change of the branch.
func (w *writeBackWorld) failsOnARefusal(t *testing.T) {
	t.Helper()

	base := w.head(t)
	w.host.Events().ResetRequests()

	if err := w.host.Events().Protect(writeBackRepo, "main"); err != nil {
		t.Fatalf("protect main: %v", err)
	}

	doc := w.wait(t, w.edit(t, writeBackLost), job.StateFailed)

	if !strings.Contains(doc.Reason, "the Git host refused the write") || doc.Delivery.Commit != "" {
		t.Fatalf("the job is %+v, want the refusal as the reason and no commit", doc)
	}

	w.wantTries(t, http.StatusOK)

	if got := w.head(t); got != base {
		t.Fatalf("main is at %s, want %s", got, base)
	}
}

// wantTries fails unless the Git host answered the commit calls since the last reset
// with these statuses. GitHub answers a refused commit with 200 and an error.
func (w *writeBackWorld) wantTries(t *testing.T, want ...int) {
	t.Helper()

	var got []int

	for _, r := range w.host.Events().Requests() {
		if strings.Contains(string(r.Body), "createCommitOnBranch") {
			got = append(got, r.Status)
		}
	}

	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the Git host answered the commits with %v, want %v", got, want)
	}
}
