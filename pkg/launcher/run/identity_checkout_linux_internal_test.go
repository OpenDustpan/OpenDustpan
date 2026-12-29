//go:build linux

package run

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// checkoutBy runs writeCheckout with a step child that is the shell script body, as the
// step user of e. The child first writes its process ID to the pipe pid in the base
// directory of e, when a test made one.
func checkoutBy(ctx context.Context, t *testing.T, e childEnv, body string) error {
	t.Helper()

	e.id.exe = filepath.Join(e.base, "script")

	script := "#!/bin/sh\nif [ \"$1\" = group ]; then " + signalBody(body) + "; fi\nif [ -p '" + pidPipe(e) +
		"' ]; then echo $$ > '" + pidPipe(e) + "'; fi\n" + body + "\n"
	if err := os.WriteFile(e.id.exe, []byte(script), 0o600); err != nil {
		t.Fatalf("write the script: %v", err)
	}

	if err := syscall.Chmod(e.id.exe, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	pack, err := newWorkFile(e.base)
	if err != nil {
		t.Fatalf("make the pack: %v", err)
	}

	defer pack.close()

	spool, err := newWorkFile(e.base)
	if err != nil {
		t.Fatalf("make the spool: %v", err)
	}

	defer spool.close()

	_, err = e.id.writeCheckout(ctx, &stepchild.CheckoutInput{
		Commit: "", Format: "", PackSHA256: "", PackSize: 0, Limits: stepchild.DefaultCheckoutLimits(), Millis: 0,
		Directory: "/checkout", Code: "", Outputs: nil,
	}, pack.read, spool.write)

	return err
}

// pidPipe is the path of the pipe that gets the process ID of the child.
func pidPipe(e childEnv) string { return filepath.Join(e.base, "pid") }

// stoppedCheckout runs checkoutBy and ends its context when the child runs body. It
// returns the process ID of the child. A fixed time could end before the child starts.
func stoppedCheckout(t *testing.T, body string) (int, error) {
	t.Helper()

	e := newChildEnv(t)

	if err := errors.Join(syscall.Mkfifo(pidPipe(e), 0o600), syscall.Chmod(pidPipe(e), 0o666)); err != nil {
		t.Fatalf("make the pipe: %v", err)
	}

	// With both directions open, no open and no write waits for the other side.
	pipe, err := os.OpenFile(pidPipe(e), os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open the pipe: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	type started struct {
		line string
		err  error
	}

	child := make(chan started, 1)

	go func() {
		line, readErr := bufio.NewReader(pipe).ReadString('\n')
		child <- started{line: line, err: readErr}

		cancel()
	}()

	err = checkoutBy(ctx, t, e, body)

	// The close ends the read when the child wrote nothing.
	closeQuietly(pipe)

	got := <-child
	if got.err != nil {
		t.Fatalf("read the process ID: %v; checkout = %v", got.err, err)
	}

	pid, convErr := strconv.Atoi(strings.TrimSpace(got.line))
	if convErr != nil {
		t.Fatalf("process ID: %v", convErr)
	}

	return pid, err
}

// stuckBody is a child that no signal reaches.
const stuckBody = "exec sleep 600 # stuck"

// signalBody is what the script does for the operation group.
func signalBody(body string) string {
	if body == stuckBody {
		return "exit 1"
	}

	return "kill -s \"$3\" -- \"-$2\"; exit"
}

// TestCheckoutChildAnswer proves that only the result ok with the exit code 0 is a
// success, and that the child cannot write the pack.
func TestCheckoutChildAnswer(t *testing.T) {
	t.Parallel()

	const ok = `printf '{"result":"ok"}'`

	for _, tc := range []struct{ name, body, reason string }{
		{"ok", ok, ""},
		{"no result", "exit 0", "the answer"},
		{"no result and an error", "echo 'no\tright' >&2; exit 1", "no?right"},
		{"ok and an error", ok + "; exit 3", "ended with an error"},
		{"two results", ok + "; " + ok, "text follows the document"},
		{"another field", `printf '{"result":"ok","more":1}'`, "unknown field"},
		{"an unknown result", `printf '{"result":"fine"}'`, "unknown result"},
		{"a refusal with the code 0", `printf '{"result":"corrupt","reason":"a\\nb"}'`, "corrupt: a?b"},
		{"too much output", `head -c 70000 /dev/zero | tr '\\0' ' '; ` + ok, "the checkout failed"},
		{"a write to the pack", "if ! echo x >&3; then " + ok + "; fi 2>/dev/null", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()

			err := checkoutBy(ctx, t, newChildEnv(t), tc.body)
			if tc.reason == "" {
				if err != nil {
					t.Errorf("checkout = %v, want success", err)
				}

				return
			}

			if !errors.Is(err, errCheckout) || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("checkout = %v, want a failure with %q", err, tc.reason)
			}
		})
	}
}

// TestCheckoutAnswerSize proves that the launcher keeps no more than the limit of what a
// child writes, and that the child then gets an error.
func TestCheckoutAnswerSize(t *testing.T) {
	t.Parallel()

	var a answer

	if n, err := a.Write(make([]byte, stepchild.MaxCheckoutAnswer)); err != nil || n != stepchild.MaxCheckoutAnswer {
		t.Fatalf("a write at the limit = %d, %v", n, err)
	}

	if _, err := a.Write([]byte("x")); !errors.Is(err, errAnswerSize) || a.buf.Len() != stepchild.MaxCheckoutAnswer {
		t.Errorf("a write above the limit = %v and keeps %d bytes, want errAnswerSize", err, a.buf.Len())
	}
}

// TestCheckoutChildStop proves that the end of the context stops a child that does not
// end, and that the launcher waited for its end.
func TestCheckoutChildStop(t *testing.T) {
	t.Parallel()

	pid, err := stoppedCheckout(t, "exec sleep 600")
	if !errors.Is(err, context.Canceled) || errors.Is(err, errCheckoutStuck) {
		t.Fatalf("checkout = %v, want the end of the context", err)
	}

	if err = syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the child still runs: %v", err)
	}
}

// TestCheckoutChildStuck proves that the launcher says so when it cannot prove the end of
// the child.
func TestCheckoutChildStuck(t *testing.T) {
	t.Parallel()

	pid, err := stoppedCheckout(t, stuckBody)

	if killErr := syscall.Kill(pid, syscall.SIGKILL); killErr != nil {
		t.Fatalf("end the child: %v", killErr)
	}

	if !errors.Is(err, errCheckoutStuck) {
		t.Errorf("checkout = %v, want errCheckoutStuck", err)
	}
}

// TestCheckoutNeedsATimeLimit proves that a caller with no deadline starts no checkout.
func TestCheckoutNeedsATimeLimit(t *testing.T) {
	t.Parallel()

	err := checkoutBy(context.WithoutCancel(t.Context()), t, newChildEnv(t), "exit 0")
	if !errors.Is(err, errNoDeadline) {
		t.Errorf("checkout = %v, want errNoDeadline", err)
	}
}

// TestCheckoutNeedsAReadOnlyPack proves that no child gets a pack that it can change.
func TestCheckoutNeedsAReadOnlyPack(t *testing.T) {
	t.Parallel()

	pack, err := newWorkFile(t.TempDir())
	if err != nil {
		t.Fatalf("make the pack: %v", err)
	}

	defer pack.close()

	if err = checkReadOnly(pack.write); !errors.Is(err, errPackWritable) {
		t.Errorf("a pack open for writing = %v, want errPackWritable", err)
	}

	if err = checkReadOnly(pack.read); err != nil {
		t.Errorf("a pack open for reading = %v, want no error", err)
	}
}
