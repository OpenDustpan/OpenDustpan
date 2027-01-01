package main

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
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

// TestHoldsCapability checks that one source with a capability is enough. A
// security module can hide a capability in the answer of capget.
func TestHoldsCapability(t *testing.T) {
	t.Parallel()

	var none, inheritable [2]unix.CapUserData

	inheritable[0].Inheritable = 1

	cases := []struct {
		name string
		held [2]unix.CapUserData
		sets runner.CapabilitySets
		want bool
	}{
		{"none", none, runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: 0, NoNewPrivs: true}, false},
		{
			"hidden permitted",
			none,
			runner.CapabilitySets{Permitted: 1, Effective: 0, Ambient: 0, NoNewPrivs: true},
			true,
		},
		{
			"hidden effective",
			none,
			runner.CapabilitySets{Permitted: 0, Effective: 1, Ambient: 0, NoNewPrivs: true},
			true,
		},
		{"ambient", none, runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: 1, NoNewPrivs: true}, true},
		{
			"inheritable",
			inheritable,
			runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: 0, NoNewPrivs: true},
			true,
		},
	}

	for _, tc := range cases {
		if got := holdsCapability(tc.held, tc.sets); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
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

// needCapabilities skips the test when a child with the attributes of
// privileged holds no capability: the test would then prove nothing. In CI, the
// test fails.
func needCapabilities(t *testing.T, grep string) {
	t.Helper()

	args := capabilityArgs(grep)
	control := command(args[0], args[1:]...)
	control.SysProcAttr = privileged()

	out, err := control.Output()
	if err != nil {
		skipOutsideCI(t, "needs user 0 or a user namespace: "+err.Error())
	}

	if got := strings.Join(strings.Fields(string(out)), " "); got == noCapabilityLines {
		skipOutsideCI(t, "needs capabilities: user 0 has none here")
	}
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
// launcher.ExitSandbox: the check after the drop finds the capabilities. Remove
// the execve from dropCapabilities, and it ends the same way: the threads
// differ.
func TestEachStepOfAPrivilegedLauncherHasNoCapability(t *testing.T) {
	t.Parallel()

	needMemory(t)

	grep, err := exec.LookPath("grep")
	if err != nil {
		t.Skip("needs grep")
	}

	needCapabilities(t, grep)

	args := capabilityArgs(grep)
	srv := newSessionServer()

	for i := range stepCount {
		srv.steps = append(srv.steps, protocol.Step{
			Name:             "read-" + strconv.Itoa(i),
			Role:             "hook",
			Args:             args,
			Env:              nil,
			Dir:              "",
			Timeout:          0,
			AllowFailure:     false,
			ChangesResources: false,
			CountResources:   false,
			Outputs:          nil,
			TakesValues:      false,
		})
	}

	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)

	start := defaultStart(t)
	start.attr = privileged()

	code, stderr := runAgainstWith(t, ts, buildLauncher(t), &start)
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

// restartLine is the message of the launcher before it starts itself again.
const restartLine = "start it again with no capability"

// hookStep returns a step of the role hook that runs args.
func hookStep(name string, args ...string) protocol.Step {
	return protocol.Step{
		Name:             name,
		Role:             "hook",
		Args:             args,
		Env:              nil,
		Dir:              "",
		Timeout:          0,
		AllowFailure:     false,
		ChangesResources: false,
		CountResources:   false,
		Outputs:          nil, TakesValues: false,
	}
}

// TestAPrivilegedLauncherStartsAgainOnce checks what the second start of the
// binary keeps: the handoff on each kind of pipe, and the process ID, which the
// coordinator holds. It also checks that there is one second start only.
func TestAPrivilegedLauncherStartsAgainOnce(t *testing.T) {
	t.Parallel()

	needMemory(t)

	grep, err := exec.LookPath("grep")
	if err != nil {
		t.Skip("needs grep")
	}

	needCapabilities(t, grep)

	bin := buildLauncher(t)

	for _, handoff := range []runner.Handoff{runner.HandoffPipe, runner.HandoffStdin} {
		t.Run(string(handoff), func(t *testing.T) {
			t.Parallel()

			srv := newSessionServer()
			srv.steps = []protocol.Step{hookStep("parent", grep, "^PPid:", "/proc/self/status")}

			ts := httptest.NewTLSServer(srv)
			t.Cleanup(ts.Close)

			start := defaultStart(t)
			start.attr, start.handoff = privileged(), handoff

			code, stderr := runAgainstWith(t, ts, bin, &start)
			if code != int(launcher.ExitOK) || strings.Count(stderr, restartLine) != 1 {
				t.Fatalf("exit %d, want 0 and one second start: %s", code, stderr)
			}

			srv.mu.Lock()
			defer srv.mu.Unlock()

			if srv.finished == nil || !srv.finished.Succeeded {
				t.Fatalf("finish = %+v, want succeeded", srv.finished)
			}

			want := "PPid: " + strconv.Itoa(start.pid)
			if got := strings.Join(strings.Fields(stepOutput(srv.logs["parent"])), " "); got != want {
				t.Fatalf("the step printed %q, want %q: the process ID of the first start", got, want)
			}
		})
	}
}

// TestASecondStartWithACapabilityEnds starts the launcher as a system would
// leave it that gives capabilities back at execve: with the variable of the
// second start and with capabilities. The launcher ends with
// launcher.ExitSandbox and does not start itself again.
//
// Removal test: remove the check of envRestarted, and the launcher starts
// itself again and ends with launcher.ExitOK.
func TestASecondStartWithACapabilityEnds(t *testing.T) {
	t.Parallel()

	needMemory(t)

	grep, err := exec.LookPath("grep")
	if err != nil {
		t.Skip("needs grep")
	}

	needCapabilities(t, grep)

	// The variable with no value counts too.
	for _, value := range []string{"1", ""} {
		t.Run("value "+value, func(t *testing.T) {
			t.Parallel()

			srv := newSessionServer()
			srv.steps = []protocol.Step{hookStep("never", grep, "^NoNewPrivs:", "/proc/self/status")}

			ts := httptest.NewTLSServer(srv)
			t.Cleanup(ts.Close)

			start := defaultStart(t)
			start.attr, start.env = privileged(), []string{envRestarted + "=" + value}

			code, stderr := runAgainstWith(t, ts, buildLauncher(t), &start)
			if code != int(launcher.ExitSandbox) || !strings.Contains(stderr, errCapabilitiesKept.Error()) ||
				strings.Contains(stderr, restartLine) {
				t.Fatalf("exit %d, want %d with %q and no second start: %s",
					code, launcher.ExitSandbox, errCapabilitiesKept, stderr)
			}

			srv.mu.Lock()
			defer srv.mu.Unlock()

			if srv.finished != nil || len(srv.logs) != 0 {
				t.Fatalf("finish = %+v with %d logs, want no session", srv.finished, len(srv.logs))
			}
		})
	}
}

// otherUser is a user that is not the user of the launcher.
const otherUser = 3000

// TestARootLauncherNeedsItsOwnDirectories starts the launcher as user 0 on a
// directory that another user owns and only that user can write. With no CAP_DAC_OVERRIDE and
// no CAP_FOWNER, user 0 has no right on it: the launcher ends with
// launcher.ExitSandbox before the session, and its message names the reason.
// Each row first runs with user 0 as the owner, and then the phase succeeds.
//
// The test needs user 0 with CAP_CHOWN to make the directories, and skips for
// another user.
func TestARootLauncherNeedsItsOwnDirectories(t *testing.T) {
	t.Parallel()

	needMemory(t)

	if os.Geteuid() != 0 {
		t.Skip("needs user 0 to give a directory to another user")
	}

	grep, err := exec.LookPath("grep")
	if err != nil {
		t.Skip("needs grep")
	}

	needCapabilities(t, grep)

	bin := buildLauncher(t)

	for _, tt := range []ownerCase{
		{"work", func(s *launcherStart) string { return s.workDir }, "permission denied"},
		{
			"checkout", func(s *launcherStart) string { return filepath.Join(s.workDir, "checkout") },
			"set the mode of checkout",
		},
		{"secrets", func(s *launcherStart) string { return s.volume }, "permission denied"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			code, stderr, finished := runWithOwner(t, bin, grep, &tt, 0)
			if code != int(launcher.ExitOK) || !finished {
				t.Fatalf("owner 0: exit %d, finished %t, want 0 and a finish: %s", code, finished, stderr)
			}

			code, stderr, finished = runWithOwner(t, bin, grep, &tt, otherUser)
			if code != int(launcher.ExitSandbox) || finished || !strings.Contains(stderr, tt.want) {
				t.Fatalf("owner %d: exit %d, finished %t, want %d, no finish and %q: %s",
					otherUser, code, finished, launcher.ExitSandbox, tt.want, stderr)
			}
		})
	}
}

// ownerCase is a directory of the launcher that another user can own.
type ownerCase struct {
	name string
	// dir returns the directory of the case for the start.
	dir func(*launcherStart) string
	// want is a part of the message when another user owns the directory.
	want string
}

// runWithOwner runs one step with the directory of tt in the hands of owner. It
// returns the exit code, the messages and whether the launcher sent a finish.
func runWithOwner(t *testing.T, bin, grep string, tt *ownerCase, owner int) (int, string, bool) {
	t.Helper()

	srv := newSessionServer()
	srv.steps = []protocol.Step{hookStep("ok", grep, "^NoNewPrivs:", "/proc/self/status")}

	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)

	start := defaultStart(t)
	start.attr, start.volume = privileged(), memoryTempDir(t)
	giveDir(t, tt.dir(&start), owner)

	code, stderr := runAgainstWith(t, ts, bin, &start)

	srv.mu.Lock()
	defer srv.mu.Unlock()

	return code, stderr, srv.finished != nil
}

// memoryTempDir makes a directory in memoryVolume that the test removes.
func memoryTempDir(t *testing.T) string {
	t.Helper()

	dir, err := launcher.TmpfsVolume{}.Prepare(memoryVolume)
	if err != nil {
		t.Fatalf("make a directory in memory: %v", err)
	}

	t.Cleanup(func() {
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			t.Errorf("remove the directory in memory: %v", rmErr)
		}
	})

	return dir
}

// giveDir makes dir when it does not exist, and gives it to owner. No other user
// can write in dir.
func giveDir(t *testing.T, dir string, owner int) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("make %s: %v", dir, err)
	}

	if err := os.Chown(dir, owner, owner); err != nil {
		t.Fatalf("give %s to the user %d: %v", dir, owner, err)
	}
}
