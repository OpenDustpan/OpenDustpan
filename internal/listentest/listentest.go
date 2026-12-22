// Package listentest starts a server process for a test with no fault from a
// port that is in use.
//
// A server that can listen on port 0 gets that port, and BoundPort reads the
// real one from its log. No other process can take the port, because the
// server holds it from the bind on. A server whose address must be known
// before its start gets a port that is free at that moment. Another process
// can take this port before the server binds it, for example as the local port
// of an outgoing connection. Retry and Start then start the server again.
package listentest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// poll sets how often a wait reads the output of a process.
const poll = 50 * time.Millisecond

// errPortInUse reports a process that could not bind its port.
var errPortInUse = errors.New("the port is in use")

// Output is a goroutine-safe sink for the output of a process: the process
// writes from the copy goroutines of os/exec while the test reads.
type Output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write adds p to the output.
func (o *Output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	n, err := o.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("write log buffer: %w", err)
	}

	return n, nil
}

// String returns the output so far.
func (o *Output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.buf.String()
}

// PortFromLogs returns the port in the line "listening" that serve writes
// after it binds its address, in the JSON or in the text log format.
func PortFromLogs(logs string) (string, bool) {
	const prefix = `"addr":"`

	if _, after, found := strings.Cut(logs, prefix); found {
		if addr, _, found := strings.Cut(after, `"`); found {
			if _, port, err := net.SplitHostPort(addr); err == nil {
				return port, true
			}
		}
	}

	const textPrefix = "addr="

	_, after, found := strings.Cut(logs, textPrefix)
	if !found {
		return "", false
	}

	rest := strings.TrimSpace(after)
	addr, _, _ := strings.Cut(rest, " ")

	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", false
	}

	return port, true
}

// Listening reports whether logs hold the line "listening" of serve.
func Listening(logs string) bool {
	_, ok := PortFromLogs(logs)

	return ok
}

// BoundPort waits until out holds the line "listening" and returns the port in
// it. It fails the test when serve does not write the line within timeout.
func BoundPort(ctx context.Context, tb testing.TB, timeout time.Duration, out fmt.Stringer) string {
	tb.Helper()

	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		if port, ok := PortFromLogs(out.String()); ok {
			return port
		}

		pause(ctx, tb, out)
	}

	tb.Fatalf("the server did not log its bound port in time\n%s", out.String())

	return ""
}

// PortInUse reports whether output holds the refusal of a bind because another
// socket holds the port. The second text is the refusal of the Docker daemon
// for a port that it gave to another container.
func PortInUse(output string) bool {
	return strings.Contains(output, "address already in use") || strings.Contains(output, "port is already allocated")
}

// Retry runs attempt, and runs it again while it fails and its output says
// that the port is in use. An attempt that needs a new port picks it at its
// start. Retry returns nil after an attempt with no error. It returns the
// error of the last attempt when the attempt failed for another reason, after
// timeout, or when ctx ended.
func Retry(ctx context.Context, timeout time.Duration, attempt func() (string, error)) error {
	deadline := time.Now().Add(timeout)

	for {
		output, err := attempt()
		if err == nil || !PortInUse(output) || ctx.Err() != nil || !time.Now().Before(deadline) {
			return err
		}
	}
}

// Start runs spawn, and runs it again while the new process refuses to bind
// its port, until timeout. It logs the output of each refused process and
// waits for its end. ready reports, from the output, that the process listens.
// Each other outcome returns the process: the caller waits for its health
// answer, and a process that fails in another way fails there.
func Start[O fmt.Stringer](
	ctx context.Context, tb testing.TB, timeout time.Duration, ready func(output string) bool,
	spawn func() (*exec.Cmd, O, error),
) (*exec.Cmd, O) {
	tb.Helper()

	var (
		cmd *exec.Cmd
		out O
	)

	deadline := time.Now().Add(timeout)

	err := Retry(ctx, timeout, func() (string, error) {
		var spawnErr error

		cmd, out, spawnErr = spawn()
		if spawnErr != nil {
			return "", spawnErr
		}

		if !refused(ctx, tb, out, ready, deadline) {
			return "", nil
		}

		Reap(tb, cmd)
		tb.Logf("the server refused its port:\n%s", out.String())

		return out.String(), errPortInUse
	})
	if err != nil {
		tb.Fatalf("start the server: %v", err)
	}

	return cmd, out
}

// refused waits until the process listens, refuses its port or until the
// deadline. It reports true for the refusal. At the deadline it reports false,
// so that the caller keeps the process and its own wait reports the failure.
func refused(
	ctx context.Context, tb testing.TB, out fmt.Stringer, ready func(string) bool, deadline time.Time,
) bool {
	tb.Helper()

	for time.Now().Before(deadline) {
		output := out.String()

		if ready(output) {
			return false
		}

		if PortInUse(output) {
			return true
		}

		pause(ctx, tb, out)
	}

	return false
}

// pause waits for one poll period, and fails the test when ctx ends.
func pause(ctx context.Context, tb testing.TB, out fmt.Stringer) {
	tb.Helper()

	timer := time.NewTimer(poll)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		tb.Fatalf("context done while waiting for the server\n%s", out.String())
	case <-timer.C:
	}
}

// Reap ends cmd with a kill if it still runs, and waits for it. The exit error
// of a killed process is the expected result. Another error is logged, and
// does not fail the test.
func Reap(tb testing.TB, cmd *exec.Cmd) {
	tb.Helper()

	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		tb.Logf("kill the server: %v", err)
	}

	if err := cmd.Wait(); err != nil {
		if _, isExit := errors.AsType[*exec.ExitError](err); !isExit {
			tb.Logf("wait for the server: %v", err)
		}
	}
}

// FreeAddr returns a loopback address with a port that no process holds now.
// Another process can take the port before the caller binds it, so use it only
// in an attempt of Retry or Start, and only when port 0 is not possible.
func FreeAddr(ctx context.Context, tb testing.TB) string {
	tb.Helper()

	//nolint:exhaustruct_v5 // The probe listens with defaults.
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("find a free port: %v", err)
	}

	addr := ln.Addr().String()

	if err := ln.Close(); err != nil {
		tb.Fatalf("close the port probe: %v", err)
	}

	return addr
}
