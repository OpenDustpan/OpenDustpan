//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/access"
)

const (
	writeBackAgent = "opendustpan-e2e-write-back"
	writeBackRepo  = "acme-org/infra"
	writeBackDir   = "net/"
	writeBackLimit = 2 * time.Minute
	writeBackTick  = 100 * time.Millisecond
	writeBackUnits = "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/units"
)

// writeBackTool is what differs between the tools.
type writeBackTool struct {
	tool e2e.Tool
	// apiName is the name of the tool in a start request.
	apiName string
	// unit is the name of the stack or workspace, and file its config file.
	unit, file string
	// key is the config key that the edits change.
	key string
	// content is the config file with the value small, and a second key that no edit names.
	content string
	// project writes the program and makes the stack or workspace.
	project func(t *testing.T, env *e2e.Env)
	// plan and apply are the arguments of the CLI.
	plan, apply []string
	// reportsCommit is true when the CLI reports the commit of its checkout.
	reportsCommit bool
}

func writeBackTofu() writeBackTool {
	return writeBackTool{
		tool: e2e.OpenTofu(), apiName: "opentofu", unit: e2e.Workspace, file: e2e.Workspace + ".auto.tfvars.json",
		key: "size", content: "{\n  \"region\": \"north\",\n  \"size\": \"small\"\n}\n",
		project: func(t *testing.T, env *e2e.Env) {
			t.Helper()

			env.WriteFile(t, filepath.Join(env.ProjectDir(), "main.tf"), fmt.Sprintf(`terraform {
  cloud {
    hostname     = %q
    organization = %q
    workspaces {
      name = %q
    }
  }
}

variable "region" {
  type = string
}

variable "size" {
  type = string
}

output "size" {
  value = var.size
}
`, env.Host(), e2e.Namespace, e2e.Workspace))
			env.Step(t.Context(), t, step("write-back: init", nil, "init", "-input=false", "-no-color"))
		},
		plan:          []string{"plan", "-input=false", "-no-color"},
		apply:         []string{"apply", "-input=false", "-auto-approve", "-no-color"},
		reportsCommit: false,
	}
}

func writeBackPulumi() writeBackTool {
	const stack = "writeback"

	qualified := e2e.Namespace + "/" + e2e.Project + "/" + stack

	return writeBackTool{
		tool: e2e.Pulumi(), apiName: "pulumi", unit: e2e.Project + "/" + stack, file: "Pulumi." + stack + ".yaml",
		key: e2e.Project + ":size", content: "config:\n  " + e2e.Project + ":region: north # near the users\n  " +
			e2e.Project + ":size: \"small\"\n",
		project: func(t *testing.T, env *e2e.Env) {
			t.Helper()

			env.WritePulumiProject(t, "name: "+e2e.Project+"\nruntime: yaml\n"+
				"config:\n  region:\n    type: string\n  size:\n    type: string\noutputs:\n  size: ${size}\n")
			env.Step(t.Context(), t, step("write-back: stack init", nil, "stack", "init", qualified, "--no-select"))
		},
		plan:          []string{"preview", "--non-interactive", "--diff", "--stack", qualified},
		apply:         []string{"up", "--yes", "--non-interactive", "--skip-preview", "--stack", qualified},
		reportsCommit: true,
	}
}

// TestWriteBack changes a config value of a stack and of a workspace through the API,
// with the real server on each store and a fake GitHub. An edit opens a pull request. The
// plan of the real CLI after the merge shows the new value, and its apply ends the job.
// With the option, an edit goes to the branch directly, also when GitHub answers 503 to the
// first push. A push whose answer gets lost makes one commit. A refusal of GitHub fails the
// job.
func TestWriteBack(t *testing.T) {
	t.Parallel()

	if e2e.UseBinaryServer() {
		t.Skip("the Git host steps run against the in-process server")
	}

	fetcher := sharedFetcher(t)

	for _, tool := range []writeBackTool{writeBackTofu(), writeBackPulumi()} {
		for _, label := range tool.tool.Versions() {
			t.Run(tool.apiName+"/"+label, func(t *testing.T) {
				t.Parallel()

				ctx, cancel := context.WithTimeout(t.Context(), installLimit)
				defer cancel()

				cli, err := fetcher.Install(ctx, tool.tool, label)
				if err != nil {
					t.Fatalf("install %s %s: %v", tool.tool.Name, label, err)
				}

				writeBackOnEachStore(t, tool, cli)
			})
		}
	}
}

func writeBackOnEachStore(t *testing.T, tool writeBackTool, cli e2e.Install) {
	t.Helper()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			runWriteBack(t, tool, cli, store)
		})
	}
}

// writeBackScenario holds what the steps share.
type writeBackScenario struct {
	writeBackTool

	host     hostScenario
	nextEdit time.Time
	unitID   string
	conn     string
	hookID   string
}

func runWriteBack(t *testing.T, tool writeBackTool, cli e2e.Install, store e2e.Store) {
	t.Helper()

	ctx := t.Context()
	fake := e2e.NewWritableGitHostFake(t)
	env := e2e.NewEnvWithGitHostAndCLI(ctx, t, cli, store, fake)

	checkReady(ctx, t, env)
	env.EnsureStarter(ctx, t, access.RoleNamespaceAdmin)

	files := map[string][]byte{
		writeBackDir + tool.file:  []byte(tool.content),
		writeBackDir + "notes.md": []byte("The size is small.\n"),
	}
	if _, err := fake.Events().AddRepo(writeBackRepo, files); err != nil {
		t.Fatalf("add the repository: %v", err)
	}

	s := &writeBackScenario{
		writeBackTool: tool,
		host: hostScenario{
			env: env, fake: fake, answers: nil, app: "/api/dustpan/v1/git-host-apps/github",
			assign: "/api/dustpan/v1/git-host-installations/" + e2e.GitHostInstallationID,
			conns:  "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/git-host-connections", create: "",
		},
		nextEdit: time.Time{}, unitID: "", conn: "", hookID: "",
	}

	s.checkout(t, "main")
	s.project(t, env)
	s.deploys(t)
	s.operatorConnects(t)
	s.settings(t, 0, "")

	s.editThroughReview(t)
	s.closeRejects(t)

	s.settings(t, 1, "direct-push")
	s.editDirectly(t)
	s.lostAnswerMakesOneCommit(t)
	s.refusalFailsTheJob(t)
}

// checkout copies the config file at ref from the repository into the project, as a
// checkout does. The Git directory has only the ID of the commit, which the Pulumi CLI
// reports to the server.
func (s *writeBackScenario) checkout(t *testing.T, ref string) {
	t.Helper()

	content, err := s.host.fake.Events().File(writeBackRepo, ref, writeBackDir+s.file)
	if err != nil {
		t.Fatalf("read the config file at %s: %v", ref, err)
	}

	head, err := s.host.fake.Events().Head(writeBackRepo, ref)
	if err != nil {
		t.Fatalf("read the head of %s: %v", ref, err)
	}

	dir := s.host.env.ProjectDir()
	s.host.env.WriteFile(t, filepath.Join(dir, s.file), string(content))

	for _, name := range []string{"objects", "refs"} {
		if err = os.MkdirAll(filepath.Join(dir, ".git", name), 0o700); err != nil {
			t.Fatalf("make the Git directory: %v", err)
		}
	}

	s.host.env.WriteFile(t, filepath.Join(dir, ".git", "HEAD"), head.ID+"\n")
	s.host.env.WriteFile(t, filepath.Join(dir, ".git", "config"), "[core]\n\trepositoryformatversion = 0\n")
}

func (s *writeBackScenario) deploys(t *testing.T) {
	t.Helper()

	s.host.env.Step(t.Context(), t, step("write-back: apply", nil, s.apply...))

	// GitHub reports commit and merge times in whole seconds. A final version
	// at or after that time closes the job, even on a late delivery (ADR 100).
	// Keep the next edit out of the second of this apply so that its state
	// cannot close the next job.
	s.nextEdit = s.host.fake.Events().CurrentTime().Truncate(time.Second).Add(time.Second)
}

// planShows checks out main and proves that the plan of the CLI has the value.
func (s *writeBackScenario) planShows(t *testing.T, value string) {
	t.Helper()

	s.checkout(t, "main")
	s.host.env.Step(t.Context(), t, step("write-back: the plan shows "+value, func(r e2e.Result) error {
		if !strings.Contains(r.Stdout, value) {
			return fmt.Errorf("%w: the plan does not show %q:\n%s", errJobDoc, value, r.Stdout)
		}

		return nil
	}, s.plan...))
}

// post makes an object and decodes the answer into out. It returns the answer.
func (s *writeBackScenario) post(t *testing.T, name, path, body string, out any) string {
	t.Helper()

	return s.send(t, e2e.APIStepSpec{
		UserAgent: writeBackAgent, Name: "write-back: " + name, Method: http.MethodPost, Path: path, Body: body,
		Want: http.StatusCreated, Scheme: "token", Check: nil,
	}, out)
}

// send makes the request and decodes the answer into out. It returns the answer.
func (s *writeBackScenario) send(t *testing.T, spec e2e.APIStepSpec, out any) string {
	t.Helper()

	var got string

	spec.Check = func(answer string) error {
		got = answer

		return json.Unmarshal([]byte(answer), out)
	}
	s.host.env.APIStepWithHeaders(t.Context(), t, spec, nil)

	return got
}
