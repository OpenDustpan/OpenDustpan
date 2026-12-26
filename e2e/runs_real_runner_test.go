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
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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
	// realRunHangup is the longest time that a tool may run after its runner died. It is
	// shorter than the lease, so the tool cannot end only because its claim ended.
	realRunHangup = 20 * time.Second
	// realRunTick is the time between two reads of a job.
	realRunTick = 250 * time.Millisecond
)

// realRunner is a runner that the cases of this file start, stop and kill.
type realRunner interface {
	ID() string
	Stop() error
	Kill()
}

// realRunnerParts is what a realRunner needs, without its name.
type realRunnerParts struct {
	cli      e2e.Install
	launcher string
	code     string
	pool     string
}

func (p *realRunnerParts) join(name string) e2e.RunnerJoin {
	return e2e.RunnerJoin{Namespace: e2e.Namespace, Pool: p.pool, Name: name, Labels: nil, Isolation: ""}
}

// realRunnerKind returns a function that starts runners of one kind on env.
type realRunnerKind func(t *testing.T, env *e2e.Env, parts *realRunnerParts) func(name string) realRunner

// machineRunners starts runners that the suite makes of the parts of the project.
func machineRunners(t *testing.T, env *e2e.Env, parts *realRunnerParts) func(name string) realRunner {
	t.Helper()

	return func(name string) realRunner {
		return env.StartMachineRunner(t.Context(), t, e2e.MachineRunnerConfig{
			Launcher:   func(args, env []string) *exec.Cmd { return process(parts.launcher, args, env) },
			CLI:        parts.cli,
			SecretsDir: memoryDir,
			CodeDir:    parts.code,
			Join:       parts.join(name),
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

	realRunnerTofuPlans(t, machineRunners)
}

// TestRunnerProgramOpenTofuPlan runs the same cases with the program dustpan-runner.
func TestRunnerProgramOpenTofuPlan(t *testing.T) {
	t.Parallel()

	program := runnerProgram(t)
	tool := buildProgram(t, "runnertool", "opendustpan.org/opendustpan/e2e/runnertool")

	realRunnerTofuPlans(t, func(t *testing.T, env *e2e.Env, parts *realRunnerParts) func(string) realRunner {
		t.Helper()

		image := env.ServeJobImage(t, e2e.JobImageConfig{CLI: parts.cli, Tool: tool, CodeDir: parts.code})

		return func(name string) realRunner {
			return env.StartRunnerProgram(t.Context(), t, e2e.RunnerProgramConfig{
				Program: program, Launcher: parts.launcher, Image: image, Join: parts.join(name),
			})
		}
	})
}

// runnerProgram returns the path of the program dustpan-runner. Without one, it
// skips the test, or fails it when the program is required.
func runnerProgram(t *testing.T) string {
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

	tool := e2e.OpenTofu()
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

// realRunnerTofuPlans runs plan jobs of the API with runners of one kind and with
// each OpenTofu version of the matrix. It proves that the job log streams while the tool
// runs, that a runner that dies during a job loses its claim and another
// runner takes the job, and that a job whose label no runner has stays
// queued while the runner does other work.
func realRunnerTofuPlans(t *testing.T, kind realRunnerKind) {
	t.Helper()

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

					env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, cli, store)
					realRunnerTofuPlan(t, env, cli, bin, kind)
				})
			}
		})
	}
}

// realRunnerTofuPlan runs the steps on one server.
func realRunnerTofuPlan(t *testing.T, env *e2e.Env, cli e2e.Install, bin string, kind realRunnerKind) {
	t.Helper()

	ctx := t.Context()
	poolID := realRunSetup(t, env)
	workspace := jobWorkspace(t, jobsUnit, readInventoryUnits(ctx, t, env, e2e.Namespace))
	modules := newHeldModule(t)

	start := kind(t, env, &realRunnerParts{cli: cli, launcher: bin, code: realRunCode(t, modules.url()), pool: poolID})

	// The job that no runner can take starts first, so it is the oldest one
	// in the queue for the rest of the test.
	unmatched := realRunStart(t, env, `,"requiredLabels":{"gpu":"a100"}`)
	first := start("host-1")

	jobID := realRunStart(t, env, "")

	// The module server holds its answer, so tofu init waits inside its step.
	modules.waitForRequest(t, env, jobID)

	stream := openLogStream(ctx, t, env, jobID, "")
	defer closeStream(t, stream)

	for !strings.Contains(stream.next(t).Text, "Initializing modules") {
		continue // The launcher and tofu write other lines first.
	}

	realRunClaim(t, env, jobID, first.ID(), 1)
	since := checkJobInventory(ctx, t, env, workspace, "running")
	first.Kill()
	// The dead runner leaves no tool behind: the connection of tofu ends while the
	// module server still holds its answer.
	modules.waitForHangup(t)

	second := start("host-2")

	// Keep the module blocked until the server records the second init.
	// A second HTTP request alone could be a retry from the first claim.
	realRunWaitSecondInit(t, env, jobID)
	realRunClaim(t, env, jobID, second.ID(), 2)
	if checkJobInventory(ctx, t, env, workspace, "running") != since {
		t.Fatal("runner takeover changed the start time of running")
	}
	modules.release()

	realRunWait(t, env, jobID)
	checkJobInventory(ctx, t, env, workspace, "")

	if err := second.Stop(); err != nil {
		t.Fatalf("the second runner ended with %v", err)
	}

	// The server counts the claims of the phase: the dead runner had the first.
	doc := realRunRead(t, env, jobID)
	if len(doc.Phases) != 1 || doc.Phases[0].Kind != "plan" || doc.Phases[0].Claims != 2 ||
		doc.Phases[0].Executor != second.ID() {
		t.Fatalf("phases = %+v, want one plan phase with two claims, the last of runner %s", doc.Phases, second.ID())
	}

	// The second runner polls from its start, so a short gap means that the
	// server gave away a claim whose lease did not end. Both times come from the
	// record of the server.
	inits := realRunInits(&doc.Phases[0])
	if len(inits) != 2 || inits[1].Sub(inits[0]) < realRunLeaseGap {
		t.Fatalf("the init steps of the two claims began at %v, want a gap of %v", inits, realRunLeaseGap)
	}

	realRunWaitsForLabel(t, env, unmatched)

	if log := realRunLog(t, env, jobID); !strings.Contains(log, "1 to add, 0 to change, 0 to destroy") {
		t.Fatalf("the log of the plan phase holds no plan of one new resource:\n%s", log)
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

// realRunSetup makes the namespace, the person who starts the jobs, the
// workspace and a pool that allows the isolation process, and returns the ID
// of the pool.
func realRunSetup(t *testing.T, env *e2e.Env) string {
	t.Helper()

	ctx := t.Context()

	status, answer, err := env.ServerAPIStatus(ctx, http.MethodPost, "/api/server/namespaces",
		`{"name":"`+e2e.Namespace+`","defaultPlacement":false}`)
	if err != nil || (status != http.StatusCreated && status != http.StatusConflict) {
		t.Fatalf("make the namespace = %d, %v: %s", status, err, answer)
	}

	env.EnsureStarter(ctx, t, access.RoleNamespaceAdmin)
	createJobsWorkspace(t, env)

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

// realRunStart starts a plan job of the workspace and returns its ID. extra is
// JSON text that goes after the fields of startBody.
func realRunStart(t *testing.T, env *e2e.Env, extra string) string {
	t.Helper()

	var id string

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "real runner: start a plan job", Method: http.MethodPost, Path: jobsRoute,
		Body: strings.TrimSuffix(startBody(jobsPool, "plan"), "}") + extra + "}",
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

// realRunInits returns the start of each init step of the phase, the oldest
// first.
func realRunInits(phase *realRunPhase) []time.Time {
	var out []time.Time

	for _, step := range phase.Steps {
		if step.Name == "init" {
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

// realRunWait waits until the job id succeeds. It fails at once on another final
// state.
func realRunWait(t *testing.T, env *e2e.Env, id string) {
	t.Helper()

	realRunWaitFor(t, env, id, "a job that succeeded", func(doc *realRunDoc) bool {
		return doc.State == "succeeded"
	})
}

// realRunWaitSecondInit waits until the job id runs and its plan phase began a
// second init step. It fails at once on a final state.
func realRunWaitSecondInit(t *testing.T, env *e2e.Env, id string) {
	t.Helper()

	realRunWaitFor(t, env, id, "a second init step", func(doc *realRunDoc) bool {
		return doc.State == "running" && len(doc.Phases) == 1 && len(realRunInits(&doc.Phases[0])) == 2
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

// realRunCode writes the code of the unit and returns its directory. The module
// makes tofu init read moduleURL.
//
// The code is at the root of the checkout: the directory of the code location
// reaches the launcher only with a source snapshot, which the server does not
// send yet. The code names no backend, so this test does not prove that a job
// reads the state of its unit: the launcher gives no credentials to OpenTofu yet.
func realRunCode(t *testing.T, moduleURL string) string {
	t.Helper()

	dir := t.TempDir()
	config := fmt.Sprintf("module \"net\" {\n  source = %q\n}\n", moduleURL)

	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(config), 0o600); err != nil {
		t.Fatalf("write the code: %v", err)
	}

	return dir
}

// heldModule serves one OpenTofu module. It holds each answer until release.
type heldModule struct {
	server    *httptest.Server
	requested chan struct{}
	hungUp    chan struct{}
	open      chan struct{}
	once      sync.Once
}

func newHeldModule(t *testing.T) *heldModule {
	t.Helper()

	archive := moduleArchive(t)
	h := &heldModule{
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

		if _, err := w.Write(archive); err != nil {
			t.Logf("send the module: %v", err)
		}
	}))

	t.Cleanup(func() {
		h.release()
		h.server.Close()
	})

	return h
}

func (h *heldModule) url() string { return h.server.URL + "/net.tar.gz" }

func (h *heldModule) release() { h.once.Do(func() { close(h.open) }) }

// waitForHangup waits until the tool closes the connection of a held request.
func (h *heldModule) waitForHangup(t *testing.T) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), realRunHangup)
	defer cancel()

	select {
	case <-h.hungUp:
	case <-ctx.Done():
		t.Fatalf("tofu still runs %v after the end of its runner", realRunHangup)
	}
}

// waitForRequest waits until the tool of the job id asks for the module.
func (h *heldModule) waitForRequest(t *testing.T, env *e2e.Env, id string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), realRunLimit)
	defer cancel()

	tick := time.NewTicker(realRunTick)
	defer tick.Stop()

	for {
		select {
		case <-h.requested:
			return
		case <-tick.C:
			if state := realRunRead(t, env, id).State; realRunEnded(state) {
				t.Fatalf("the job ended %s before tofu asked for the module:\n%s", state, realRunLog(t, env, id))
			}
		case <-ctx.Done():
			t.Fatalf("no runner ran tofu init in %v", realRunLimit)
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
