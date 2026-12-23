package runner_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
)

// TestIsolationNetwork checks that only a known kind with its own network gives
// NetworkSeparate.
func TestIsolationNetwork(t *testing.T) {
	t.Parallel()

	for isolation, want := range map[runner.Isolation]runner.Network{
		runner.IsolationKubernetes:  runner.NetworkSeparate,
		runner.IsolationFirecracker: runner.NetworkSeparate,
		runner.IsolationGVisor:      runner.NetworkSeparate,
		runner.IsolationProcess:     runner.NetworkHost,
		"":                          runner.NetworkHost,
		"vm":                        runner.NetworkHost,
		"GVISOR":                    runner.NetworkHost,
	} {
		if got := isolation.Network(); got != want {
			t.Errorf("the network of %q is %q, want %q", isolation, got, want)
		}
	}
}
