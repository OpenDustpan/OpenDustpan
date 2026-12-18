//go:build e2e

package e2e_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

const (
	// scriptBindRefused is a server that cannot bind its port and exits.
	scriptBindRefused = `echo "opendustpan: listen: listen tcp 127.0.0.1:1: bind: address already in use" >&2; exit 1`
	// scriptListening is a server that listens, and runs until the test ends it.
	scriptListening = `echo '{"level":"INFO","msg":"listening","addr":"127.0.0.1:1"}'; exec sleep 600`
)

// TestSpawnUntilListening proves that a start that finds its port in use runs
// again until the server listens.
func TestSpawnUntilListening(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		scripts      []string
		wantAttempts int
		wantInOutput string
	}{
		{"listens at once", []string{scriptListening}, 1, "listening"},
		{"port busy twice, then free", []string{scriptBindRefused, scriptBindRefused, scriptListening}, 3, "listening"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			attempts, out, cmd := e2e.SpawnScriptsUntilListening(t.Context(), t, tc.scripts)

			t.Cleanup(func() {
				_ = cmd.Process.Kill() //nolint:errcheck // The process ends with the signal.
				_ = cmd.Wait()         //nolint:errcheck // The killed process reports an error.
			})

			if attempts != tc.wantAttempts {
				t.Errorf("attempts = %d, want %d; output %q", attempts, tc.wantAttempts, out)
			}

			if !strings.Contains(out, tc.wantInOutput) {
				t.Errorf("kept output = %q, want it to hold %q", out, tc.wantInOutput)
			}
		})
	}
}
