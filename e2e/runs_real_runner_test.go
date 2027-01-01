//go:build e2e

package e2e_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/access"
)

const (
	// realRunLimit is the longest wait for a state of a job. The takeover
	// needs the end of the lease of the pool, which is 30 seconds.
	realRunLimit = 3 * time.Minute
	// realRunLeaseGap is the least time between the first steps of two claims of
	// one phase, when the runner of the first claim dies. The claim holds for
	// one lease of 30 seconds from its start at least. The rest is a margin for
	// the start of the first launcher.
	realRunLeaseGap = 25 * time.Second
	// realRunHangup is the longest time that a tool may run after its runner died, or
	// after a cancel, which the runner gets within a third of the lease. It is shorter
	// than the lease, so the end of a claim cannot be the reason that the tool ended.
	realRunHangup = 20 * time.Second
	// realRunTick is the time between two reads of a job.
	realRunTick = 250 * time.Millisecond
)

// realRunner is a runner that the cases of this file start, stop and kill.
type realRunner interface {
	ID() string
	// Output returns what the runner and its launchers wrote.
	Output() string
	Stop() error
	Kill()
}

// realRunnerParts is what a realRunner needs, without its name.
type realRunnerParts struct {
	cli      e2e.Install
	launcher string
	// code is the directory of the code. It is empty when the launcher gets the code
	// from the server.
	code string
	pool string
}

func (p *realRunnerParts) join(name string, labels map[string]string) e2e.RunnerJoin {
	return e2e.RunnerJoin{Namespace: e2e.Namespace, Pool: p.pool, Name: name, Labels: labels, Isolation: ""}
}

// realRunTool is what the cases know about one tool.
type realRunTool struct {
	tool e2e.Tool
	// unit is the JSON object of the unit in the start of a job.
	unit string
	// inventoryTool and inventoryName name the unit in the inventory.
	inventoryTool, inventoryName string
	// prepare makes the unit on the server.
	prepare func(t *testing.T, env *e2e.Env)
	// file is the name of the file that holds the code of the unit.
	file string
	// code returns the code of the unit. The tool reads the held file from url.
	code func(url string) string
	// held returns the archive that the tool downloads during its first step.
	held func(t *testing.T) []byte
	// waiting is text that the tool writes to the log before the download ends.
	waiting string
	// step is the name of the step that downloads.
	step string
	// planned is the text of the log for a plan with the right result.
	planned string
	// interrupted is what the tool writes when a signal asks it to stop during step. A
	// tool that is killed writes nothing.
	interrupted string
}

// startRealRunner starts a runner with a name and labels.
type startRealRunner func(name string, labels map[string]string) realRunner

// realRunnerKind returns a function that starts runners of one kind on env.
type realRunnerKind func(t *testing.T, env *e2e.Env, parts *realRunnerParts) startRealRunner

// machineRunners starts runners that the suite makes of the parts of the project.
func machineRunners(t *testing.T, env *e2e.Env, parts *realRunnerParts) startRealRunner {
	t.Helper()

	return func(name string, labels map[string]string) realRunner {
		return env.StartMachineRunner(t.Context(), t, e2e.MachineRunnerConfig{
			Launcher:   func(args, env []string) *exec.Cmd { return process(parts.launcher, args, env) },
			CLI:        parts.cli,
			SecretsDir: memoryDir,
			CodeDir:    parts.code,
			Join:       parts.join(name, labels),
		})
	}
}

// TestRealRunnerOpenTofuPlan runs the cases with the loop, the coordinator and the
// launcher binary of the project.
func TestRealRunnerOpenTofuPlan(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || !onMemoryVolume() {
		t.Skip("the launcher needs Linux and " + memoryDir + " on tmpfs")
	}

	realRunnerPlans(t, tofuRuns(), machineRunners)
}

// TestRealRunnerPulumiPlan runs the same cases with the Pulumi CLI.
func TestRealRunnerPulumiPlan(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || !onMemoryVolume() {
		t.Skip("the launcher needs Linux and " + memoryDir + " on tmpfs")
	}

	realRunnerPlans(t, pulumiRuns(), machineRunners)
}

// TestRunnerProgramOpenTofuPlan runs the same cases with the program dustpan-runner.
func TestRunnerProgramOpenTofuPlan(t *testing.T) {
	t.Parallel()

	realRunnerPlans(t, tofuRuns(), programRunners(t, e2e.OpenTofu()))
}

// TestRunnerProgramPulumiPlan runs the cases of the Pulumi CLI with the program
// dustpan-runner.
func TestRunnerProgramPulumiPlan(t *testing.T) {
	t.Parallel()

	realRunnerPlans(t, pulumiRuns(), programRunners(t, e2e.Pulumi()))
}

// programRunners returns the kind of the program dustpan-runner for tool.
func programRunners(t *testing.T, cliTool e2e.Tool) realRunnerKind {
	t.Helper()

	program := runnerProgram(t, cliTool)
	tool := buildProgram(t, "runnertool", "opendustpan.org/opendustpan/e2e/runnertool")

	return func(t *testing.T, env *e2e.Env, parts *realRunnerParts) startRealRunner {
		t.Helper()

		content := e2e.JobImageConfig{CLI: parts.cli, Tool: "", CodeDir: ""}
		if parts.code != "" {
			content.Tool, content.CodeDir = tool, parts.code
		}

		image := env.ServeJobImage(t, content)

		return func(name string, labels map[string]string) realRunner {
			return env.StartRunnerProgram(t.Context(), t, e2e.RunnerProgramConfig{
				Program: program, Launcher: parts.launcher, Image: image, Join: parts.join(name, labels),
			})
		}
	}
}

// runnerProgram returns the path of the program dustpan-runner. Without one, it
// skips the test, or fails it when the program is required.
func runnerProgram(t *testing.T, tool e2e.Tool) string {
	t.Helper()

	path := os.Getenv(e2e.EnvRunnerProgram)
	if path != "" {
		return checkRunnerProgram(t, path)
	}

	const missing = "no runner binary: set " + e2e.EnvRunnerProgram + " to the path of dustpan-runner"

	if os.Getenv(e2e.EnvRunnerRequired) != "" {
		t.Fatal(missing)
	}

	// go test shows no skip without -v, so the summary of the suite says it too.
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, label := range tool.Versions() {
		for _, store := range stores {
			writeReport(t, e2e.NotRun(tool.Name, label+"-runner-program", store, missing, true))
		}
	}

	t.Skip("skipped: " + missing)

	return ""
}

// checkRunnerProgram returns the path of the program without links. It fails the
// test for a path that is not an absolute path of a program.
func checkRunnerProgram(t *testing.T, path string) string {
	t.Helper()

	if !filepath.IsAbs(path) {
		t.Fatalf("%s = %q, want an absolute path", e2e.EnvRunnerProgram, path)
	}

	program, err := exec.LookPath(path)
	if err != nil {
		t.Fatalf("%s names no program: %v", e2e.EnvRunnerProgram, err)
	}

	resolved, err := filepath.EvalSymlinks(program)
	if err != nil {
		t.Fatalf("%s names no program: %v", e2e.EnvRunnerProgram, err)
	}

	return resolved
}

// realRunnerPlans runs plan jobs of the API with runners of one kind and with
// each version of the tool in the matrix. It proves that the job log streams while the tool
// runs, that a runner that dies during a job loses its claim and another
// runner takes the job, and that a job whose label no runner has stays
// queued while the runner does other work, and that a runner with the label takes it. It
// also proves that the cancel of a job ends its tool, and that the runner then takes
// the next job.
func realRunnerPlans(t *testing.T, runs *realRunTool, kind realRunnerKind) {
	t.Helper()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	bin := buildLauncherBinary(t)
	tool, fetcher := runs.tool, sharedFetcher(t)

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

					env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
					realRunnerPlan(t, env, runs, &realRunnerParts{cli: cli, launcher: bin, code: "", pool: ""}, kind)
				})
			}
		})
	}
}

// realRunnerPlan runs the steps on one server. It sets the code and the pool of parts.
func realRunnerPlan(t *testing.T, env *e2e.Env, runs *realRunTool, parts *realRunnerParts, kind realRunnerKind) {
	t.Helper()

	ctx := t.Context()
	parts.pool = realRunSetup(t, env)
	runs.prepare(t, env)
	workspace := jobWorkspaceOf(
		t, runs.inventoryTool, runs.inventoryName, readInventoryUnits(ctx, t, env, e2e.Namespace),
	)

	held := newHeldFile(t, runs.held(t))
	parts.code = realRunCode(t, runs, held.server.URL)

	start := kind(t, env, parts)

	// The job that no runner can take starts first, so it is the oldest one
	// in the queue for the rest of the test.
	unmatched := realRunStart(t, env, runs.unit, `,"requiredLabels":{"gpu":"a100"}`)
	first := start("host-1", nil)

	realRunCancels(t, env, runs, held, first)

	// A tool that a cancel ended can ask for the file again before it stops.
	// Drop the leftover request and hangup of the canceled job.
	held.drain()

	jobID := realRunStart(t, env, runs.unit, "")

	// The server of the test holds the file, so the tool waits inside its first step.
	held.waitForRequest(t, env, jobID)

	stream := openLogStream(ctx, t, env, jobID, "")
	defer closeStream(t, stream)

	for !strings.Contains(stream.next(t).Text, runs.waiting) {
		continue // The launcher and the tool write other lines first.
	}

	realRunClaim(t, env, jobID, first.ID(), 1)
	since := checkJobInventory(ctx, t, env, workspace, "running")
	first.Kill()
	// The dead runner leaves no tool behind: the connection of the tool ends while
	// the server of the test still holds the file.
	held.waitForHangup(t)

	second := start("host-2", nil)

	// Hold the file until the server records the first step of the second claim.
	// A second HTTP request alone could be a retry from the first claim.
	realRunWaitSecondStep(t, env, jobID, runs.step)
	realRunClaim(t, env, jobID, second.ID(), 2)
	if checkJobInventory(ctx, t, env, workspace, "running") != since {
		t.Fatal("runner takeover changed the start time of running")
	}
	held.release()

	realRunWait(t, env, jobID)
	checkJobInventory(ctx, t, env, workspace, "")

	if err := second.Stop(); err != nil {
		t.Fatalf("the second runner ended with %v", err)
	}

	realRunTookOver(t, env, jobID, runs.step, second)

	// The first two runners did all the other work, and the job still waits.
	realRunWaitsForLabel(t, env, unmatched)
	realRunTakesLabel(t, env, unmatched, start)

	if log := realRunLog(t, env, jobID); !strings.Contains(log, runs.planned) {
		t.Fatalf("the log of the plan phase does not hold %q:\n%s", runs.planned, log)
	}
}

func realRunClaim(t *testing.T, env *e2e.Env, id, runner string, claims int) {
	t.Helper()

	doc := realRunRead(t, env, id)
	if doc.State != "running" || len(doc.Phases) != 1 || doc.Phases[0].Kind != "plan" ||
		doc.Phases[0].Claims != claims || doc.Phases[0].Executor != runner {
		t.Fatalf("want running plan claim %d on runner %s, got %s with phases %+v",
			claims, runner, doc.State, doc.Phases)
	}
}

// realRunWaitsForLabel fails if the job id does not wait for a runner with the
// label gpu=a100, or if a runner claimed it.
func realRunWaitsForLabel(t *testing.T, env *e2e.Env, id string) {
	t.Helper()

	status, body, err := env.APIStatus(t.Context(), http.MethodGet, jobPath(e2e.Namespace, id), "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read the job = %d, %v: %s", status, err, body)
	}

	if err = new(labelsGuideJob).checkWaits(body); err != nil {
		t.Fatal(err)
	}

	for _, phase := range realRunRead(t, env, id).Phases {
		if phase.Claims != 0 {
			t.Fatalf("a runner claimed the job with a label that no runner has: %s", body)
		}
	}
}

// realRunTakesLabel starts a runner with the label gpu=a100 and fails if it does not
// run the waiting job id.
func realRunTakesLabel(t *testing.T, env *e2e.Env, id string, start startRealRunner) {
	t.Helper()

	labeled := start("host-3", map[string]string{"gpu": "a100"})

	realRunWait(t, env, id)

	if err := labeled.Stop(); err != nil {
		t.Fatalf("the runner with the label ended with %v", err)
	}

	if doc := realRunRead(t, env, id); len(doc.Phases) != 1 || doc.Phases[0].Claims != 1 ||
		doc.Phases[0].Executor != labeled.ID() {
		t.Fatalf("phases = %+v, want one claim of the runner with the label, %s", doc.Phases, labeled.ID())
	}
}

// realRunCancels starts a job and cancels it while its tool waits for the held file.
// It fails if the tool does not get an interrupt and end, or if the job does not end as
// canceled with the one claim of runner.
func realRunCancels(t *testing.T, env *e2e.Env, runs *realRunTool, held *heldFile, runner realRunner) {
	t.Helper()

	id := realRunStart(t, env, runs.unit, "")
	held.waitForRequest(t, env, id)

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "real runner: cancel the job", Method: http.MethodPost,
		Path: jobPath(e2e.Namespace, id) + "/cancel", Body: `{"reason":"wrong branch"}`,
		Want: http.StatusOK, Scheme: "token",
		Check: claimedJobState(id, "canceling"),
	})

	// The runner learns of the cancel with its next heartbeat. Nobody releases the
	// held file, so the tool ends only because of the cancel.
	held.waitForHangup(t)
	realRunWaitState(t, env, id, "canceled")

	doc := realRunRead(t, env, id)
	if len(doc.Phases) != 1 || doc.Phases[0].Claims != 1 || doc.Phases[0].Executor != runner.ID() {
		t.Fatalf("phases of the canceled job = %+v, want one claim of runner %s", doc.Phases, runner.ID())
	}

	// A launcher that lost its claim kills the tool. After a cancel, it asks the tool to
	// stop first.
	if log := realRunLog(t, env, id); !strings.Contains(log, runs.interrupted) {
		t.Fatalf("the log of the canceled job does not hold %q:\n%s", runs.interrupted, log)
	}
}

// realRunTookOver fails if the plan phase of the job id does not have two claims,
// the last one of runner, with the lease of the first claim between them. step is the
// name of the first step of a claim.
func realRunTookOver(t *testing.T, env *e2e.Env, id, step string, runner realRunner) {
	t.Helper()

	// The server counts the claims of the phase: the dead runner had the first.
	doc := realRunRead(t, env, id)
	if len(doc.Phases) != 1 || doc.Phases[0].Kind != "plan" || doc.Phases[0].Claims != 2 ||
		doc.Phases[0].Executor != runner.ID() {
		t.Fatalf("phases = %+v, want one plan phase with two claims, the last of runner %s", doc.Phases, runner.ID())
	}

	// The second runner polls from its start, so a short gap means that the
	// server gave away a claim whose lease did not end. Both times come from the
	// record of the server.
	firsts := realRunFirstSteps(&doc.Phases[0], step)
	if len(firsts) != 2 || firsts[1].Sub(firsts[0]) < realRunLeaseGap {
		t.Fatalf("the first steps of the two claims began at %v, want a gap of %v", firsts, realRunLeaseGap)
	}
}

// realRunEnded reports whether state is a final state of a job.
func realRunEnded(state string) bool {
	return slices.Contains([]string{"succeeded", "failed", "canceled", "rejected", "expired"}, state)
}

// realRunLog reads the log of the ended plan phase of the job id.
func realRunLog(t *testing.T, env *e2e.Env, id string) string {
	t.Helper()

	stream := openLogStream(t.Context(), t, env, id, "")
	defer closeStream(t, stream)

	var text strings.Builder

	for {
		line := stream.next(t)
		if line.Done {
			return text.String()
		}

		text.WriteString(line.Text)
	}
}

// realRunSetup makes the namespace, the person who starts the jobs and a
// pool that allows the isolation process, and returns the ID of the pool.
func realRunSetup(t *testing.T, env *e2e.Env) string {
	t.Helper()

	ctx := t.Context()

	status, answer, err := env.ServerAPIStatus(ctx, http.MethodPost, "/api/server/namespaces",
		`{"name":"`+e2e.Namespace+`","defaultPlacement":false}`)
	if err != nil || (status != http.StatusCreated && status != http.StatusConflict) {
		t.Fatalf("make the namespace = %d, %v: %s", status, err, answer)
	}

	env.EnsureStarter(ctx, t, access.RoleNamespaceAdmin)

	var poolID string

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "real runner: create the pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"` + jobsPool + `","purpose":"jobs","lease":30000,"isolation":["process"]}`,
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error { return decodeLoopID(body, &poolID) },
	})

	return poolID
}

// realRunStart starts a plan job of the unit and returns its ID. extra is JSON
// text that goes after the other fields.
func realRunStart(t *testing.T, env *e2e.Env, unit, extra string) string {
	t.Helper()

	var id string

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "real runner: start a plan job", Method: http.MethodPost, Path: jobsRoute,
		Body: `{"unit":` + unit + `,"operation":"plan","pool":"` + jobsPool + `","reason":"e2e",` +
			`"location":{"repository":"acme/infra","ref":"main","directory":"net"}` + extra + `}`,
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error { return decodeLoopID(body, &id) },
	})

	return id
}

// realRunDoc is the part of a job document that the steps read.
type realRunDoc struct {
	State  string         `json:"state"`
	Phases []realRunPhase `json:"phases"`
}

// realRunPhase is one phase of a realRunDoc.
type realRunPhase struct {
	Kind     string `json:"kind"`
	Claims   int    `json:"claims"`
	Executor string `json:"executor"`

	Steps []realRunStep `json:"steps"`
}

// realRunStep is the record of one step of a realRunPhase.
type realRunStep struct {
	Name      string    `json:"name"`
	StartedAt time.Time `json:"startedAt"`
}

// realRunFirstSteps returns the start of each step of the phase with the name
// name, the oldest first.
func realRunFirstSteps(phase *realRunPhase, name string) []time.Time {
	var out []time.Time

	for _, step := range phase.Steps {
		if step.Name == name {
			out = append(out, step.StartedAt)
		}
	}

	slices.SortFunc(out, time.Time.Compare)

	return out
}

// realRunRead reads the job id.
func realRunRead(t *testing.T, env *e2e.Env, id string) realRunDoc {
	t.Helper()

	status, body, err := env.APIStatus(t.Context(), http.MethodGet, jobPath(e2e.Namespace, id), "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read the job = %d, %v: %s", status, err, body)
	}

	var doc realRunDoc
	if err = json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode the job: %v", err)
	}

	return doc
}

// realRunWait waits until the job id succeeds.
func realRunWait(t *testing.T, env *e2e.Env, id string) {
	t.Helper()

	realRunWaitState(t, env, id, "succeeded")
}

// realRunWaitState waits until the job id has the final state want. It fails at
// once on another final state.
func realRunWaitState(t *testing.T, env *e2e.Env, id, want string) {
	t.Helper()

	realRunWaitFor(t, env, id, "a job with the state "+want, func(doc *realRunDoc) bool { return doc.State == want })
}

// realRunWaitSecondStep waits until the job id runs and its plan phase began the
// step with the name step a second time. It fails at once on a final state.
func realRunWaitSecondStep(t *testing.T, env *e2e.Env, id, step string) {
	t.Helper()

	realRunWaitFor(t, env, id, "a second "+step+" step", func(doc *realRunDoc) bool {
		return doc.State == "running" && len(doc.Phases) == 1 && len(realRunFirstSteps(&doc.Phases[0], step)) == 2
	})
}

// realRunWaitFor reads the job id until reached allows it. The text want names
// that condition in a failure.
func realRunWaitFor(t *testing.T, env *e2e.Env, id, want string, reached func(*realRunDoc) bool) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), realRunLimit)
	defer cancel()

	tick := time.NewTicker(realRunTick)
	defer tick.Stop()

	for {
		doc := realRunRead(t, env, id)
		if reached(&doc) {
			return
		}

		if realRunEnded(doc.State) {
			t.Fatalf("the job ended %s, want %s:\n%s", doc.State, want, realRunLog(t, env, id))
		}

		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("the job is %s after %v, want %s", doc.State, realRunLimit, want)
		}
	}
}

// realRunCode writes the code of the unit and returns its directory. The tool
// reads a file from heldURL.
//
// The code is at the root of the checkout: the directory of the code location
// reaches the launcher only with a source snapshot, which no job has yet.
func realRunCode(t *testing.T, runs *realRunTool, heldURL string) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, runs.file), []byte(runs.code(heldURL)), 0o600); err != nil {
		t.Fatalf("write the code: %v", err)
	}

	return dir
}

// tofuRuns returns the cases of OpenTofu: tofu init downloads a module. The code
// names no backend, so this test does not prove that a job reads the state of its
// workspace.
func tofuRuns() *realRunTool {
	return &realRunTool{
		tool:          e2e.OpenTofu(),
		unit:          `{"tool":"opentofu","name":"` + jobsUnit + `"}`,
		inventoryTool: "OpenTofu", inventoryName: jobsUnit,
		prepare: createJobsWorkspace,
		file:    "main.tf",
		code: func(url string) string {
			return fmt.Sprintf("module \"net\" {\n  source = %q\n}\n", url+"/net.tar.gz")
		},
		held:    moduleArchive,
		waiting: "Initializing modules",
		step:    "init",
		planned: "1 to add, 0 to change, 0 to destroy",

		interrupted: "canceled by an interrupt signal",
	}
}

// pulumiRuns returns the cases of the Pulumi CLI: the preview downloads a provider
// plugin. The CLI reads the stack from the server with the token of the job.
func pulumiRuns() *realRunTool {
	return &realRunTool{
		tool:          e2e.Pulumi(),
		unit:          `{"tool":"pulumi","name":"` + exportProject + "/" + exportOwn + `"}`,
		inventoryTool: "Pulumi", inventoryName: exportProject + "/" + exportOwn,
		prepare: func(t *testing.T, env *e2e.Env) {
			t.Helper()
			createStack(t.Context(), t, env, e2e.Namespace+"/"+exportProject+"/"+exportOwn)
		},
		file: "Pulumi.yaml",
		code: func(url string) string {
			return "name: " + exportProject + `
runtime: yaml
resources:
  held:
    type: pulumi:providers:terraform
    options:
      version: ` + e2e.TerraformPluginVersion + `
      pluginDownloadURL: ` + url + `
`
		},
		held:        pluginArchive,
		waiting:     "Previewing update",
		step:        "preview",
		planned:     "+ 2 to create",
		interrupted: "^C received",
	}
}

// pluginArchive returns the archive of a provider plugin of the Pulumi CLI.
func pluginArchive(t *testing.T) []byte {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), installLimit)
	defer cancel()

	path, err := sharedFetcher(t).TerraformPlugin(ctx)
	if err != nil {
		t.Fatalf("fetch the plugin: %v", err)
	}

	data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	if err != nil {
		t.Fatalf("read the plugin: %v", err)
	}

	return data
}

// heldFile serves one archive. It holds each answer until release.
type heldFile struct {
	server    *httptest.Server
	requested chan struct{}
	hungUp    chan struct{}
	open      chan struct{}
	once      sync.Once
}

func newHeldFile(t *testing.T, archive []byte) *heldFile {
	t.Helper()

	h := &heldFile{
		server:    nil,
		requested: make(chan struct{}, 1),
		hungUp:    make(chan struct{}, 1),
		open:      make(chan struct{}),
		once:      sync.Once{},
	}

	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case h.requested <- struct{}{}:
		default:
		}

		select {
		case <-h.open:
		case <-r.Context().Done():
			select {
			case h.hungUp <- struct{}{}:
			default:
			}

			return
		}

		w.Header().Set("Content-Type", "application/gzip")
		// The Pulumi CLI refuses a plugin whose answer does not name its length.
		w.Header().Set("Content-Length", strconv.Itoa(len(archive)))

		if _, err := w.Write(archive); err != nil {
			t.Logf("send the file: %v", err)
		}
	}))

	t.Cleanup(func() {
		h.release()
		h.server.Close()
	})

	return h
}

func (h *heldFile) release() { h.once.Do(func() { close(h.open) }) }

// waitForHangup waits until the tool closes the connection of a held request.
func (h *heldFile) waitForHangup(t *testing.T) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), realRunHangup)
	defer cancel()

	select {
	case <-h.hungUp:
	case <-ctx.Done():
		t.Fatalf("the tool still runs after %v, but its runner died or its job was canceled", realRunHangup)
	}
}

// waitForRequest waits until the tool of the job id asks for the file.
func (h *heldFile) waitForRequest(t *testing.T, env *e2e.Env, id string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), realRunLimit)
	defer cancel()

	tick := time.NewTicker(realRunTick)
	defer tick.Stop()

	for {
		select {
		case <-h.requested:
			// A tool that a cancel ended can ask again before it stops. Only a
			// running job with a claim has a tool, and its phase has a log.
			if doc := realRunRead(t, env, id); doc.State == "running" && len(doc.Phases) > 0 &&
				doc.Phases[0].Claims > 0 {
				return
			}
		case <-tick.C:
			if state := realRunRead(t, env, id).State; realRunEnded(state) {
				t.Fatalf("the job ended %s before the tool asked for the file:\n%s", state, realRunLog(t, env, id))
			}
		case <-ctx.Done():
			t.Fatalf("no tool asked for the file in %v", realRunLimit)
		}
	}
}

// drain drops the requests and hangups of the held file that are already waiting.
func (h *heldFile) drain() {
	for {
		select {
		case <-h.requested:
		case <-h.hungUp:
		default:
			return
		}
	}
}

// moduleArchive returns a module of one resource that needs no provider
// download.
func moduleArchive(t *testing.T) []byte {
	t.Helper()

	const code = `resource "terraform_data" "net" {
  input = "from-a-runner"
}
`

	var out bytes.Buffer

	zip := gzip.NewWriter(&out)
	files := tar.NewWriter(zip)

	header := &tar.Header{Name: "main.tf", Mode: 0o600, Size: int64(len(code)), Typeflag: tar.TypeReg}
	if err := files.WriteHeader(header); err != nil {
		t.Fatalf("write the module header: %v", err)
	}

	_, writeErr := files.Write([]byte(code))
	if err := errors.Join(writeErr, files.Close(), zip.Close()); err != nil {
		t.Fatalf("write the module: %v", err)
	}

	return out.Bytes()
}
