//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/e2e/githubfake"
)

const (
	// jobSourceRepo is a repository of the installation of the fake.
	jobSourceRepo = "acme-org/infra"
	// jobSourceDir is the directory of the workspace in the repository.
	jobSourceDir = "live/app"
	// jobSourceModule is a module outside that directory, which the workspace uses.
	jobSourceModule = "modules/net"
	// jobSourceRoot is in the plan of a tool that reads the root of the repository.
	jobSourceRoot = "code-of-the-root"
	// machineNoCode and programNoCode are what the runner of the suite and the program
	// dustpan-runner write for a claim whose launcher got no code.
	machineNoCode = "ended: exit code 68,"
	programNoCode = " code=68\n"
	// jobSourceGone is the reason of a job whose code a restore did not bring back.
	jobSourceGone = "the source of this job is not on the server; start the job again"
)

// jobSourceDoc is the part of a job document that the steps read.
type jobSourceDoc struct {
	Reason   string            `json:"reason"`
	State    string            `json:"state"`
	Location jobSourceLocation `json:"location"`
	Phases   []jobSourcePhase  `json:"phases"`
}

type jobSourceLocation struct {
	Revision       string `json:"revision"`
	RevisionSource string `json:"revisionSource"`
}

type jobSourcePhase struct {
	Steps []jobSourceStep `json:"steps"`
}

type jobSourceStep struct {
	StartedAt *time.Time `json:"startedAt"`
	Name      string     `json:"name"`
}

// jobSourceWorld is a server with a worker, a connection to the fake Git host and a
// workspace whose code is in a repository of it.
type jobSourceWorld struct {
	env         *e2e.Env
	fake        *e2e.GitHostFake
	repo        *githubfake.GitRepo
	connection  string
	startRunner startRealRunner
	runner      realRunner
}

// TestJobSourceOpenTofu runs jobs on the code of a Git host with the worker of the
// server, the launcher binary and each OpenTofu version of the matrix. It proves
// that a start through the jobs API fixes the commit of the branch, that a push
// after the start does not change the code that the plan reads, that a drift check
// uses the same start, that no step runs for a job whose code never comes, and that
// the server refuses a start whose job could get no code.
func TestJobSourceOpenTofu(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || !onMemoryVolume() {
		t.Skip("the launcher needs Linux and " + memoryDir + " on tmpfs")
	}

	jobSources(t, machineRunners, machineNoCode)
}

// TestRunnerProgramJobSourceOpenTofu runs the same jobs with the program
// dustpan-runner. The image of the jobs holds the plain CLI and no code.
func TestRunnerProgramJobSourceOpenTofu(t *testing.T) {
	t.Parallel()

	jobSources(t, programRunners(t, e2e.OpenTofu()), programNoCode)
}

// jobSources runs the jobs of TestJobSourceOpenTofu with runners of one kind.
// A runner writes noCode for a claim whose launcher got no code.
func jobSources(t *testing.T, kind realRunnerKind, noCode string) {
	t.Helper()

	if e2e.UseBinaryServer() {
		t.Skip("the fake Git host needs the in-process server")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	bin := buildLauncherBinary(t)
	tool, fetcher := e2e.OpenTofu(), sharedFetcher(t)

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), installLimit)
			defer cancel()

			cli, err := fetcher.Install(ctx, tool, label)
			if err != nil {
				t.Fatalf("install %s %s: %v", tool.Name, label, err)
			}

			for _, store := range stores {
				t.Run(string(store), func(t *testing.T) {
					t.Parallel()

					w := newJobSourceWorld(
						t,
						&realRunnerParts{cli: cli, launcher: bin, code: "", pool: ""},
						store,
						kind,
					)
					w.refusesStarts(t)
					w.plansPinnedCommit(t)
					w.checksDrift(t)
					w.runsNoStepWithoutCode(t, noCode)
					w.runsNoStepAfterRestore(t)
				})
			}
		})
	}
}

func newJobSourceWorld(
	t *testing.T, parts *realRunnerParts, store e2e.Store, kind realRunnerKind,
) *jobSourceWorld {
	t.Helper()

	fake := e2e.NewGitHostFakeWithWorker(t)
	env := e2e.NewEnvWithGitHostAndCLI(t.Context(), t, parts.cli, store, fake)
	parts.pool = realRunSetup(t, env)
	createJobsWorkspace(t, env)

	w := &jobSourceWorld{
		env: env, fake: fake, repo: fake.Events().AddGitRepo(t, jobSourceRepo), connection: "",
		startRunner: kind(t, env, parts), runner: nil,
	}

	// The namespace has no connection yet, so nothing can give a runner the commit.
	w.refuse(t, "a commit with no connection", w.location("", "main", strings.Repeat("ab", 20)), "job.unsupported")

	host := newHostScenario(env, fake)
	host.operatorRegisters(t)
	w.connection = host.makeConnection(t).ID

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "job source: protect the branch main", Method: http.MethodPut,
		Path: sourceFilterPath,
		Body: `{"submodules":[],"largeFiles":[],"failOnDenied":false,"protectedBranches":["main"]}`,
		Want: http.StatusOK, Scheme: "token", Check: nil,
	})

	return w
}

// commit pushes the code of the workspace. Its one resource has input and comes from
// a module outside the directory of the workspace.
func (w *jobSourceWorld) commit(t *testing.T, input string) string {
	t.Helper()

	const resource = "resource \"terraform_data\" \"net\" {\n  input = %s\n}\n"

	return w.repo.Commit(t, map[string]string{
		jobSourceDir + "/main.tf": fmt.Sprintf("module \"net\" {\n  source = \"../../%s\"\n  name   = %q\n}\n",
			jobSourceModule, input),
		jobSourceModule + "/main.tf": "variable \"name\" {\n  type = string\n}\n\n" + fmt.Sprintf(resource, "var.name"),
		// The root is valid code too, so only the text of the plan shows a tool that
		// reads the wrong directory.
		"main.tf": fmt.Sprintf(resource, fmt.Sprintf("%q", jobSourceRoot)),
	})
}

// location is the code location of a start. The connection and the revision can be
// empty.
func (w *jobSourceWorld) location(connection, ref, revision string) string {
	return fmt.Sprintf(`{"connection":%q,"repository":%q,"ref":%q,"revision":%q,"directory":%q}`,
		connection, jobSourceRepo, ref, revision, jobSourceDir)
}

// planBody is the body of a start of a plan on location.
func planBody(location string) string {
	const body = `{"unit":{"tool":"opentofu","name":%q},"operation":"plan","pool":%q,"location":%s,"reason":"e2e"}`

	return fmt.Sprintf(body,
		jobsUnit, jobsPool, location)
}

// start starts a plan on the protected branch main and returns the ID of the job.
func (w *jobSourceWorld) start(t *testing.T) string {
	t.Helper()

	var id string

	w.env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "job source: start a plan on a branch", Method: http.MethodPost, Path: jobsRoute,
		Body: planBody(w.location(w.connection, "main", "")), Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error { return errors.Join(decodeLoopID(body, &id), refProtectedSet(body)) },
	})

	return id
}

// read reads the job id.
func (w *jobSourceWorld) read(t *testing.T, id string) jobSourceDoc {
	t.Helper()

	status, body, err := w.env.APIStatus(t.Context(), http.MethodGet, jobPath(e2e.Namespace, id), "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read the job = %d, %v: %s", status, err, body)
	}

	var doc jobSourceDoc
	if err = json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode the job: %v", err)
	}

	return doc
}

// wantCommit fails if the job id does not name commit as the head of a branch.
func (w *jobSourceWorld) wantCommit(t *testing.T, id, commit string) {
	t.Helper()

	want := jobSourceLocation{Revision: commit, RevisionSource: "branch"}
	if got := w.read(t, id).Location; got != want {
		t.Fatalf("the job %s has %+v, want %+v", id, got, want)
	}
}

// refusesStarts proves the answer to a start whose job could get no code, and that no
// job exists after it.
func (w *jobSourceWorld) refusesStarts(t *testing.T) {
	t.Helper()

	w.refuse(t, "an unknown ref", w.location(w.connection, "gone", ""), "job.ref-not-found")
	w.refuse(t, "an unknown commit", w.location(w.connection, "main", strings.Repeat("ab", 20)), "job.ref-not-found")

	plannerJobs(t, w.env, 0)
}

// refuse sends a start on location that the server refuses with code.
func (w *jobSourceWorld) refuse(t *testing.T, name, location, code string) {
	t.Helper()

	w.env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "job source: refuse " + name, Method: http.MethodPost, Path: jobsRoute,
		Body: planBody(location), Want: http.StatusUnprocessableEntity, Scheme: "token", Check: codeCheck(code),
	})
}

// plansPinnedCommit proves that the plan reads the commit of the start, also after a
// push to the branch.
func (w *jobSourceWorld) plansPinnedCommit(t *testing.T) {
	t.Helper()

	first := w.commit(t, "code-of-the-start")
	id := w.start(t)

	// No runner is there yet, so the push comes before any step.
	w.commit(t, "code-after-the-start")
	w.wantCommit(t, id, first)

	w.runner = w.startRunner("host-1", nil)
	realRunWait(t, w.env, id)
	w.wantCommit(t, id, first)

	w.wantPlanInput(t, id, "code-of-the-start")
}

type jobSourceChange struct {
	Address string                 `json:"address"`
	Kind    string                 `json:"kind"`
	Values  []jobSourceValueChange `json:"values"`
}

type jobSourceValueChange struct {
	Path  string         `json:"path"`
	After jobSourceValue `json:"after"`
}

type jobSourceValue struct {
	Value json.RawMessage `json:"value"`
}

// wantPlanInput checks the stored plan. The launcher's bounded wait for
// output can leave the log without the last lines of the plan.
func (w *jobSourceWorld) wantPlanInput(t *testing.T, id, input string) {
	t.Helper()

	var plan struct {
		Counts  map[string]int    `json:"counts"`
		Changes []jobSourceChange `json:"changes"`
	}

	w.env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "job source: read the stored plan", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, id) + "/plan/summary", Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error { return json.Unmarshal([]byte(body), &plan) },
	})

	if plan.Counts["create"] != 1 || plan.Counts["update"] != 0 || plan.Counts["delete"] != 0 ||
		len(plan.Changes) != 1 || plan.Changes[0].Kind != "create" ||
		plan.Changes[0].Address != "module.net.terraform_data.net" {
		t.Fatalf("plan of %s: got %+v, want one creation in module.net", id, plan)
	}

	for _, v := range plan.Changes[0].Values {
		if v.Path == "/input" && string(v.After.Value) == fmt.Sprintf("%q", input) {
			return
		}
	}

	t.Fatalf("plan of %s did not read input %q from %s", id, input, jobSourceDir)
}

// checksDrift proves that a drift check fixes its commit in the same way, and that
// its steps run on it.
func (w *jobSourceWorld) checksDrift(t *testing.T) {
	t.Helper()

	commit := w.commit(t, "code-of-the-check")

	units := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/units"

	status, body, err := w.env.APIStatus(t.Context(), http.MethodGet, units, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list the units = %d, %v: %s", status, err, body)
	}

	var list unitListDoc
	if err = json.Unmarshal([]byte(body), &list); err != nil || len(list.Units) != 1 {
		t.Fatalf("the unit list = %s, %v, want one unit", body, err)
	}

	var started driftCheckDoc

	w.env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: driftAgent, Name: "job source: start a drift check on a branch", Method: http.MethodPost,
		Path: units + "/" + list.Units[0].UnitID + "/drift-checks",
		Body: fmt.Sprintf(`{"pool":%q,"location":%s,"reason":"e2e"}`, jobsPool, w.location(w.connection, "main", "")),
		Want: http.StatusAccepted, Scheme: "token",
		Check: func(body string) error { return json.Unmarshal([]byte(body), &started) },
	})

	w.wantCommit(t, started.JobID, commit)
	realRunWait(t, w.env, started.JobID)
}

// runsNoStepWithoutCode proves that a job whose commit is not in the repository any
// more ends as failed, and that no step of the tool runs.
func (w *jobSourceWorld) runsNoStepWithoutCode(t *testing.T, noCode string) {
	t.Helper()

	// The API of the Git host names a commit that git does not have, as after a
	// force push between the start and the fetch.
	gone := strings.Repeat("cd", 20)
	if err := w.fake.Events().PushID(jobSourceRepo, "main", gone); err != nil {
		t.Fatalf("push the commit: %v", err)
	}

	id := w.start(t)
	w.wantCommit(t, id, gone)
	realRunWaitState(t, w.env, id, "failed")
	w.wantNoStep(t, id, gone)

	// The runner sees the end of the launcher after the server has the report.
	if err := w.runner.Stop(); err != nil {
		t.Fatalf("the runner ended with %v", err)
	}

	if out := w.runner.Output(); !strings.Contains(out, noCode) {
		t.Fatalf("no launcher ended with the exit code 68:\n%s", out)
	}
}

// wantNoStep fails if a step of the job id, which names commit, started.
func (w *jobSourceWorld) wantNoStep(t *testing.T, id, commit string) {
	t.Helper()

	for _, phase := range w.read(t, id).Phases {
		for _, step := range phase.Steps {
			if step.StartedAt != nil {
				t.Fatalf("the step %s ran with no code of the commit %s", step.Name, commit)
			}
		}
	}
}

// runsNoStepAfterRestore proves that a job that waited for a runner during a restore
// ends as failed with the reason, and that a new start of the same commit gets its
// code again. A backup has no source snapshot.
func (w *jobSourceWorld) runsNoStepAfterRestore(t *testing.T) {
	t.Helper()

	ctx := t.Context()
	const input = "code-before-the-restore"

	commit := w.commit(t, input)

	// The runner of the steps before stopped, so the job waits.
	waiting := w.start(t)
	w.wantCommit(t, waiting, commit)

	backupID := haStartBackup(ctx, t, w.env)
	waitBackupSucceeded(ctx, t, w.env, backupID)
	waitRestoreSucceeded(ctx, t, w.env, startRestoreAs(ctx, t, w.env, w.env.AdminToken(), backupID))

	w.wantCommit(t, waiting, commit)

	w.config.Join.Name = "host-2"
	w.runner = w.env.StartMachineRunner(ctx, t, w.config)

	realRunWaitState(t, w.env, waiting, "failed")
	w.wantNoStep(t, waiting, commit)

	doc := w.read(t, waiting)
	if doc.State != "failed" || !strings.Contains(doc.Reason, jobSourceGone) {
		t.Fatalf("restored job: state %q, reason %q, want failed with %q", doc.State, doc.Reason, jobSourceGone)
	}

	// A restore can leave the API with an old worker heartbeat. Wait for
	// the worker report that admits starts before sending the next job.
	waitWorkerReports(ctx, t, w.env, workerReports{count: 1, stuck: false})

	again := w.start(t)
	w.wantCommit(t, again, commit)
	realRunWait(t, w.env, again)
	w.wantPlanInput(t, again, input)
}
