package main

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// noCapabilityLines is the output of capabilityArgs for a process with no
// capability.
const noCapabilityLines = "CapInh: 0000000000000000 CapPrm: 0000000000000000 " +
	"CapEff: 0000000000000000 CapAmb: 0000000000000000"

// capabilityArgs is the command that prints the four sets of its own process.
func capabilityArgs(grep string) []string {
	return []string{grep, "-E", "^Cap(Inh|Prm|Eff|Amb):", "/proc/self/status"}
}

// privileged returns the attributes that give a child capabilities: none for
// user 0, and a new user namespace for another user.
func privileged() *syscall.SysProcAttr {
	attr := new(syscall.SysProcAttr)
	// Capability 0 is CAP_CHOWN. The ambient set is empty by default.
	attr.AmbientCaps = []uintptr{0}

	if os.Geteuid() == 0 {
		return attr
	}

	attr.Cloneflags = syscall.CLONE_NEWUSER
	attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Geteuid(), Size: 1}}
	attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getegid(), Size: 1}}

	return attr
}

// skipOutsideCI skips the test for the reason, and fails it in CI.
func skipOutsideCI(t *testing.T, reason string) {
	t.Helper()

	if os.Getenv("CI") != "" {
		t.Fatal(reason)
	}

	t.Skip(reason)
}

// TestEachStepOfAPrivilegedLauncherHasNoCapability starts the launcher binary
// as user 0 with capabilities and no step user, and with many steps. Each step
// reads its own sets, which must be empty, whatever thread of the launcher
// forked it.
//
// In CI, a host that gives the test no capability fails it, so that a drop on
// one thread only does not pass with no check run.
//
// Removal test: remove the call of dropCapabilities, and the launcher ends with
// launcher.ExitSandbox: the check after the drop finds the capabilities.
func TestEachStepOfAPrivilegedLauncherHasNoCapability(t *testing.T) {
	t.Parallel()

	needMemory(t, "/dev/shm")

	grep, err := exec.LookPath("grep")
	if err != nil {
		t.Skip("needs grep")
	}

	args := capabilityArgs(grep)

	// The control: a child with the same attributes and no launcher holds
	// capabilities. Without them, the test proves nothing.
	control := command(args[0], args[1:]...)
	control.SysProcAttr = privileged()

	out, err := control.Output()
	if err != nil {
		skipOutsideCI(t, "needs user 0 or a user namespace: "+err.Error())
	}

	if got := strings.Join(strings.Fields(string(out)), " "); got == noCapabilityLines {
		skipOutsideCI(t, "needs capabilities: user 0 has none here")
	}

	srv := newSessionServer()

	for i := range stepCount {
		srv.steps = append(srv.steps, protocol.Step{
			Name: "read-" + strconv.Itoa(i), Role: "hook", Args: args,
			Env: nil, Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: false, Outputs: nil,
		})
	}

	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)

	code, stderr := runAgainstWith(t, ts, buildLauncher(t), privileged())
	if code != int(launcher.ExitOK) {
		t.Fatalf("exit %d, want 0: %s", code, stderr)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()

	if srv.finished == nil || !srv.finished.Succeeded {
		t.Fatalf("finish = %+v, want succeeded", srv.finished)
	}

	for _, s := range srv.steps {
		if got := strings.Join(strings.Fields(stepOutput(srv.logs[s.Name])), " "); got != noCapabilityLines {
			t.Errorf("step %s: %q, want %q", s.Name, got, noCapabilityLines)
		}
	}
}
