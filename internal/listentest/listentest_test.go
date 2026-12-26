package listentest_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/listentest"
)

const (
	// scriptBindRefused is a server that cannot bind its port and exits.
	scriptBindRefused = `echo "opendustpan: listen: listen tcp 127.0.0.1:1: bind: address already in use" >&2; exit 1`
	// scriptListening is a server that listens, and runs until the test ends it.
	scriptListening = `echo '{"level":"INFO","msg":"listening","addr":"127.0.0.1:1"}'; exec sleep 600`
	// startLimit bounds one start.
	startLimit = 30 * time.Second
)

// errAttempt is the error of an attempt that failed.
var errAttempt = errors.New("the attempt failed")

// startScript starts a shell that runs script.
func startScript(t *testing.T, script string) (*exec.Cmd, *listentest.Output, error) {
	t.Helper()

	out := new(listentest.Output)

	// The script comes in the environment, so the command line is fixed.
	cmd := exec.CommandContext(t.Context(), "sh", "-c", `eval "$SPAWN_SCRIPT"`)
	cmd.Env = append(os.Environ(), "SPAWN_SCRIPT="+script)
	cmd.Stdout = out
	cmd.Stderr = out

	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("start script: %w", err)
	}

	return cmd, out, nil
}

// TestStart proves that a start that finds its port in use runs again until
// the server listens.
func TestStart(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		scripts      []string
		wantAttempts int
	}{
		{"listens at once", []string{scriptListening}, 1},
		{"port busy twice, then free", []string{scriptBindRefused, scriptBindRefused, scriptListening}, 3},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			attempts := 0

			cmd, out := listentest.Start(t.Context(), t, startLimit, listentest.Listening,
				func() (*exec.Cmd, *listentest.Output, error) {
					script := tc.scripts[min(attempts, len(tc.scripts)-1)]
					attempts++

					return startScript(t, script)
				})

			t.Cleanup(func() { listentest.Reap(t, cmd) })

			if attempts != tc.wantAttempts {
				t.Errorf("attempts = %d, want %d; output %q", attempts, tc.wantAttempts, out)
			}

			if port := listentest.BoundPort(t.Context(), t, startLimit, out); port != "1" {
				t.Errorf("bound port = %q, want 1", port)
			}
		})
	}
}

// TestRetry proves that only a port in use runs an attempt again, and that the
// time limit ends the attempts.
func TestRetry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		outputs      []string
		timeout      time.Duration
		wantAttempts int
		wantErr      error
	}{
		{"free port", []string{""}, startLimit, 1, nil},
		{"busy port, then free", []string{"bind: address already in use", ""}, startLimit, 2, nil},
		{
			"port of another container, then free",
			[]string{"Bind failed: port is already allocated", ""},
			startLimit,
			2,
			nil,
		},
		{"another failure", []string{"no such file", ""}, startLimit, 1, errAttempt},
		{"busy port at the limit", []string{"bind: address already in use", ""}, 0, 1, errAttempt},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			attempts := 0

			err := listentest.Retry(t.Context(), tc.timeout, func() (string, error) {
				output := tc.outputs[attempts]
				attempts++

				if output == "" {
					return "", nil
				}

				return output, errAttempt
			})

			if !errors.Is(err, tc.wantErr) || attempts != tc.wantAttempts {
				t.Errorf("Retry = %v after %d attempts, want %v after %d", err, attempts, tc.wantErr, tc.wantAttempts)
			}
		})
	}
}

// TestPortFromLogs reads the port in both log formats.
func TestPortFromLogs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		logs string
		want string
	}{
		{"JSON", `{"msg":"start"}` + "\n" + `{"msg":"listening","addr":"127.0.0.1:4711"}`, "4711"},
		{"text", "level=INFO msg=listening addr=127.0.0.1:4711 x=1", "4711"},
		{"no line", `{"msg":"start"}`, ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			port, ok := listentest.PortFromLogs(tc.logs)
			if port != tc.want || ok != (tc.want != "") || ok != listentest.Listening(tc.logs) {
				t.Errorf("PortFromLogs(%q) = %q, %t, want %q", tc.logs, port, ok, tc.want)
			}
		})
	}
}

// TestFreeAddr answers a loopback address with a port.
func TestFreeAddr(t *testing.T) {
	t.Parallel()

	addr := listentest.FreeAddr(t.Context(), t)
	if !strings.HasPrefix(addr, "127.0.0.1:") || strings.HasSuffix(addr, ":0") {
		t.Errorf("FreeAddr = %q, want a loopback address with a port", addr)
	}
}
