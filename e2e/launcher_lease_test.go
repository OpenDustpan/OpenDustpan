//go:build e2e

package e2e_test

import (
	"errors"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
)

// leaseShim is a tool that writes its process ID and then ignores each signal
// that it can ignore.
const leaseShim = `#!/bin/sh
trap '' INT TERM
echo $$ > '%SYNC%/pid.new'
mv '%SYNC%/pid.new' '%SYNC%/pid'
while :; do sleep 1; done
`

// TestLauncherEndsTheStepWithItsLease drives the real launcher binary. The
// server dies while a step runs. The launcher kills the step before the lease
// of the claim ends, without an answer of the server.
func TestLauncherEndsTheStepWithItsLease(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher runs steps on Linux only")
	}

	if !onMemoryVolume() {
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	}

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary: the test kills the server")
	}

	bin := buildLauncherBinary(t)

	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			endsTheStepWithItsLease(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store), bin)
		})
	}
}

// endsTheStepWithItsLease runs one phase in a pool with the shortest lease.
func endsTheStepWithItsLease(t *testing.T, env *e2e.Env, bin string) {
	t.Helper()

	c := claimAPhaseOf(t, env, func(string) {
		status, body, err := env.APIStatus(t.Context(), http.MethodPatch,
			"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/runner-pools/"+jobsPool,
			`{"lease":`+strconv.FormatInt(runner.MinLease.Milliseconds(), 10)+`}`)
		if err != nil || status != http.StatusOK {
			t.Fatalf("set the lease of the pool = %d, %v: %s", status, err, body)
		}
	})

	sync := t.TempDir()
	cmd, stderr := startLauncherWith(t, env, bin, c.handoff, strings.ReplaceAll(leaseShim, "%SYNC%", sync))
	pid := pidOfTheStep(t, sync)

	env.KillServer(t)

	killed := time.Now()

	if code := waitLauncher(t, cmd); code != int(launcher.ExitClaimLost) {
		t.Fatalf("the launcher ended with %d, want %d:\n%s", code, launcher.ExitClaimLost, stderr)
	}

	t.Logf("the launcher ended %v after the server", time.Since(killed).Round(time.Second))

	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("the process %d of the step: %v, want no process", pid, err)
	}

	if !strings.Contains(stderr.String(), "the lease of the claim ends without a renewal") {
		t.Fatalf("messages of the launcher = %s, want the end of the lease", stderr)
	}
}

// pidOfTheStep waits for the process ID that the shim writes.
func pidOfTheStep(t *testing.T, sync string) int {
	t.Helper()

	root, err := os.OpenRoot(sync)
	if err != nil {
		t.Fatalf("open the shared directory: %v", err)
	}

	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the shared directory: %v", closeErr)
		}
	}()

	end := time.NewTimer(launcherLimit)
	defer end.Stop()

	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case <-end.C:
			t.Fatal("the step did not start")
		case <-tick.C:
		}

		data, err := root.ReadFile("pid")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		if err != nil {
			t.Fatalf("read the process ID: %v", err)
		}

		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			t.Fatalf("read the process ID: %v", err)
		}

		return pid
	}
}
