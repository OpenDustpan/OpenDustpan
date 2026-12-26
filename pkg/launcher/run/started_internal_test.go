//go:build linux

package run

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// anyStatusFS is a /proc that gives the same status file for each process.
type anyStatusFS struct{ status string }

func (a anyStatusFS) Open(name string) (fs.File, error) {
	f, err := fstest.MapFS{name: {Data: []byte(a.status), Mode: 0, ModTime: time.Time{}, Sys: nil}}.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", name, err)
	}

	return f, nil
}

// TestExecStepKillsAStartedProcessWithAnotherCredential starts a real step
// process as the step user, and gives the launcher a /proc that says the
// process has another user, or another group list. The check after the start
// must end the group through the step child, end the step with exit code -1
// and the credential reason, and keep the sandbox failure for ExitSandbox.
//
// Removal test: remove the call of checkStarted in execStep, and the step runs
// on and the rows fail.
func TestExecStepKillsAStartedProcessWithAnotherCredential(t *testing.T) {
	t.Parallel()

	good := "3000\t3000\t3000\t3000"

	tests := []struct {
		name   string
		status string
		refuse bool
	}{
		{"another user", statusFile("4000\t3000\t3000\t3000", good, ""), true},
		{"another saved user", statusFile("3000\t3000\t0\t3000", good, ""), true},
		{"another group", statusFile(good, "3000\t3000\t3000\t4000", ""), true},
		{"an extra group", statusFile(good, good, "0"), true},
		{"the step user and no group", statusFile(good, good, ""), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			idBNeedRoot(t)

			if !tt.refuse {
				res, r, _ := idBStartedRun(t, tt.status, []string{"/bin/true"})
				if res.exitCode != 0 || r.sandboxFailed() {
					t.Fatalf(
						"result = %+v, sandbox = %t; want exit code 0 and no sandbox failure",
						res,
						r.sandboxFailed(),
					)
				}

				return
			}

			res, r, child := idBStartedRun(t, tt.status, []string{"/bin/sleep", "30"})
			idBWantStartedRefused(t, res, r, child)
		})
	}
}

// idBStartedRun starts a real step process as the step user with a /proc that
// gives status, and runs the step with the arguments args to its end. It
// returns the result of the step, the run and the fake child.
func idBStartedRun(t *testing.T, status string, args []string) (stepResult, *phaseRun, idBChild) {
	t.Helper()

	child := idBNewChild(t, idBPass, idBPass, idBKillGroup)
	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.identity = stepIdentity{user: idBStepUser(), self: testOwner(t), exe: child.exe}
	r.procFS = anyStatusFS{status: status}

	// The step user starts in the checkout.
	for _, dir := range []string{r.checkout, filepath.Dir(r.checkout), filepath.Dir(filepath.Dir(r.checkout))} {
		if err := syscall.Chmod(dir, 0o711); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}

	step := stepOf()
	step.Args = args

	// freshStep stores the starting state before it runs the step.
	if err := r.store.Store(step.Name, newStartingState(step.Name, r.now())); err != nil {
		t.Fatalf("store the state: %v", err)
	}

	log := launcher.NewMasker(func([]byte) error { return nil })

	res := r.execStep(t.Context(), &step, log)

	if closeErr := log.Close(); closeErr != nil {
		t.Fatalf("close the log: %v", closeErr)
	}

	return res, r, child
}

// idBWantStartedRefused checks the end of a started process that has another
// credential: exit code -1 with the credential reason, the sandbox failure,
// one group KILL through the child, and no process left.
func idBWantStartedRefused(t *testing.T, res stepResult, r *phaseRun, child idBChild) {
	t.Helper()

	if res.exitCode != -1 || res.reason != ErrStepCredential.Error() {
		t.Fatalf("result = %+v, want exit code -1 and %q", res, ErrStepCredential.Error())
	}

	if !r.sandboxFailed() || !errors.Is(r.sandboxErr, ErrStepCredential) {
		t.Fatalf("sandbox error = %v, want ErrStepCredential for ExitSandbox", r.sandboxErr)
	}

	var pgid int

	for _, line := range child.lines(t) {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == "group" && fields[2] == "KILL" {
			var err error

			if pgid, err = strconv.Atoi(fields[1]); err != nil {
				t.Fatalf("group call %q: %v", line, err)
			}
		}
	}

	if pgid <= 1 {
		t.Fatalf("calls = %q, want a group KILL through the child", child.lines(t))
	}

	if err := syscall.Kill(-pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("kill(-%d, 0) = %v, want ESRCH: no process of the step is left", pgid, err)
	}
}

// TestStepDirRefusesAnotherEcho runs the read of the working directory of a
// step with a fake child that answers with another directory than the one that
// the launcher asked for. The call fails with ErrStepChild. A child that
// answers with the same directory passes.
//
// Removal test: remove the comparison of the answer in stepDir, and the row of
// another directory passes.
func TestStepDirRefusesAnotherEcho(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		echo string
		want bool
	}{
		{"the same directory", "sub", false},
		{"another directory", "other", true},
		{"a longer answer", "sub/more", true},
		{"no answer", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			idBNeedRoot(t)

			got, err := idBEcho(t, tt.echo)
			if tt.want {
				if !errors.Is(err, ErrStepChild) {
					t.Fatalf("stepDir = %q, %v, want ErrStepChild", got, err)
				}

				return
			}

			if err != nil || got != "/checkout/sub" {
				t.Fatalf("stepDir = %q, %v, want the directory", got, err)
			}
		})
	}
}

// idBEcho runs stepDir with a fake child that answers the read of the
// directory sub with echo.
func idBEcho(t *testing.T, echo string) (string, error) {
	t.Helper()

	child := idBNewChild(t, idBPass, idBPass, idBPass)
	script := "#!/bin/sh\ncase \"$1\" in\nread) printf %s '" + echo + "';;\nprobe) ;;\n*) exit 1;;\nesac\n"

	if err := os.WriteFile(child.exe, []byte(script), 0o600); err != nil {
		t.Fatalf("write the child: %v", err)
	}

	if err := syscall.Chmod(child.exe, 0o755); err != nil {
		t.Fatalf("chmod the child: %v", err)
	}

	// The write above opened the file again, so a process that another test
	// forked at that time can still hold its write descriptor.
	child.probe(t)

	id := stepIdentity{user: idBStepUser(), self: testOwner(t), exe: child.exe}

	return id.stepDir("/checkout", "sub")
}

// TestMakeStepRootRemovesARootItCannotCheck makes a step root for an identity
// whose launcher user is another user than the owner of the new directory. The
// check after the mode fails, and the new root is not left in the volume.
//
// Removal test: remove the removeStepRoot call after a failed check, and the
// new root stays in the volume.
func TestMakeStepRootRemovesARootItCannotCheck(t *testing.T) {
	t.Parallel()

	volume := t.TempDir()
	id := stepIdentity{user: nil, self: launcher.Owner{UID: testOwner(t).UID + 1, GID: testOwner(t).GID}, exe: ""}

	path, err := id.makeStepRoot(volume, bytes.NewReader(make([]byte, stepRootRandomBytes)))
	if !errors.Is(err, ErrStepRoot) || path != "" {
		t.Fatalf("makeStepRoot = %q, %v, want ErrStepRoot and no path", path, err)
	}

	entries, readErr := os.ReadDir(volume)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("volume = %v, %v, want it empty", entries, readErr)
	}

	// With the right owner, the root stays.
	good := stepIdentity{user: nil, self: testOwner(t), exe: ""}

	path, err = good.makeStepRoot(volume, bytes.NewReader(make([]byte, stepRootRandomBytes)))
	if err != nil || path == "" {
		t.Fatalf("makeStepRoot = %q, %v, want a root", path, err)
	}

	if _, statErr := os.Lstat(path); statErr != nil {
		t.Fatalf("the root is not in the volume: %v", statErr)
	}
}

// TestSendNeverSignalsEveryProcess sends pids that would make the launcher
// signal its own group or every process: 0 and negative give no call, and 1
// gives no call, because the target -1 is every process. A pid above 1 gives
// the call.
//
// Removal test: change the guard of send to pid <= 0, and the row with pid 1
// gives the call kill(-1).
func TestSendNeverSignalsEveryProcess(t *testing.T) {
	t.Parallel()

	for _, pid := range []int{-5, 0, 1, 2} {
		r := new(phaseRun)
		r.log = slog.New(slog.DiscardHandler)

		var targets []int

		r.kill = func(target int, _ syscall.Signal) error {
			targets = append(targets, target)

			return nil
		}

		if err := r.send(-pid, pid, syscall.SIGKILL, "group"); err != nil {
			t.Fatalf("send(pid %d) = %v, want none", pid, err)
		}

		want := pid > 1
		if (len(targets) == 1) != want || (!want && len(targets) != 0) {
			t.Fatalf("pid %d: calls = %v, want a call = %t", pid, targets, want)
		}
	}
}

// TestErrSuffixIsOneLine gives errSuffix a standard error of the child with
// CR, LF and an escape character, as the answer of a child that does not end.
// The suffix has no control character. An empty standard error gives no
// suffix.
//
// Removal test: remove the oneLine call of errSuffix, and the suffix holds the
// CR, the LF and the escape character.
func TestErrSuffixIsOneLine(t *testing.T) {
	t.Parallel()

	var out capped

	if _, err := out.Write([]byte("a\r\nb\x1b")); err != nil {
		t.Fatalf("write: %v", err)
	}

	got := errSuffix(&out)
	if got != ": a??b?" || strings.ContainsAny(got, "\r\n\x1b") {
		t.Fatalf("errSuffix = %q, want %q", got, ": a??b?")
	}

	var empty capped

	if got = errSuffix(&empty); got != "" {
		t.Fatalf("errSuffix of an empty answer = %q, want none", got)
	}
}
