package main

import (
	"bytes"
	"context"
	"io/fs"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeSystem records each call of the helper that starts, signals, writes or
// waits.
type fakeSystem struct {
	mode    []byte
	modeErr error
	nextPID int
	calls   []string
}

func (f *fakeSystem) system() system {
	return system{
		readMode: func() ([]byte, error) { return f.mode, f.modeErr },
		start: func(c child) (int, error) {
			f.nextPID++

			out := "none"
			if c.output != nil {
				out = "stdout"
			}

			f.calls = append(
				f.calls,
				"start "+c.role+" setsid="+strconv.FormatBool(c.setsid)+" wait="+strconv.FormatBool(c.wait)+
					" output="+out,
			)

			return f.nextPID, nil
		},
		kill: func(pid int, sig syscall.Signal) error {
			f.calls = append(f.calls, "kill "+strconv.Itoa(pid)+" "+sig.String())

			return nil
		},
		writeFile: func(name string, data []byte) error {
			f.calls = append(f.calls, "write "+name+" "+strings.TrimSpace(string(data)))

			return nil
		},
		wait: func(_ context.Context, d time.Duration) {
			f.calls = append(f.calls, "wait "+d.String())
		},
	}
}

// TestRunModes runs each mode, init and plan, and checks the calls and the
// output.
func TestRunModes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		argv   []string
		mode   string
		calls  []string
		stdout string
	}{
		{
			name:   "plan writes the plan file",
			argv:   []string{"/usr/local/bin/tofu", "plan", "-input=false", "-out=tfplan"},
			mode:   "setsid-child",
			calls:  []string{"write tfplan plan"},
			stdout: "",
		},
		{
			name: "setsid-child", argv: []string{"/usr/local/bin/tofu", "init", "-input=false"}, mode: "setsid-child\n",
			calls:  []string{"start sleep setsid=true wait=false output=none"},
			stdout: "child 1\n",
		},
		{
			name: "double-fork", argv: []string{"/usr/local/bin/tofu", "init", "-input=false"}, mode: "double-fork",
			calls:  []string{"start daemon setsid=false wait=true output=stdout"},
			stdout: "",
		},
		{
			name: "marker",
			argv: []string{"/usr/local/bin/tofu", "init", "-input=false"},
			mode: "marker /step-helper-started\n",
			calls: []string{
				"start sleep setsid=true wait=false output=none", "write /step-helper-started started", "wait 1m0s",
			},
			stdout: "child 1\n",
		},
		{
			name: "term-pid1", argv: []string{"/usr/local/bin/tofu", "init", "-input=false"}, mode: "term-pid1",
			calls:  []string{"kill 1 terminated", "wait 1m0s"},
			stdout: "",
		},
		{
			name: "child sleep", argv: []string{childName, roleSleep}, mode: "",
			calls: []string{"wait 10m0s"}, stdout: "",
		},
		{
			name: "child daemon", argv: []string{childName, roleDaemon}, mode: "",
			calls:  []string{"start sleep setsid=true wait=false output=none"},
			stdout: "daemon 1\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := &fakeSystem{mode: []byte(tc.mode), modeErr: nil, nextPID: 0, calls: nil}

			var stdout, stderr bytes.Buffer

			if code := run(t.Context(), tc.argv, &stdout, &stderr, f.system()); code != 0 {
				t.Fatalf("run = %d, want 0; stderr %q", code, stderr.String())
			}

			if got, want := strings.Join(f.calls, "\n"), strings.Join(tc.calls, "\n"); got != want {
				t.Fatalf("calls:\n%s\nwant:\n%s", got, want)
			}

			if stdout.String() != tc.stdout || stderr.Len() != 0 {
				t.Fatalf(
					"stdout %q, stderr %q; want stdout %q and no stderr",
					stdout.String(),
					stderr.String(),
					tc.stdout,
				)
			}
		})
	}
}

// TestRunRefuses sends hostile input to run: each case returns 2, writes the
// refusal to standard error and starts, signals and writes nothing.
func TestRunRefuses(t *testing.T) {
	t.Parallel()

	initArgs := []string{"/usr/local/bin/tofu", "init", "-input=false"}

	cases := []struct {
		name    string
		argv    []string
		mode    string
		modeErr error
		want    string
	}{
		{name: "unknown mode", argv: initArgs, mode: "fork-bomb\n", modeErr: nil, want: `unknown mode "fork-bomb"`},
		{name: "empty file", argv: initArgs, mode: "", modeErr: nil, want: "/step-helper-mode is empty"},
		{
			name: "missing file", argv: initArgs, mode: "", modeErr: fs.ErrNotExist,
			want: "read /step-helper-mode: file does not exist",
		},
		{
			name: "file longer than 4096 bytes", argv: initArgs, mode: strings.Repeat("a", maxModeSize+1), modeErr: nil,
			want: "/step-helper-mode has more than 4096 bytes",
		},
		{
			name: "unknown first argument", argv: []string{"/usr/local/bin/tofu", "apply"}, mode: "setsid-child",
			modeErr: nil, want: `unknown action "apply"`,
		},
		{
			name: "no first argument", argv: []string{"/usr/local/bin/tofu"}, mode: "setsid-child", modeErr: nil,
			want: "give the action init or plan",
		},
		{name: "no argument list", argv: nil, mode: "setsid-child", modeErr: nil, want: "no argument list"},
		{
			name: "two lines", argv: initArgs, mode: "setsid-child\nterm-pid1\n", modeErr: nil,
			want: "has more than one line",
		},
		{
			name: "mode with an extra word", argv: initArgs, mode: "term-pid1 now", modeErr: nil,
			want: `unknown mode "term-pid1 now"`,
		},
		{
			name: "marker with a relative file", argv: initArgs, mode: "marker started", modeErr: nil,
			want: `unknown mode "marker started"`,
		},
		{
			name: "marker with an unclean file", argv: initArgs, mode: "marker /a/../b", modeErr: nil,
			want: `unknown mode "marker /a/../b"`,
		},
		{name: "marker with no file", argv: initArgs, mode: "marker", modeErr: nil, want: `unknown mode "marker"`},
		{
			name: "unknown child role", argv: []string{childName, "fork"}, mode: "", modeErr: nil,
			want: `unknown child role "fork"`,
		},
		{
			name: "child with two roles", argv: []string{childName, roleSleep, roleSleep}, mode: "", modeErr: nil,
			want: "a child takes one role",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := &fakeSystem{mode: []byte(tc.mode), modeErr: tc.modeErr, nextPID: 0, calls: nil}

			var stdout, stderr bytes.Buffer

			if code := run(t.Context(), tc.argv, &stdout, &stderr, f.system()); code != exitRefused {
				t.Fatalf("run = %d, want %d; stderr %q", code, exitRefused, stderr.String())
			}

			if got := stderr.String(); !strings.HasPrefix(got, "step-helper: refused: ") ||
				!strings.Contains(got, tc.want) {
				t.Fatalf("stderr = %q, want the refusal %q", got, tc.want)
			}

			if len(f.calls) != 0 || stdout.Len() != 0 {
				t.Fatalf("calls %q, stdout %q; want nothing", f.calls, stdout.String())
			}
		})
	}
}
