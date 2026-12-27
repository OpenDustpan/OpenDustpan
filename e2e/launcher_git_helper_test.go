//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// gitHelperShim asks real git for a credential of five addresses in the step
// init, and writes for each one whether git got a password. It never writes the
// password. The last request turns the path of the request off. %[1]s is the
// directory of the test, %[2]s the host of the fake Git host.
const gitHelperShim = `#!/bin/sh
[ "$1" = init ] || exit 0
export GIT_CONFIG_GLOBAL="%[1]s/gitconfig" GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 GIT_ASKPASS=
ask() {
	label="$1"; path="$2"; shift 2
	if printf 'url=https://%[2]s/%%s\n\n' "$path" | git "$@" credential fill 2>>"%[1]s/messages" | grep -q '^password=.'; then
		echo "$label=credential" >> "%[1]s/result"
	else
		echo "$label=none" >> "%[1]s/result"
	fi
}
ask own acme-org/infra.git
ask lfs acme-org/infra.git/info/lfs
ask other acme-org/other.git
ask parent acme-org/infra.git/%%2e%%2e/other.git
ask nopath acme-org/infra.git -c credential.https://%[2]s.useHttpPath=false
`

// TestLauncherGitHelperRepository drives real git, the real launcher binary and
// the server on a job with a code location on the fake Git host. The host has a
// second repository of the same connection. Git gets the credential for the
// repository of the job only. Each other request gets nothing, and the audit log
// of the namespace holds a denied entry for it.
func TestLauncherGitHelperRepository(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher runs steps on Linux only")
	}

	if e2e.UseBinaryServer() {
		t.Skip("the Git host steps run against the in-process server")
	}

	if !onMemoryVolume() {
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	}

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("the test needs git: " + err.Error())
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	bin := buildLauncherBinary(t)

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			gitHelperSteps(t, store, bin)
		})
	}
}

func gitHelperSteps(t *testing.T, store e2e.Store, bin string) {
	t.Helper()

	ctx := t.Context()
	fake := e2e.NewGitHostFakeWithWorker(t)
	env := e2e.NewEnvWithGitHost(ctx, t, store, fake)

	checkReady(ctx, t, env)

	// The launcher waits for the code of the job, so the fake serves its repository to
	// the worker of the server.
	fake.Events().AddGitRepo(t, "acme-org/infra").Commit(t, map[string]string{"net/main.tf": "# net\n"})

	if _, err := fake.Events().
		AddRepo("acme-org/other", map[string][]byte{"net/main.tf": []byte("# net\n")}); err != nil {
		t.Fatalf("add the other repository: %v", err)
	}

	s := &hostScenario{
		env: env, fake: fake, answers: nil, app: "/api/dustpan/v1/git-host-apps/github",
		assign: "/api/dustpan/v1/git-host-installations/" + e2e.GitHostInstallationID,
		conns:  "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/git-host-connections",
		create: `{"kind":"github","auth":"app","installationID":"` + e2e.GitHostInstallationID + `","push":false}`,
	}

	s.operatorRegisters(t)

	c := claimAForgePhase(t, env, s.makeConnection(t).ID)

	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	address, err := url.Parse(fake.URL())
	if err != nil {
		t.Fatalf("parse the address of the fake: %v", err)
	}

	dir := t.TempDir()

	config, err := launcher.ForgeGitConfig(address.Host)
	if err != nil {
		t.Fatalf("git configuration: %v", err)
	}

	if err = os.WriteFile(filepath.Join(dir, "gitconfig"), config, 0o600); err != nil {
		t.Fatalf("write the git configuration: %v", err)
	}

	// Git finds the helper by its name on the PATH.
	linkAs(t, bin, dir, launcher.HelperGit)

	shim := strings.Replace(fmt.Sprintf(gitHelperShim, dir, address.Host), "#!/bin/sh\n",
		"#!/bin/sh\nPATH=\""+dir+":$PATH\"\n", 1)

	code, stderr := runLauncherWith(t, env, bin, c.handoff, shim)
	if code != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", code, stderr)
	}

	const want = "own=credential\nlfs=credential\nother=none\nparent=none\nnopath=none\n"
	if got := fileOf(t, dir, "result"); got != want {
		t.Fatalf("answers of git = %q, want %q; messages:\n%s", got, want, fileOf(t, dir, "messages"))
	}

	if got := fileOf(t, dir, "messages"); !strings.Contains(got, "useHttpPath true") {
		t.Fatalf("messages of git = %q, want the command that sends the path", got)
	}

	checkGitRefusalEntries(t, env, c.job)
}

// claimAForgePhase makes a pool with the git credential mode forge, starts a
// job on the repository acme-org/infra of the connection, claims its phase with
// a fake runner, and returns the claim.
func claimAForgePhase(t *testing.T, env *e2e.Env, connection string) claimed {
	t.Helper()

	ctx := t.Context()

	status, answer, err := env.ServerAPIStatus(ctx, http.MethodPost, "/api/server/namespaces",
		`{"name":"`+e2e.Namespace+`","defaultPlacement":false}`)
	if err != nil || (status != http.StatusCreated && status != http.StatusConflict) {
		t.Fatalf("make the namespace = %d, %v: %s", status, err, answer)
	}

	env.EnsureStarter(ctx, t, access.RoleNamespaceAdmin)

	var pool, started struct {
		ID string `json:"id"`
	}

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + jobsUnit + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create a runner pool with the git credential mode forge", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"` + jobsPool + `","purpose":"jobs","gitCredentials":{"mode":"forge"}}`,
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error { return json.Unmarshal([]byte(body), &pool) },
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "start a job on a repository of the connection", Method: http.MethodPost,
		Path: jobsRoute,
		Body: fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":"plan","pool":%q,"location":`+
			`{"connection":%q,"repository":"acme-org/infra","ref":"main","directory":"net"},"reason":"e2e"}`,
			jobsUnit, jobsPool, connection),
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error { return json.Unmarshal([]byte(body), &started) },
	})

	fake := env.JoinFakeRunner(ctx, t, e2e.Namespace, pool.ID, "builder-1")

	work := fake.Poll(ctx, t, pollWait)
	if work == nil || work.Job != started.ID {
		t.Fatalf("poll = %+v, want the phase of the job %s", work, started.ID)
	}

	return claimed{
		job: started.ID, handoff: fake.Handoff(ctx, t, work.Operation), pool: pool.ID, runner: fake,
		operation: work.Operation,
	}
}

// checkGitRefusalEntries reads the audit log of the namespace and checks the
// denied entry of each refused request of the job.
func checkGitRefusalEntries(t *testing.T, env *e2e.Env, jobID string) {
	t.Helper()

	got := map[string]string{}

	entries := readAuditEntries(t.Context(), t, env, e2e.Namespace)
	for i := range entries {
		e := &entries[i]
		if e.Action != "source:fetch" || e.Outcome != "denied" {
			continue
		}

		if e.JobID != jobID || !strings.HasSuffix(e.Object, "/"+jobsUnit) {
			t.Errorf("entry = %+v, want the job %s and its workspace", *e, jobID)
		}

		got[e.Reason] = repositoryOfEntry(e)
	}

	// Git decodes the address before it asks the helper, so the parent part
	// arrives as "..".
	want := map[string]string{"git-other-repository": "acme-org/other", "git-path-invalid": "", "git-no-path": ""}
	if len(got) != len(want) {
		t.Fatalf("denied entries = %v, want %v", got, want)
	}

	for reason, repository := range want {
		if found, ok := got[reason]; !ok || found != repository {
			t.Errorf("denied entry %s = %q, %v; want the repository %q", reason, found, ok, repository)
		}
	}
}

// repositoryOfEntry returns the repository that e names, or an empty text.
func repositoryOfEntry(e *auditListItem) string {
	for _, c := range e.Changes {
		if c.Key == "repository" {
			return c.New
		}
	}

	return ""
}

// fileOf returns the content of the file name in dir.
func fileOf(t *testing.T, dir, name string) string {
	t.Helper()

	b, err := fs.ReadFile(os.DirFS(dir), name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}

	return string(b)
}
