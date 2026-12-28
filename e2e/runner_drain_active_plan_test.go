//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

func TestRunnerDrainActivePlan(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || !onMemoryVolume() {
		t.Skip("the launcher needs Linux and " + memoryDir + " on tmpfs")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}

	tool := e2e.OpenTofu()
	ctx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	cli, err := sharedFetcher(t).Install(ctx, tool, tool.Single())
	if err != nil {
		t.Fatalf("install OpenTofu: %v", err)
	}

	bin := buildLauncherBinary(t)

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, cli, store)
			drainActivePlan(t, env, cli, bin)
		})
	}
}

func drainActivePlan(t *testing.T, env *e2e.Env, cli e2e.Install, bin string) {
	t.Helper()

	pool := realRunSetup(t, env)
	runs := tofuRuns()
	runs.prepare(t, env)

	modules := newHeldFile(t, runs.held(t))
	cfg := e2e.MachineRunnerConfig{
		Launcher:   func(args, env []string) *exec.Cmd { return process(bin, args, env) },
		CLI:        cli,
		SecretsDir: memoryDir,
		CodeDir:    realRunCode(t, runs, modules.server.URL),
		Join:       e2e.RunnerJoin{Namespace: e2e.Namespace, Pool: pool, Name: "host-1", Labels: nil, Isolation: ""},
	}

	first := realRunStart(t, env, runs.unit, "")
	host := env.StartMachineRunner(t.Context(), t, cfg)
	modules.waitForRequest(t, env, first)
	checkDrainPlan(t, env, first, "running", host.ID())

	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace
	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent,
		Name:      "drain during tofu init",
		Method:    http.MethodPost,
		Path:      base + "/runners/" + host.ID() + "/drain",
		Body:      "",
		Want:      http.StatusNoContent,
		Scheme:    "token",
		Check:     nil,
	})
	checkLoopMembers(t, env, base+"/runner-pools/"+pool, loopMember{ID: host.ID(), Draining: true})

	// Queue the same work before the only runner frees its slot.
	next := realRunStart(t, env, runs.unit, "")
	waitForDrainSignal(t, "a drain heartbeat with a claim", func() bool {
		return activeDrainHeartbeat(env)
	})
	modules.release()
	realRunWait(t, env, first)
	checkDrainPlan(t, env, first, "succeeded", host.ID())

	// Stop cancels the loop. First observe that the loop itself chose to exit.
	waitForDrainSignal(t, "the loop to end on drain", func() bool {
		checkSinglePoll(t, env)

		return strings.Contains(host.Output(), "the runner drains: the loop ends")
	})
	err := host.Stop()
	if err != nil {
		t.Fatalf("drained runner: %v", err)
	}

	checkSinglePoll(t, env)

	doc := realRunRead(t, env, next)
	if doc.State != "dispatched" || len(doc.Phases) != 1 || doc.Phases[0].Claims != 0 {
		t.Fatalf("next plan = %+v, want dispatched with no claim", doc)
	}

	cfg.Join.Name = "host-2"
	other := env.StartMachineRunner(t.Context(), t, cfg)
	realRunWait(t, env, next)
	checkDrainPlan(t, env, next, "succeeded", other.ID())
}

func checkDrainPlan(t *testing.T, env *e2e.Env, id, state, runnerID string) {
	t.Helper()

	doc := realRunRead(t, env, id)
	if doc.State != state || len(doc.Phases) != 1 || doc.Phases[0].Kind != "plan" ||
		doc.Phases[0].Claims != 1 || doc.Phases[0].Executor != runnerID {
		t.Fatalf("job = %+v, want %s with one plan claim by %s", doc, state, runnerID)
	}

	if state == "succeeded" && !strings.Contains(realRunLog(t, env, id), "1 to add, 0 to change, 0 to destroy") {
		t.Fatal("missing OpenTofu plan summary")
	}
}

func checkSinglePoll(t *testing.T, env *e2e.Env) {
	t.Helper()

	polls := 0
	entries := env.Recorder.Entries()
	for i := range entries {
		entry := &entries[i]

		if entry.Path == protocol.PathPoll {
			polls++
		}
	}

	if polls != 1 {
		t.Fatalf("first runner sent %d polls, want only the initial claim", polls)
	}
}

func activeDrainHeartbeat(env *e2e.Env) bool {
	entries := env.Recorder.Entries()
	for i := range entries {
		entry := &entries[i]

		if entry.Path != protocol.PathHeartbeat || entry.Status != http.StatusOK {
			continue
		}

		var beat protocol.Heartbeat
		var reply protocol.HeartbeatResponse
		if json.Unmarshal([]byte(entry.RequestBody), &beat) == nil && len(beat.Claims) == 1 &&
			json.Unmarshal([]byte(entry.ResponseBody), &reply) == nil && reply.Draining {
			return true
		}
	}

	return false
}

func waitForDrainSignal(t *testing.T, want string, seen func() bool) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), realRunLimit)
	defer cancel()

	tick := time.NewTicker(realRunTick)
	defer tick.Stop()

	for !seen() {
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", want)
		}
	}
}
