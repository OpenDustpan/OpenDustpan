//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/runner"
)

// jobPulumiProgram has a secret, so that the CLI asks the server to decrypt in a
// preview and to encrypt in an update.
const jobPulumiProgram = `name: ` + exportProject + `
runtime: yaml
description: a program of a job
config:
  secretValue:
    type: string
resources:
  res:
    type: pulumi:providers:pulumi
outputs:
  plain: ${secretValue}
  hidden:
    fn::secret: classified
`

// jobPulumiStack is the full name of the stack of the job.
const jobPulumiStack = e2e.Namespace + "/" + exportProject + "/" + exportOwn

// TestJobTokenRunsPulumi proves, for each version of the matrix and on each store,
// that the Pulumi CLI runs with a job token as its only credential. A plan phase
// previews and cannot update. After the apply decision, the same token updates and
// destroys. The token learns nothing about the person who started the job, who can
// read a second organization.
func TestJobTokenRunsPulumi(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	for _, version := range e2e.Pulumi().Versions() {
		cli, err := fetcher.Install(installCtx, e2e.Pulumi(), version)
		if err != nil {
			t.Fatalf("install Pulumi %s: %v", version, err)
		}

		for _, store := range stores {
			t.Run(version+"/"+string(store), func(t *testing.T) {
				t.Parallel()

				jobTokenRunsPulumi(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store), cli)
			})
		}
	}
}

// jobTokenRunsPulumi runs the CLI with the job token of the first step of a job.
func jobTokenRunsPulumi(t *testing.T, env *e2e.Env, cli e2e.Install) {
	t.Helper()

	ctx := t.Context()
	started := jobTokenOfAStack(t, env)

	jobTokenReadsOnlyItsUser(t, env, started)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Pulumi.yaml"), []byte(jobPulumiProgram), 0o600); err != nil {
		t.Fatalf("write the program: %v", err)
	}

	set, err := env.RunAs(
		ctx,
		cli,
		dir,
		nil,
		"config",
		"set",
		"--secret",
		"secretValue",
		"hunter",
		"-s",
		jobPulumiStack,
	)
	if err != nil || set.ExitCode != 0 {
		t.Fatalf("pulumi config set = %d, %v:\n%s", set.ExitCode, err, set.Stdout+set.Stderr)
	}

	extra := []string{"PULUMI_ACCESS_TOKEN=" + started.token}

	run := func(ok bool, args ...string) {
		t.Helper()

		result, err := env.RunAs(ctx, cli, dir, extra, append(args, "--non-interactive", "-s", jobPulumiStack)...)
		if err != nil || (result.ExitCode == 0) != ok {
			t.Fatalf("pulumi %s with the job token = %d, %v, want success %t:\n%s",
				args[0], result.ExitCode, err, ok, result.Stdout+result.Stderr)
		}
	}

	run(true, "preview")
	run(false, "up", "--yes", "--skip-preview")

	env.PassApplyOfJob(ctx, t, started.id)

	run(true, "up", "--yes")
	run(true, "destroy", "--yes")
}

// stackJob is a job on the stack jobPulumiStack and the job token of its first step.
type stackJob struct{ id, token string }

// jobTokenOfAStack starts a job on the stack jobPulumiStack. The starter creates a second
// organization and so has a grant on it.
func jobTokenOfAStack(t *testing.T, env *e2e.Env) stackJob {
	t.Helper()

	ctx := t.Context()

	status, answer, err := env.ServerAPIStatus(ctx, http.MethodPost, "/api/server/namespaces",
		`{"name":"`+e2e.Namespace+`","defaultPlacement":false}`)
	if err != nil || (status != http.StatusCreated && status != http.StatusConflict) {
		t.Fatalf("make the namespace = %d, %v: %s", status, err, answer)
	}

	env.SeedStarter(ctx, t, access.RoleNamespaceAdmin)
	env.CreateNamespace(ctx, t, "second-org")
	createStack(ctx, t, env, jobPulumiStack)

	started := startExportJob(ctx, t, env)

	// The fake runner never renews its claim. Keep the same token live
	// through all four CLI calls, even on a busy host.
	status, answer, err = env.APIStatus(ctx, http.MethodPatch,
		"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/runner-pools/"+jobsPool,
		`{"lease":`+strconv.FormatInt(runner.MaxLease.Milliseconds(), 10)+`}`)
	if err != nil || status != http.StatusOK {
		t.Fatalf("set the lease of the pool = %d, %v: %s", status, err, answer)
	}

	fake := env.JoinFakeRunner(ctx, t, e2e.Namespace, started.pool, "builder-1")

	work := fake.Poll(ctx, t, pollWait)
	if work == nil || work.Job != started.job {
		t.Fatalf("poll = %+v, want the phase of the job %s", work, started.job)
	}

	launcher := env.OpenSession(ctx, t, fake.Handoff(ctx, t, work.Operation))

	return stackJob{id: started.job, token: launcher.JobToken(ctx, t, launcher.Assignment.Steps[0].Name).Token}
}

// jobTokenReadsOnlyItsUser proves that the person sees both organizations, while the
// job token sees only the name of its job and the organization of its job.
func jobTokenReadsOnlyItsUser(t *testing.T, env *e2e.Env, started stackJob) {
	t.Helper()

	ctx := t.Context()

	status, person, err := env.APIStatus(ctx, http.MethodGet, "/api/user", "")
	if err != nil || status != http.StatusOK || !strings.Contains(person, "second-org") {
		t.Fatalf("GET /api/user of the person = %d, %v, want both organizations: %s", status, err, person)
	}

	want := `{"githubLogin":"` + started.id + `","name":"` + started.id + `","organizations":[{"githubLogin":"` +
		e2e.Namespace + `","name":"` + e2e.Namespace + `"}]}`

	status, body, err := env.APIStatusAs(ctx, started.token, http.MethodGet, "/api/user", "")
	if err != nil || status != http.StatusOK || strings.TrimSpace(body) != want {
		t.Fatalf("GET /api/user of the job token = %d, %v: %s, want %s", status, err, body, want)
	}

	// The person has no default organization, because two are readable.
	const defaultPath = "/api/user/organizations/default"

	status, person, err = env.APIStatus(ctx, http.MethodGet, defaultPath, "")
	if err != nil || status != http.StatusNotFound {
		t.Fatalf("GET %s of the person = %d, %v, want 404: %s", defaultPath, status, err, person)
	}

	status, body, err = env.APIStatusAs(ctx, started.token, http.MethodGet, defaultPath, "")
	if err != nil || status != http.StatusOK || !strings.Contains(body, `"GitHubLogin":"`+e2e.Namespace+`"`) {
		t.Fatalf("GET %s of the job token = %d, %v, want its organization: %s", defaultPath, status, err, body)
	}
}
