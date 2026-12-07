//go:build linux

package run

import (
	"errors"
	"io/fs"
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
	return fstest.MapFS{name: {Data: []byte(a.status), Mode: 0, ModTime: time.Time{}, Sys: nil}}.Open(name)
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

			child := idBNewChild(t, idBPass, idBPass, idBKillGroup)
			r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
			r.identity = stepIdentity{user: idBStepUser(), self: testOwner(t), exe: child.exe}
			r.procFS = anyStatusFS{status: tt.status}

			// The step user starts in the checkout.
			for _, dir := range []string{r.checkout, filepath.Dir(r.checkout), filepath.Dir(filepath.Dir(r.checkout))} {
				if err := syscall.Chmod(dir, 0o711); err != nil {
					t.Fatalf("chmod: %v", err)
				}
			}

			step := stepOf()
			step.Args = []string{"/bin/sleep", "30"}

			if !tt.refuse {
				step.Args = []string{"/bin/true"}
			}

			// freshStep stores the starting state before it runs the step.
			if err := r.store.Store(step.Name, newStartingState(step.Name, r.now())); err != nil {
				t.Fatalf("store the state: %v", err)
			}

			log := launcher.NewMasker(func([]byte) error { return nil })

			res := r.execStep(t.Context(), &step, log)

			if closeErr := log.Close(); closeErr != nil {
				t.Fatalf("close the log: %v", closeErr)
			}

			if !tt.refuse {
				if res.exitCode != 0 || r.sandboxFailed() {
					t.Fatalf(
						"result = %+v, sandbox = %t; want exit code 0 and no sandbox failure",
						res,
						r.sandboxFailed(),
					)
				}

				return
			}

			idBWantStartedRefused(t, res, r, child)
		})
	}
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
			pgid, _ = strconv.Atoi(fields[1])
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

			child := idBNewChild(t, idBPass, idBPass, idBPass)
			script := "#!/bin/sh\ncase \"$1\" in\nread) printf %s '" + tt.echo + "';;\n*) exit 1;;\nesac\n"

			if err := os.WriteFile(child.exe, []byte(script), 0o755); err != nil {
				t.Fatalf("write the child: %v", err)
			}

			id := stepIdentity{user: idBStepUser(), self: testOwner(t), exe: child.exe}

			got, err := id.stepDir("/checkout", "sub")
			if !tt.want {
				if err != nil || got != "/checkout/sub" {
					t.Fatalf("stepDir = %q, %v, want the directory", got, err)
				}

				return
			}

			if !errors.Is(err, ErrStepChild) {
				t.Fatalf("stepDir = %q, %v, want ErrStepChild", got, err)
			}
		})
	}
}
