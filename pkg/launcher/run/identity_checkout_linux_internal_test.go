//go:build linux

package run

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/checkout"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// checkoutBy runs writeCheckout with a step child that is the shell script body, as the
// step user. The child writes its process ID to the file pid of the returned directory.
func checkoutBy(ctx context.Context, t *testing.T, body string) (string, error) {
	t.Helper()

	e := newChildEnv(t)
	e.id.exe = filepath.Join(e.base, "script")

	script := "#!/bin/sh\nif [ \"$1\" = group ]; then " + signalBody(body) + "; fi\necho $$ > '" +
		filepath.Join(e.stepRoot, "pid") + "'\n" + body + "\n"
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

	err = e.id.writeCheckout(ctx, &stepchild.CheckoutInput{
		Commit: "", Format: "", PackSHA256: "", PackSize: 0, Limits: checkout.DefaultLimits(), Millis: 0,
		Directory: "/checkout", Code: "",
	}, pack.read, spool.write)

	return e.stepRoot, err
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

			_, err := checkoutBy(ctx, t, tc.body)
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

// childPID returns the process ID that the script wrote in dir.
func childPID(t *testing.T, dir string) int {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open the directory: %v", err)
	}

	defer closeRoot(root)

	raw, err := root.ReadFile("pid")
	if err != nil {
		t.Fatalf("read the process ID: %v", err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("process ID: %v", err)
	}

	return pid
}

// TestCheckoutChildStop proves that the end of the context stops a child that does not
// end, and that the launcher waited for its end.
func TestCheckoutChildStop(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	dir, err := checkoutBy(ctx, t, "exec sleep 600")
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errCheckoutStuck) {
		t.Fatalf("checkout = %v, want the end of the time", err)
	}

	if err = syscall.Kill(childPID(t, dir), 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the child still runs: %v", err)
	}
}

// TestCheckoutChildStuck proves that the launcher says so when it cannot prove the end of
// the child.
func TestCheckoutChildStuck(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	dir, err := checkoutBy(ctx, t, stuckBody)

	if killErr := syscall.Kill(childPID(t, dir), syscall.SIGKILL); killErr != nil {
		t.Fatalf("end the child: %v", killErr)
	}

	if !errors.Is(err, errCheckoutStuck) {
		t.Errorf("checkout = %v, want errCheckoutStuck", err)
	}
}

// TestCheckoutNeedsATimeLimit proves that a caller with no deadline starts no checkout.
func TestCheckoutNeedsATimeLimit(t *testing.T) {
	t.Parallel()

	if _, err := checkoutBy(context.WithoutCancel(t.Context()), t, "exit 0"); !errors.Is(err, errNoDeadline) {
		t.Errorf("checkout = %v, want errNoDeadline", err)
	}
}
